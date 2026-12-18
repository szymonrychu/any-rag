package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/szymonrychu/any-rag/internal/oidcsession"
)

// SessionsSQL is the store of the web UI's browser sessions (ui_sessions) over
// database/sql for both stores. The table has no tenant: a session exists
// before a tenant is chosen. It is no part of BackupTables, so a backup never
// touches it. Every write compares on the version in one statement, so
// replicas share a session without a lock held over a network call.
type SessionsSQL struct {
	db      *sql.DB
	ro      *sql.DB // reads; the write pool when the store has no separate read pool
	rewrite func(string) string
}

var _ oidcsession.Store = (*SessionsSQL)(nil)

// NewSessions is the oidcsession.Store writing through db and reading through
// ro (the same pool when there is only one); rewrite turns the "?"
// placeholders into the dialect's.
func NewSessions(db, ro *sql.DB, rewrite func(string) string) *SessionsSQL {
	return &SessionsSQL{db: db, ro: ro, rewrite: rewrite}
}

// ms is a time as unix milliseconds, 0 for none.
func ms(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func fromMS(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return time.UnixMilli(v)
}

func (q *SessionsSQL) exec(ctx context.Context, query string, args ...any) (int64, error) {
	res, err := q.db.ExecContext(ctx, q.rewrite(query), args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (q *SessionsSQL) Create(ctx context.Context, r oidcsession.Record) error {
	_, err := q.exec(ctx, `INSERT INTO ui_sessions (id, version, data, refresh_at, expires_at, ends_at, lease_until, ended_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.Version, r.Data, ms(r.RefreshAt), ms(r.ExpiresAt), ms(r.EndsAt), ms(r.LeaseUntil), ms(r.EndedAt))
	return err
}

func (q *SessionsSQL) Get(ctx context.Context, id string) (oidcsession.Record, bool, error) {
	var r oidcsession.Record
	var refresh, expires, ends, lease, ended int64
	err := q.ro.QueryRowContext(ctx, q.rewrite(`SELECT id, version, data, refresh_at, expires_at, ends_at, lease_until, ended_at FROM ui_sessions WHERE id = ?`), id).
		Scan(&r.ID, &r.Version, &r.Data, &refresh, &expires, &ends, &lease, &ended)
	if errors.Is(err, sql.ErrNoRows) {
		return oidcsession.Record{}, false, nil
	}
	if err != nil {
		return oidcsession.Record{}, false, err
	}
	r.RefreshAt, r.ExpiresAt, r.EndsAt, r.LeaseUntil, r.EndedAt = fromMS(refresh), fromMS(expires), fromMS(ends), fromMS(lease), fromMS(ended)
	return r, true, nil
}

func (q *SessionsSQL) Lease(ctx context.Context, id string, version int64, now, until time.Time) (bool, error) {
	n, err := q.exec(ctx, `UPDATE ui_sessions SET lease_until = ? WHERE id = ? AND version = ? AND ended_at = 0 AND lease_until <= ?`,
		ms(until), id, version, ms(now))
	return n == 1, err
}

func (q *SessionsSQL) Save(ctx context.Context, r oidcsession.Record) (bool, error) {
	n, err := q.exec(ctx, `UPDATE ui_sessions SET data = ?, version = version + 1, refresh_at = ?, expires_at = ?, ends_at = ?, lease_until = 0
		WHERE id = ? AND version = ? AND ended_at = 0`, r.Data, ms(r.RefreshAt), ms(r.ExpiresAt), ms(r.EndsAt), r.ID, r.Version)
	return n == 1, err
}

func (q *SessionsSQL) End(ctx context.Context, id string, version int64, at time.Time, data string) (bool, error) {
	n, err := q.exec(ctx, `UPDATE ui_sessions SET data = ?, version = version + 1, ended_at = ?, lease_until = 0
		WHERE id = ? AND version = ? AND ended_at = 0`, data, ms(at), id, version)
	return n == 1, err
}

func (q *SessionsSQL) Delete(ctx context.Context, id string) error {
	_, err := q.exec(ctx, `DELETE FROM ui_sessions WHERE id = ?`, id)
	return err
}

func (q *SessionsSQL) Purge(ctx context.Context, before time.Time) error {
	_, err := q.exec(ctx, `DELETE FROM ui_sessions WHERE (ended_at > 0 AND ended_at < ?) OR (ends_at > 0 AND ends_at < ?)`, ms(before), ms(before))
	return err
}
