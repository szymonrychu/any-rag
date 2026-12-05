package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/szymonrychu/any-rag/internal/queue"
	"github.com/szymonrychu/any-rag/internal/rag"
)

// JobsDialect holds what differs between the SQL dialects for the jobs table.
// Statements are written with "?" placeholders and the tokens {now} (current
// time as stored), {later} (now plus one duration argument) and {json} (one
// JSON argument); Rewrite turns them into the dialect.
type JobsDialect struct {
	Rewrite func(string) string
	// Duration converts the {later} argument.
	Duration func(time.Duration) any
	// SkipLocked ends the claim subquery (Postgres FOR UPDATE SKIP LOCKED;
	// SQLite needs nothing, its single writer serialises claims).
	SkipLocked string
	// Notify sends the cross-process wake-up hint after an enqueue (nil: none).
	Notify func(ctx context.Context, db *sql.DB) error
	// Listen delivers cross-process hints to wake until ctx ends; it returns
	// once listening (nil: in-process hints only).
	Listen func(ctx context.Context, db *sql.DB, wake chan<- struct{}) error
}

// Jobs implements queue.Backend, EnqueueJob, GetJob and ListJobs over database/sql for
// both stores. Every transition is one status-guarded UPDATE.
type Jobs struct {
	db   *sql.DB
	d    JobsDialect
	q    map[string]string
	wake chan struct{}
}

const (
	jobEnqueue = `INSERT INTO jobs (id, tenant_id, kind, payload, dedup_key, max_attempts) VALUES (?, ?, ?, {json}, ?, ?)
		ON CONFLICT (tenant_id, kind, dedup_key) WHERE dedup_key <> '' AND status IN ('queued', 'running')
		DO UPDATE SET payload = excluded.payload, updated_at = {now} RETURNING id`
	// The candidate CTE is materialised so the LIMIT and the row locks are
	// evaluated once (a planner may otherwise re-run an IN subquery).
	jobClaim = `WITH c AS MATERIALIZED (SELECT id FROM jobs WHERE status = 'queued' AND run_after <= {now}
			ORDER BY run_after, id LIMIT ?{skip})
		UPDATE jobs SET status = 'running', lease_owner = ?, lease_until = {later}, attempts = attempts + 1, updated_at = {now}
		WHERE status = 'queued' AND id IN (SELECT id FROM c)
		RETURNING id, tenant_id, kind, payload, attempts, max_attempts`
	jobGuard  = ` WHERE id = ? AND lease_owner = ? AND status = 'running'`
	jobExtend = `UPDATE jobs SET lease_until = {later}, updated_at = {now}` + jobGuard
	// A payload replaced while the job ran (dedup, latest wins) queues it again.
	jobComplete = `UPDATE jobs SET status = CASE WHEN payload = {json} THEN 'done' ELSE 'queued' END,
		attempts = CASE WHEN payload = {json} THEN attempts ELSE 0 END,
		lease_owner = '', lease_until = NULL, run_after = {now}, updated_at = {now}` + jobGuard
	jobFail = `UPDATE jobs SET status = CASE WHEN payload <> {json} THEN 'queued' WHEN ? THEN 'failed'
			WHEN attempts >= max_attempts THEN 'dead' ELSE 'queued' END,
		attempts = CASE WHEN payload <> {json} THEN 0 ELSE attempts END,
		last_error = ?, lease_owner = '', lease_until = NULL,
		run_after = CASE WHEN payload <> {json} THEN {now} ELSE {later} END, updated_at = {now}` + jobGuard
	jobReap = `UPDATE jobs SET status = CASE WHEN attempts >= max_attempts THEN 'dead' ELSE 'queued' END,
		last_error = 'lease expired', lease_owner = '', lease_until = NULL, run_after = {now}, updated_at = {now}
		WHERE status = 'running' AND lease_until < {now}`
	jobGet = `SELECT id, kind, status, attempts, last_error, created_at, updated_at FROM jobs WHERE tenant_id = ? AND id = ?`
)

// NewJobs prepares the statements of d over db.
func NewJobs(db *sql.DB, d JobsDialect) *Jobs {
	j := &Jobs{db: db, d: d, q: map[string]string{}, wake: make(chan struct{}, 1)}
	for _, s := range []string{jobEnqueue, jobClaim, jobExtend, jobComplete, jobFail, jobReap, jobGet} {
		j.q[s] = d.Rewrite(strings.ReplaceAll(s, "{skip}", d.SkipLocked))
	}
	return j
}

func (j *Jobs) hint() {
	select {
	case j.wake <- struct{}{}:
	default:
	}
}

// EnqueueJob inserts a job or coalesces it with the queued or running job of
// the same dedup key, then sends a wake-up hint.
func (j *Jobs) EnqueueJob(ctx context.Context, p rag.Principal, e queue.Enqueue) (rag.JobID, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return "", err
	}
	payload := string(e.Payload)
	if payload == "" {
		payload = "{}"
	}
	attempts := e.MaxAttempts
	if attempts < 1 {
		attempts = queue.DefaultMaxAttempts
	}
	var got rag.JobID
	if err := j.db.QueryRowContext(ctx, j.q[jobEnqueue], id.String(), p.TenantID, e.Kind, payload, e.DedupKey, attempts).Scan(&got); err != nil {
		return "", fmt.Errorf("enqueue %s: %w", e.Kind, err)
	}
	j.hint()
	if j.d.Notify != nil {
		if err := j.d.Notify(ctx, j.db); err != nil {
			return "", fmt.Errorf("enqueue %s: notify: %w", e.Kind, err)
		}
	}
	return got, nil
}

// ClaimJobs moves up to limit due jobs to running under a fresh owner token.
func (j *Jobs) ClaimJobs(ctx context.Context, worker string, lease time.Duration, limit int) ([]queue.Claimed, error) {
	token, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	owner := worker + "/" + token.String()
	rows, err := j.db.QueryContext(ctx, j.q[jobClaim], limit, owner, j.d.Duration(lease))
	if err != nil {
		return nil, fmt.Errorf("claim jobs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []queue.Claimed
	for rows.Next() {
		c := queue.Claimed{Owner: owner}
		var payload []byte
		if err := rows.Scan(&c.ID, &c.TenantID, &c.Kind, &payload, &c.Attempts, &c.MaxAttempts); err != nil {
			return nil, err
		}
		c.Payload = payload
		out = append(out, c)
	}
	return out, rows.Err()
}

// guarded runs a lease-guarded update; no row means the lease is lost.
func (j *Jobs) guarded(ctx context.Context, stmt string, c queue.Claimed, args ...any) error {
	res, err := j.db.ExecContext(ctx, j.q[stmt], append(args, c.ID, c.Owner)...)
	if err != nil {
		return fmt.Errorf("job %s: %w", c.ID, err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return errors.Join(fmt.Errorf("job %s: %w", c.ID, queue.ErrLeaseLost), err)
	}
	return nil
}

// ExtendLease is the heartbeat.
func (j *Jobs) ExtendLease(ctx context.Context, c queue.Claimed, lease time.Duration) error {
	return j.guarded(ctx, jobExtend, c, j.d.Duration(lease))
}

// CompleteJob marks c done, or queued again when its payload was replaced.
func (j *Jobs) CompleteJob(ctx context.Context, c queue.Claimed) error {
	if err := j.guarded(ctx, jobComplete, c, string(c.Payload), string(c.Payload)); err != nil {
		return err
	}
	j.hint()
	return nil
}

// FailJob queues c again after retryIn, or marks it dead or failed.
func (j *Jobs) FailJob(ctx context.Context, c queue.Claimed, cause string, retryIn time.Duration, permanent bool) error {
	return j.guarded(ctx, jobFail, c, string(c.Payload), permanent, string(c.Payload), cause, string(c.Payload), j.d.Duration(retryIn))
}

// ReapJobs requeues running jobs whose lease expired.
func (j *Jobs) ReapJobs(ctx context.Context) (int, error) {
	res, err := j.db.ExecContext(ctx, j.q[jobReap])
	if err != nil {
		return 0, fmt.Errorf("reap jobs: %w", err)
	}
	n, err := res.RowsAffected()
	if n > 0 {
		j.hint()
	}
	return int(n), err
}

// JobWakeups returns the hint channel, listening across processes when the
// dialect can.
func (j *Jobs) JobWakeups(ctx context.Context) (<-chan struct{}, error) {
	if j.d.Listen != nil {
		if err := j.d.Listen(ctx, j.db, j.wake); err != nil {
			return nil, err
		}
	}
	return j.wake, nil
}

// GetJob returns a job of the principal's tenant.
func (j *Jobs) GetJob(ctx context.Context, p rag.Principal, id rag.JobID) (rag.Job, error) {
	var out rag.Job
	err := j.db.QueryRowContext(ctx, j.q[jobGet], p.TenantID, id).Scan(&out.ID, &out.Kind, &out.Status, &out.Attempts,
		&out.LastError, timeScan{&out.CreatedAt}, timeScan{&out.UpdatedAt})
	if errors.Is(err, sql.ErrNoRows) {
		return rag.Job{}, fmt.Errorf("job %s: %w", id, rag.ErrNotFound)
	}
	return out, err
}

// ListJobs returns the principal's tenant's jobs, newest first, narrowed by
// the filter's status and kind; a limit below 1 means 50.
func (j *Jobs) ListJobs(ctx context.Context, p rag.Principal, f rag.JobFilter) ([]rag.Job, error) {
	q := `SELECT id, kind, status, attempts, last_error, created_at, updated_at FROM jobs WHERE tenant_id = ?`
	args := []any{p.TenantID}
	if f.Status != "" {
		q += ` AND status = ?`
		args = append(args, f.Status)
	}
	if f.Kind != "" {
		q += ` AND kind = ?`
		args = append(args, f.Kind)
	}
	limit := f.Limit
	if limit < 1 {
		limit = 50
	}
	rows, err := j.db.QueryContext(ctx, j.d.Rewrite(q+` ORDER BY created_at DESC, id DESC LIMIT ?`), append(args, limit)...)
	if err != nil {
		return nil, fmt.Errorf("list jobs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []rag.Job
	for rows.Next() {
		var jb rag.Job
		if err := rows.Scan(&jb.ID, &jb.Kind, &jb.Status, &jb.Attempts, &jb.LastError, timeScan{&jb.CreatedAt}, timeScan{&jb.UpdatedAt}); err != nil {
			return nil, err
		}
		out = append(out, jb)
	}
	return out, rows.Err()
}

// timeScan reads a timestamp stored natively (Postgres) or as UTC text in
// TimeLayout (SQLite).
type timeScan struct{ t *time.Time }

func (s timeScan) Scan(src any) error {
	switch v := src.(type) {
	case time.Time:
		*s.t = v
		return nil
	case string:
		return s.parse(v)
	case []byte:
		return s.parse(string(v))
	}
	return fmt.Errorf("scan time: unsupported %T", src)
}

func (s timeScan) parse(v string) (err error) {
	*s.t, err = time.Parse(TimeLayout, v)
	return err
}
