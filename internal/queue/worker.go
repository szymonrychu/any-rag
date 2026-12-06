package queue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"runtime/debug"
	"sync"
	"time"

	"github.com/szymonrychu/any-rag/internal/rag"
)

// Handler runs one job. Its context is cancelled when the lease is lost.
type Handler func(ctx context.Context, j Claimed) error

type permanentError struct{ error }

func (e permanentError) Unwrap() error { return e.error }

// Permanent marks err as not worth retrying: the job is marked failed.
func Permanent(err error) error { return permanentError{err} }

// IsPermanent reports whether err was marked with Permanent.
func IsPermanent(err error) bool { return errors.As(err, &permanentError{}) }

// Backoff is the default retry delay after the given attempt: 1s doubling to
// 5 minutes, plus up to 20% jitter.
func Backoff(attempts int) time.Duration {
	d := min(time.Second<<min(max(attempts-1, 0), 9), 5*time.Minute)
	return d + rand.N(d/5+1) //nolint:gosec // jitter, not security
}

// Defaults for a Worker whose Lease or Poll is zero or negative.
const (
	defaultLease = time.Minute
	defaultPoll  = 5 * time.Second
)

// Worker claims and runs jobs. Drain is the blocking local-mode loop; Run is
// the service-mode loop. Both use the same claim, heartbeat and finish path.
type Worker struct {
	Backend  Backend
	Name     string
	Lease    time.Duration
	Poll     time.Duration
	Handlers map[rag.JobKind]Handler
	// Backoff overrides the retry delay (nil: Backoff).
	Backoff func(attempts int) time.Duration
	Log     *slog.Logger
}

func (w *Worker) logger() *slog.Logger {
	if w.Log == nil {
		return slog.Default()
	}
	return w.Log
}

// lease and poll apply the defaults to unset durations (a zero lease would
// panic the heartbeat ticker; a zero poll would spin).
func (w *Worker) lease() time.Duration {
	if w.Lease <= 0 {
		return defaultLease
	}
	return w.Lease
}

func (w *Worker) poll() time.Duration {
	if w.Poll <= 0 {
		return defaultPoll
	}
	return w.Poll
}

// Drain runs due jobs one at a time until none is claimable.
func (w *Worker) Drain(ctx context.Context) error {
	for {
		js, err := w.Backend.ClaimJobs(ctx, w.Name, w.lease(), 1)
		if err != nil || len(js) == 0 {
			return err
		}
		for _, j := range js {
			if err := w.run(ctx, j); err != nil {
				return err
			}
		}
	}
}

// Run starts n loops that reap expired leases, drain, then sleep until a
// wake-up hint or the poll interval. It returns when ctx is done.
func (w *Worker) Run(ctx context.Context, n int) error {
	wake, err := w.Backend.JobWakeups(ctx)
	if err != nil {
		return err
	}
	log := w.logger()
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			for {
				if _, err := w.Backend.ReapJobs(ctx); err != nil && ctx.Err() == nil {
					log.Warn("reap jobs", "error", err)
				}
				if err := w.Drain(ctx); err != nil && ctx.Err() == nil {
					log.Warn("run jobs", "error", err)
				}
				select {
				case <-ctx.Done():
					return
				case <-wake:
				case <-time.After(w.poll()):
				}
			}
		})
	}
	wg.Wait()
	return ctx.Err()
}

// run executes one claimed job under a heartbeat and finishes it. A lost
// lease is not an error: another worker owns the job now.
func (w *Worker) run(ctx context.Context, j Claimed) error {
	hctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var beat sync.WaitGroup
	stop := make(chan struct{})
	beat.Go(func() {
		t := time.NewTicker(w.lease() / 3)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				if err := w.Backend.ExtendLease(ctx, j, w.lease()); errors.Is(err, ErrLeaseLost) {
					cancel()
					return
				}
			}
		}
	})
	err := w.handle(hctx, j)
	close(stop)
	beat.Wait()
	if ctx.Err() != nil {
		return ctx.Err() // shutting down: the lease expires and the reaper requeues
	}
	if err == nil {
		err = w.Backend.CompleteJob(ctx, j)
	} else {
		backoff := w.Backoff
		if backoff == nil {
			backoff = Backoff
		}
		var perm permanentError
		err = w.Backend.FailJob(ctx, j, err.Error(), backoff(j.Attempts), errors.As(err, &perm))
	}
	if errors.Is(err, ErrLeaseLost) {
		return nil
	}
	return err
}

// handle runs the handler; a panic is a failure of the job (retried with
// backoff), not a crash of the worker loop.
func (w *Worker) handle(ctx context.Context, j Claimed) (err error) {
	defer func() {
		if r := recover(); r != nil {
			stack := debug.Stack()
			w.logger().Error("handler panic", "job", j.ID, "kind", j.Kind, "panic", r, "stack", string(stack))
			err = fmt.Errorf("handler panic: %v\n%s", r, stack)
		}
	}()
	h, ok := w.Handlers[j.Kind]
	if !ok {
		return Permanent(fmt.Errorf("no handler for job kind %q", j.Kind))
	}
	return h(ctx, j)
}
