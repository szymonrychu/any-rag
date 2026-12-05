package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// listening wraps a store and signals ready once JobWakeups has returned, so a
// test can enqueue knowing a hint can no longer be missed (the hint channel is
// buffered), without sleeping.
type listening struct {
	store.Store
	ready chan struct{}
}

func (l *listening) JobWakeups(ctx context.Context) (<-chan struct{}, error) {
	ch, err := l.Store.JobWakeups(ctx)
	if err == nil {
		close(l.ready)
	}
	return ch, err
}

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
		if _, err := f.s.GetJob(ctx, f.b, first); !errors.Is(err, store.ErrNotFound) {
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
		lb := &listening{Store: f.s, ready: make(chan struct{})}
		w := worker(lb, time.Minute, func(_ context.Context, j queue.Claimed) error { got <- j.ID; return nil })
		rctx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { _ = w.Run(rctx, 1); close(done) }()
		defer func() { cancel(); <-done }()
		<-lb.ready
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

	for _, via := range []string{"Drain", "Run"} {
		t.Run("HandlerPanicIsAFailureNotACrashVia"+via, func(t *testing.T) {
			f := setup(t, open)
			id := enqueue(t, f.s, f.a, "", 1, 1)
			w := worker(f.s, time.Minute, func(context.Context, queue.Claimed) error { panic("boom") })
			if via == "Drain" {
				if err := w.Drain(ctx); err != nil {
					t.Fatal(err)
				}
			} else {
				rctx, cancel := context.WithCancel(ctx)
				done := make(chan struct{})
				go func() { _ = w.Run(rctx, 1); close(done) }()
				defer func() { cancel(); <-done }()
				deadline := time.Now().Add(10 * time.Second)
				for {
					j, err := f.s.GetJob(ctx, f.a, id)
					if err != nil {
						t.Fatal(err)
					}
					if j.Status == rag.JobDead {
						break
					}
					if time.Now().After(deadline) {
						t.Fatalf("job still %s after Run", j.Status)
					}
					time.Sleep(10 * time.Millisecond)
				}
			}
			if got := wantStatus(t, f.s, f.a, id, rag.JobDead); !strings.Contains(got.LastError, "boom") {
				t.Fatalf("last error %q does not name the panic", got.LastError)
			}
		})
	}

	t.Run("ZeroLeaseAndPollUseDefaults", func(t *testing.T) {
		f := setup(t, open)
		id := enqueue(t, f.s, f.a, "", 1, 0)
		w := &queue.Worker{Backend: f.s, Name: "w",
			Handlers: map[rag.JobKind]queue.Handler{kind: func(context.Context, queue.Claimed) error { return nil }}}
		if err := w.Drain(ctx); err != nil {
			t.Fatal(err)
		}
		wantStatus(t, f.s, f.a, id, rag.JobDone)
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
