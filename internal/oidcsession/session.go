// Package oidcsession is the browser session of an OIDC web UI: a random
// handle in a cookie, the tokens and the identity sealed in a database row, and
// a refresh that runs only when someone uses the session. The identity provider
// alone decides how long a login lasts: this package has no lifetime of its own.
//
// It imports nothing from the module it sits in (the standard library,
// go-oidc and x/oauth2 only), and the app supplies a Store over its own
// database and a Map from claims to its identity. The very same files are
// copied byte for byte to every repo that has a web login, so the copies must
// stay identical; the reference copy is any-skills.
package oidcsession

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// Record is one session row. Data is the sealed payload; every time is zero
// when there is none.
type Record struct {
	ID         string // hex SHA-256 of the cookie value
	Version    int64  // raised by every Save and End
	Data       string
	RefreshAt  time.Time // from when a request refreshes
	ExpiresAt  time.Time // until when the identity may be used
	EndsAt     time.Time // when the identity provider's session ends if unused
	LeaseUntil time.Time // a refresh in progress holds the row until then
	EndedAt    time.Time
}

// Store keeps the rows. Every write compares on the version, so replicas of
// the app share one session without a database lock held over the network call.
type Store interface {
	// Create inserts a new row (version 1 is the caller's choice).
	Create(ctx context.Context, r Record) error
	// Get returns the row, ok false when there is none.
	Get(ctx context.Context, id string) (r Record, ok bool, err error)
	// Lease takes the refresh lease until the given time, only when the row has
	// that version, is not ended and has no lease alive at now.
	Lease(ctx context.Context, id string, version int64, now, until time.Time) (bool, error)
	// Save replaces Data and the times of the row if it has r.Version and is
	// not ended; it stores Version+1 and clears the lease.
	Save(ctx context.Context, r Record) (bool, error)
	// End marks the row ended at the given time with the new Data (only the
	// identity, no tokens), if it has that version and is not ended already.
	End(ctx context.Context, id string, version int64, at time.Time, data string) (bool, error)
	// Delete removes the row.
	Delete(ctx context.Context, id string) error
	// Purge removes the rows that ended, or passed their EndsAt, before the time.
	Purge(ctx context.Context, before time.Time) error
}

// Session is what a request is allowed to act as: the app's identity, as the
// Map of the Config made it, and the subject of the ID token.
type Session struct {
	Subject   string
	Identity  json.RawMessage
	ExpiresAt time.Time // until when the identity may be used (a stream tells its client)
}

var (
	// ErrNoSession is a request without a session: no cookie, or a handle with no row.
	ErrNoSession = errors.New("no session")
	// ErrEnded is a session the identity provider ended (or whose end time has
	// passed): the person must sign in again.
	ErrEnded = errors.New("session ended")
	// ErrUnavailable is a session that cannot be renewed because the identity
	// provider cannot be reached and the identity is out of date. The session is kept.
	ErrUnavailable = errors.New("identity provider unreachable")
	// ErrNotRenewed is what Peek, which never refreshes, says of an identity
	// that is past its expiry and the skew: it cannot know whether the issuer
	// is down or nobody used the session.
	ErrNotRenewed = errors.New("identity not renewed")
)
