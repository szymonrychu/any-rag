// Package queue runs jobs from the store's status-guarded jobs table: claim
// with a lease, heartbeat, reaper, retry with backoff, dead letter, guarded
// completion and wake-up hints. The store implements Backend; this package
// never imports it.
package queue

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/szymonrychu/any-rag/internal/rag"
)

// DefaultMaxAttempts applies when Enqueue.MaxAttempts is 0 (matches the
// queue.max_attempts config default).
const DefaultMaxAttempts = 8

// ErrLeaseLost means the job is no longer running under this claim: its lease
// expired and it was reaped, possibly claimed again. The holder must stop.
var ErrLeaseLost = errors.New("job lease lost")

// Enqueue is a new job. A non-empty DedupKey coalesces with the queued or
// running job of the same tenant, kind and key: that job's payload is replaced
// (latest wins) and its id returned.
type Enqueue struct {
	Kind rag.JobKind
	// Collection names the collection the job works on; "" marks a tenant
	// job, which non-admins see only when they submitted it.
	Collection  string
	Payload     json.RawMessage
	DedupKey    string
	MaxAttempts int
}

// Claimed is a job running under a lease. Owner is unique per claim, so a
// stale holder can never finish a job claimed again.
type Claimed struct {
	ID          rag.JobID
	TenantID    rag.TenantID
	Kind        rag.JobKind
	Payload     json.RawMessage
	Attempts    int
	MaxAttempts int
	Owner       string
}

// Backend is the jobs table. Every transition is guarded on status (and on
// the claim's Owner for a running job), so concurrent workers and replicas
// never double-claim or double-complete.
type Backend interface {
	// ClaimJobs moves up to limit due queued jobs to running under a lease.
	ClaimJobs(ctx context.Context, worker string, lease time.Duration, limit int) ([]Claimed, error)
	// ExtendLease is the heartbeat: ErrLeaseLost when j is no longer held.
	ExtendLease(ctx context.Context, j Claimed, lease time.Duration) error
	// CompleteJob marks j done, or queues it again when its payload was
	// replaced while it ran. ErrLeaseLost when j is no longer held.
	CompleteJob(ctx context.Context, j Claimed) error
	// FailJob records cause and queues j again after retryIn, or marks it
	// dead once its attempts are used up, or failed when permanent.
	FailJob(ctx context.Context, j Claimed, cause string, retryIn time.Duration, permanent bool) error
	// ReapJobs requeues running jobs whose lease expired (dead when out of
	// attempts) and returns how many.
	ReapJobs(ctx context.Context) (int, error)
	// JobWakeups returns a channel that receives a hint when a job may be
	// ready; it is only a hint, workers still poll.
	JobWakeups(ctx context.Context) (<-chan struct{}, error)
}
