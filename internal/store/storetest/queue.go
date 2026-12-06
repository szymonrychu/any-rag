package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/queue"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
)

const kind = rag.JobEmbedDocument

func enqueue(t *testing.T, s store.Store, p rag.Principal, key string, v, maxAttempts int) rag.JobID {
	t.Helper()
	id, err := s.EnqueueJob(context.Background(), p, queue.Enqueue{Kind: kind, DedupKey: key,
		Payload: json.RawMessage(fmt.Sprintf(`{"v":%d}`, v)), MaxAttempts: maxAttempts})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func claimOne(t *testing.T, s store.Store, lease time.Duration) (queue.Claimed, bool) {
	t.Helper()
	js, err := s.ClaimJobs(context.Background(), "w", lease, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(js) == 0 {
		return queue.Claimed{}, false
	}
	return js[0], true
}

func payloadV(t *testing.T, j queue.Claimed) int {
	t.Helper()
	var p struct{ V int }
	if err := json.Unmarshal(j.Payload, &p); err != nil {
		t.Fatal(err)
	}
	return p.V
}

func wantStatus(t *testing.T, s store.Store, p rag.Principal, id rag.JobID, want rag.JobStatus) rag.Job {
	t.Helper()
	j, err := s.GetJob(context.Background(), p, id)
	if err != nil {
		t.Fatal(err)
	}
	if j.Status != want {
		t.Fatalf("job %s status %s, want %s (last error %q)", id, j.Status, want, j.LastError)
	}
	return j
}

func worker(s store.Store, lease time.Duration, h queue.Handler) *queue.Worker {
	return &queue.Worker{Backend: s, Name: "w", Lease: lease, Poll: time.Hour,
		Handlers: map[rag.JobKind]queue.Handler{kind: h}, Backoff: func(int) time.Duration { return 0 }}
}

// Listening wraps a store and closes Ready once JobWakeups has returned, so a
// test can enqueue knowing a hint can no longer be missed (the hint channel is
// buffered), without sleeping.
type Listening struct {
	store.Store
	Ready chan struct{}
}

// NewListening wraps s.
func NewListening(s store.Store) *Listening {
	return &Listening{Store: s, Ready: make(chan struct{})}
}

func (l *Listening) JobWakeups(ctx context.Context) (<-chan struct{}, error) {
	ch, err := l.Store.JobWakeups(ctx)
	if err == nil {
		close(l.Ready)
	}
	return ch, err
}

// WaitFor polls cond until it holds or a bounded deadline passes.
func WaitFor(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// reapCounter counts ReapJobs calls and never delivers a wake-up hint, so a
// Run loop only wakes on its poll interval.
type reapCounter struct {
	store.Store
	reaps atomic.Int32
}

func (r *reapCounter) ReapJobs(ctx context.Context) (int, error) {
	r.reaps.Add(1)
	return r.Store.ReapJobs(ctx)
}

func (r *reapCounter) JobWakeups(context.Context) (<-chan struct{}, error) { return nil, nil }

// RunQueue is conformance part 3: the jobs queue.
func RunQueue(t *testing.T, open Opener) {
	ctx := context.Background()

	t.Run("EnqueueDedupLatestWinsPerTenant", func(t *testing.T) {
		f := setup(t, open)
		first := enqueue(t, f.s, f.a, "doc-1", 1, 0)
		if again := enqueue(t, f.s, f.a, "doc-1", 2, 0); again != first {
			t.Fatalf("dedup key enqueued a second job %s next to %s", again, first)
		}
		if other := enqueue(t, f.s, f.b, "doc-1", 1, 0); other == first {
			t.Fatal("dedup crossed tenants")
		}
		if x, y := enqueue(t, f.s, f.a, "", 1, 0), enqueue(t, f.s, f.a, "", 1, 0); x == y {
			t.Fatal("jobs without a dedup key were coalesced")
		}
		if _, err := f.s.GetJob(ctx, f.b, first); !errors.Is(err, rag.ErrNotFound) {
			t.Fatalf("other tenant GetJob: %v, want ErrNotFound", err)
		}
		js, err := f.s.ClaimJobs(ctx, "w", time.Minute, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, j := range js {
			if j.ID == first && payloadV(t, j) != 2 {
				t.Fatalf("coalesced job runs payload v%d, want the latest v2", payloadV(t, j))
			}
		}
		if len(js) != 4 {
			t.Fatalf("claimed %d jobs, want 4", len(js))
		}
	})

	t.Run("JobCountsGroupsByKindAndStatusAcrossTenants", func(t *testing.T) {
		f := setup(t, open)
		enqueue(t, f.s, f.a, "k1", 1, 0)
		enqueue(t, f.s, f.a, "k2", 1, 0)
		enqueue(t, f.s, f.b, "k1", 1, 0)
		if _, ok := claimOne(t, f.s, time.Minute); !ok {
			t.Fatal("nothing to claim")
		}
		cs, err := f.s.JobCounts(ctx)
		if err != nil {
			t.Fatal(err)
		}
		got := map[rag.JobStatus]int{}
		for _, c := range cs {
			if c.Kind != kind {
				t.Fatalf("count for kind %q, want only %q", c.Kind, kind)
			}
			got[c.Status] += c.N
		}
		if len(got) != 2 || got[rag.JobQueued] != 2 || got[rag.JobRunning] != 1 {
			t.Fatalf("counts = %v, want queued 2 and running 1 over both tenants", got)
		}
	})

	t.Run("ListJobsFiltersAndStaysInTenant", func(t *testing.T) {
		f := setup(t, open)
		first := enqueue(t, f.s, f.a, "", 1, 0)
		second := enqueue(t, f.s, f.a, "", 2, 0)
		enqueue(t, f.s, f.b, "", 3, 0)
		c, ok := claimOne(t, f.s, time.Minute)
		if !ok {
			t.Fatal("nothing to claim")
		}
		if err := f.s.CompleteJob(ctx, c); err != nil {
			t.Fatal(err)
		}
		all, err := f.s.ListJobs(ctx, f.a, rag.JobFilter{})
		if err != nil || len(all) != 2 {
			t.Fatalf("ListJobs = %v, %v; want the tenant's 2 jobs", all, err)
		}
		if all[0].ID != second || all[1].ID != first {
			t.Fatalf("ListJobs order = [%s %s], want newest first [%s %s]", all[0].ID, all[1].ID, second, first)
		}
		for _, jf := range []rag.JobFilter{{Status: rag.JobDone}, {Kind: kind, Limit: 1}} {
			got, err := f.s.ListJobs(ctx, f.a, jf)
			if err != nil || len(got) != 1 {
				t.Fatalf("ListJobs(%+v) = %v, %v; want 1 job", jf, got, err)
			}
		}
		if got, err := f.s.ListJobs(ctx, f.a, rag.JobFilter{Kind: "nope"}); err != nil || len(got) != 0 {
			t.Fatalf("ListJobs(kind nope) = %v, %v; want none", got, err)
		}
	})

	t.Run("JobsVisibleOnlyInReadableCollections", func(t *testing.T) {
		f := setup(t, open)
		f.collection(t, f.a, "docs")
		f.collection(t, f.a, "secret")
		secretDoc := write(rag.DocRef{Collection: "secret", Path: "s.md"}, "h2", chunk("c2", 0, "y"))
		secretDoc.ReadGroups = []string{"s"}
		for _, w := range []store.DocumentWrite{write(rag.DocRef{Collection: "docs", Path: "a.md"}, "h1", chunk("c1", 0, "x")), secretDoc} {
			if _, err := f.s.PutDocument(ctx, f.a, w); err != nil {
				t.Fatal(err)
			}
		}
		ids := map[string]rag.JobID{}
		for _, col := range []string{"docs", "secret", "gone", ""} {
			id, err := f.s.EnqueueJob(ctx, f.a, queue.Enqueue{Kind: kind, Collection: col})
			if err != nil {
				t.Fatal(err)
			}
			ids[col] = id
		}
		for _, tc := range []struct {
			name    string
			p       rag.Principal
			visible []string
		}{
			{"reader of docs", reader("default", "r1"), []string{"docs"}},
			{"reader of both", reader("default", "r2", "s"), []string{"docs", "secret"}},
			{"no groups", reader("default"), nil},
			{"admin", f.a, []string{"docs", "secret", "gone", ""}},
		} {
			got, err := f.s.ListJobs(ctx, tc.p, rag.JobFilter{})
			if err != nil {
				t.Fatal(err)
			}
			listed := map[rag.JobID]bool{}
			for _, j := range got {
				listed[j.ID] = true
			}
			for col, id := range ids {
				want := slices.Contains(tc.visible, col)
				if listed[id] != want {
					t.Errorf("%s: job of collection %q listed = %v, want %v", tc.name, col, listed[id], want)
				}
				if _, err := f.s.GetJob(ctx, tc.p, id); want != (err == nil) || (!want && !errors.Is(err, rag.ErrNotFound)) {
					t.Errorf("%s: GetJob of collection %q = %v, want visible %v (else ErrNotFound)", tc.name, col, err, want)
				}
			}
		}
	})

	t.Run("SubmitterSeesItsOwnJobsAndDedupIsPerSubmitter", func(t *testing.T) {
		f := setup(t, open)
		f.collection(t, f.a, "secret")
		writer := rag.Principal{Subject: "writer", TenantID: f.a.TenantID, Groups: []string{"w1"}}
		other := rag.Principal{Subject: "other", TenantID: f.a.TenantID, Groups: []string{"w1"}}
		anon := rag.Principal{TenantID: f.a.TenantID, Groups: []string{"w1"}}
		sys := rag.Principal{TenantID: f.a.TenantID, Admin: true}
		enq := func(p rag.Principal) rag.JobID {
			t.Helper()
			id, err := f.s.EnqueueJob(ctx, p, queue.Enqueue{Kind: kind, Collection: "secret", DedupKey: "secret"})
			if err != nil {
				t.Fatal(err)
			}
			return id
		}
		mine, sysJob := enq(writer), enq(sys)
		if again := enq(writer); again != mine {
			t.Errorf("same submitter got a second job %s next to %s", again, mine)
		}
		if theirs := enq(other); theirs == mine || theirs == sysJob {
			t.Errorf("another submitter coalesced into job %s", theirs)
		}
		for _, tc := range []struct {
			name string
			p    rag.Principal
			id   rag.JobID
			want bool
		}{
			{"submitter", writer, mine, true},
			{"other non-reader", other, mine, false},
			{"empty subject on a system job", anon, sysJob, false},
		} {
			_, err := f.s.GetJob(ctx, tc.p, tc.id)
			if tc.want != (err == nil) || (!tc.want && !errors.Is(err, rag.ErrNotFound)) {
				t.Errorf("%s: GetJob = %v, want visible %v (else ErrNotFound)", tc.name, err, tc.want)
			}
			got, err := f.s.ListJobs(ctx, tc.p, rag.JobFilter{})
			if err != nil {
				t.Fatal(err)
			}
			listed := slices.ContainsFunc(got, func(j rag.Job) bool { return j.ID == tc.id })
			if listed != tc.want {
				t.Errorf("%s: listed = %v, want %v", tc.name, listed, tc.want)
			}
		}
	})

	t.Run("ConcurrentClaimersNeverDoubleClaim", func(t *testing.T) {
		f := setup(t, open)
		const n = 40
		for i := range n {
			enqueue(t, f.s, f.a, "", i, 0)
		}
		var mu sync.Mutex
		seen := map[rag.JobID]int{}
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				for {
					js, err := f.s.ClaimJobs(ctx, "w", time.Minute, 3)
					if err != nil {
						t.Error(err)
						return
					}
					if len(js) == 0 {
						return
					}
					mu.Lock()
					for _, j := range js {
						seen[j.ID]++
					}
					mu.Unlock()
				}
			})
		}
		wg.Wait()
		if len(seen) != n {
			t.Fatalf("claimed %d distinct jobs, want %d", len(seen), n)
		}
		for id, c := range seen {
			if c != 1 {
				t.Fatalf("job %s claimed %d times", id, c)
			}
		}
	})

	t.Run("ConcurrentWorkersNeverDoubleComplete", func(t *testing.T) {
		f := setup(t, open)
		const n = 30
		ids := make([]rag.JobID, n)
		for i := range n {
			ids[i] = enqueue(t, f.s, f.a, "", i, 0)
		}
		var mu sync.Mutex
		runs := map[rag.JobID]int{}
		w := worker(f.s, time.Minute, func(_ context.Context, j queue.Claimed) error {
			mu.Lock()
			runs[j.ID]++
			mu.Unlock()
			return nil
		})
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				if err := w.Drain(ctx); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		for _, id := range ids {
			if runs[id] != 1 {
				j, _ := f.s.GetJob(ctx, f.a, id)
				t.Fatalf("job %s ran %d times: %+v", id, runs[id], j)
			}
			wantStatus(t, f.s, f.a, id, rag.JobDone)
		}
	})

	t.Run("ExpiredLeaseRequeuesAndFencesTheOldHolder", func(t *testing.T) {
		f := setup(t, open)
		id := enqueue(t, f.s, f.a, "", 1, 0)
		old, _ := claimOne(t, f.s, 50*time.Millisecond)
		time.Sleep(200 * time.Millisecond)
		if n, err := f.s.ReapJobs(ctx); err != nil || n != 1 {
			t.Fatalf("reaped %d (%v), want 1", n, err)
		}
		wantStatus(t, f.s, f.a, id, rag.JobQueued)
		again, ok := claimOne(t, f.s, time.Minute)
		if !ok || again.ID != id || again.Attempts != 2 {
			t.Fatalf("reclaim = %+v, %v; want job %s on attempt 2", again, ok, id)
		}
		if err := f.s.ExtendLease(ctx, old, time.Minute); !errors.Is(err, queue.ErrLeaseLost) {
			t.Fatalf("old holder heartbeat: %v, want ErrLeaseLost", err)
		}
		if err := f.s.CompleteJob(ctx, old); !errors.Is(err, queue.ErrLeaseLost) {
			t.Fatalf("old holder complete: %v, want ErrLeaseLost", err)
		}
		if err := f.s.FailJob(ctx, old, "x", 0, false); !errors.Is(err, queue.ErrLeaseLost) {
			t.Fatalf("old holder fail: %v, want ErrLeaseLost", err)
		}
		wantStatus(t, f.s, f.a, id, rag.JobRunning)
		if err := f.s.CompleteJob(ctx, again); err != nil {
			t.Fatal(err)
		}
		wantStatus(t, f.s, f.a, id, rag.JobDone)
	})

	t.Run("HeartbeatKeepsALongJobLeased", func(t *testing.T) {
		f := setup(t, open)
		id := enqueue(t, f.s, f.a, "", 1, 0)
		var runs atomic.Int32
		w := worker(f.s, 300*time.Millisecond, func(context.Context, queue.Claimed) error {
			runs.Add(1)
			time.Sleep(time.Second)
			return nil
		})
		rctx, cancel := context.WithCancel(ctx)
		var reaped atomic.Int32
		var wg sync.WaitGroup
		wg.Go(func() {
			for rctx.Err() == nil {
				n, _ := f.s.ReapJobs(rctx)
				reaped.Add(int32(n)) //nolint:gosec // small count
				time.Sleep(50 * time.Millisecond)
			}
		})
		err := w.Drain(ctx)
		cancel()
		wg.Wait()
		if err != nil {
			t.Fatal(err)
		}
		if runs.Load() != 1 || reaped.Load() != 0 {
			t.Fatalf("ran %d times, reaped %d; want 1 and 0", runs.Load(), reaped.Load())
		}
		wantStatus(t, f.s, f.a, id, rag.JobDone)
	})

	t.Run("RetryBackoffDeadLetterAndPermanentFailure", func(t *testing.T) {
		f := setup(t, open)
		later := enqueue(t, f.s, f.a, "", 0, 0)
		j, _ := claimOne(t, f.s, time.Minute)
		if err := f.s.FailJob(ctx, j, "boom", time.Hour, false); err != nil {
			t.Fatal(err)
		}
		if got := wantStatus(t, f.s, f.a, later, rag.JobQueued); got.LastError != "boom" {
			t.Fatalf("last error %q, want boom", got.LastError)
		}
		if j, ok := claimOne(t, f.s, time.Minute); ok {
			t.Fatalf("claimed %s before its backoff elapsed", j.ID)
		}

		for _, tc := range []struct {
			name string
			err  error
			runs int32
			want rag.JobStatus
		}{
			{"retries until dead", errors.New("transient"), 3, rag.JobDead},
			{"permanent fails at once", queue.Permanent(errors.New("bad input")), 1, rag.JobFailed},
		} {
			id := enqueue(t, f.s, f.a, "", 1, 3)
			var runs atomic.Int32
			w := worker(f.s, time.Minute, func(context.Context, queue.Claimed) error { runs.Add(1); return tc.err })
			if err := w.Drain(ctx); err != nil {
				t.Fatal(err)
			}
			if runs.Load() != tc.runs {
				t.Fatalf("%s: ran %d times, want %d", tc.name, runs.Load(), tc.runs)
			}
			wantStatus(t, f.s, f.a, id, tc.want)
		}
	})

	t.Run("PayloadReplacedWhileRunningRunsAgain", func(t *testing.T) {
		f := setup(t, open)
		id := enqueue(t, f.s, f.a, "doc-1", 1, 0)
		j, _ := claimOne(t, f.s, time.Minute)
		enqueue(t, f.s, f.a, "doc-1", 2, 0)
		if err := f.s.CompleteJob(ctx, j); err != nil {
			t.Fatal(err)
		}
		wantStatus(t, f.s, f.a, id, rag.JobQueued)
		next, ok := claimOne(t, f.s, time.Minute)
		if !ok || next.ID != id || payloadV(t, next) != 2 {
			t.Fatalf("rerun = %+v, %v; want job %s with payload v2", next, ok, id)
		}
	})

	t.Run("WakeupHintBeatsThePollInterval", func(t *testing.T) {
		f := setup(t, open)
		got := make(chan rag.JobID, 1)
		lb := NewListening(f.s)
		w := worker(lb, time.Minute, func(_ context.Context, j queue.Claimed) error { got <- j.ID; return nil })
		rctx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { _ = w.Run(rctx, 1); close(done) }()
		defer func() { cancel(); <-done }()
		<-lb.Ready
		id := enqueue(t, f.s, f.a, "", 1, 0)
		select {
		case j := <-got:
			if j != id {
				t.Fatalf("ran %s, want %s", j, id)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("enqueue did not wake the sleeping worker")
		}
	})

	t.Run("FailAfterPayloadReplacedRunsAtOnceDespiteBackoff", func(t *testing.T) {
		f := setup(t, open)
		id := enqueue(t, f.s, f.a, "doc-1", 1, 0)
		j, _ := claimOne(t, f.s, time.Minute)
		enqueue(t, f.s, f.a, "doc-1", 2, 0)
		if err := f.s.FailJob(ctx, j, "boom", time.Hour, false); err != nil {
			t.Fatal(err)
		}
		next, ok := claimOne(t, f.s, time.Minute)
		if !ok || next.ID != id || payloadV(t, next) != 2 {
			t.Fatalf("rerun = %+v, %v; want job %s with payload v2 without waiting out the backoff", next, ok, id)
		}
	})

	for _, tc := range []struct {
		name string
		run  func(t *testing.T, f fixture, w *queue.Worker, id rag.JobID)
	}{
		{"Drain", func(t *testing.T, _ fixture, w *queue.Worker, _ rag.JobID) {
			if err := w.Drain(ctx); err != nil {
				t.Fatal(err)
			}
		}},
		{"Run", func(t *testing.T, f fixture, w *queue.Worker, id rag.JobID) {
			rctx, cancel := context.WithCancel(ctx)
			done := make(chan struct{})
			go func() { _ = w.Run(rctx, 1); close(done) }()
			defer func() { cancel(); <-done }()
			WaitFor(t, func() bool {
				j, err := f.s.GetJob(ctx, f.a, id)
				return err == nil && j.Status == rag.JobDead
			}, "the panicking job to die")
		}},
	} {
		t.Run("HandlerPanicIsAFailureNotACrashVia"+tc.name, func(t *testing.T) {
			f := setup(t, open)
			id := enqueue(t, f.s, f.a, "", 1, 1)
			w := worker(f.s, time.Minute, func(context.Context, queue.Claimed) error { panic("boom") })
			w.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
			tc.run(t, f, w, id)
			got := wantStatus(t, f.s, f.a, id, rag.JobDead)
			if !strings.Contains(got.LastError, "boom") || !strings.Contains(got.LastError, "goroutine") {
				t.Fatalf("last error %q does not carry the panic and its stack", got.LastError)
			}
		})
	}

	t.Run("ZeroLeaseAndPollUseDefaults", func(t *testing.T) {
		f := setup(t, open)
		id := enqueue(t, f.s, f.a, "", 1, 0)
		w := &queue.Worker{Backend: f.s, Name: "w",
			Handlers: map[rag.JobKind]queue.Handler{kind: func(context.Context, queue.Claimed) error { return nil }}}
		if err := w.Drain(ctx); err != nil { // a zero lease would panic the heartbeat ticker
			t.Fatal(err)
		}
		wantStatus(t, f.s, f.a, id, rag.JobDone)
		// A zero poll would spin: Run reaps once per loop pass, so a defaulted
		// poll leaves one reap in the window and a spin leaves thousands.
		rc := &reapCounter{Store: f.s}
		w.Backend = rc
		rctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
		defer cancel()
		_ = w.Run(rctx, 1)
		if n := rc.reaps.Load(); n != 1 {
			t.Fatalf("Run with a zero Poll reaped %d times in 300ms, want 1 (the default poll sleeps)", n)
		}
	})

	t.Run("RunReapsAnExpiredLeaseAndRunsTheJob", func(t *testing.T) {
		f := setup(t, open)
		id := enqueue(t, f.s, f.a, "", 1, 0)
		claimOne(t, f.s, 50*time.Millisecond) // a holder that died
		got := make(chan rag.JobID, 1)
		w := worker(f.s, time.Minute, func(_ context.Context, j queue.Claimed) error { got <- j.ID; return nil })
		w.Poll = 20 * time.Millisecond // Run reaps on every poll until the lease has expired
		rctx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { _ = w.Run(rctx, 1); close(done) }()
		defer func() { cancel(); <-done }()
		select {
		case j := <-got:
			if j != id {
				t.Fatalf("ran %s, want %s", j, id)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("Run did not reap the expired lease and run the job")
		}
	})

	t.Run("ShutdownWithARunningJobLeavesItToTheReaper", func(t *testing.T) {
		f := setup(t, open)
		id := enqueue(t, f.s, f.a, "", 1, 0)
		started := make(chan struct{})
		w := worker(f.s, time.Minute, func(ctx context.Context, _ queue.Claimed) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		})
		rctx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- w.Run(rctx, 1) }()
		select {
		case <-started:
		case <-time.After(10 * time.Second):
			t.Fatal("job did not start")
		}
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("Run returned %v, want context.Canceled", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("Run did not return on shutdown")
		}
		wantStatus(t, f.s, f.a, id, rag.JobRunning) // neither failed nor completed: the lease expiry requeues it
	})
}
