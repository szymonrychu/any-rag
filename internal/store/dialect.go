package store

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/szymonrychu/any-rag/internal/rag"
)

// Values and shapes both dialects share.
const (
	DefaultChangeLimit = 100
	ModeRead           = "read"
	ModeWrite          = "write"
	StatusPending      = "pending"
)

// TimeLayout is the format of every SQLite timestamp column (see the
// migration defaults). SQLite only: Postgres uses native timestamps.
const TimeLayout = "2006-01-02T15:04:05.000Z"

// DocRow is the part of a document row a write needs.
type DocRow struct {
	ID          rag.DocumentID
	Version     int64
	Deleted     bool
	ContentHash string
}

// ChangeRow is one row of the changes feed to append.
type ChangeRow struct {
	Tenant     rag.TenantID
	Collection rag.CollectionID
	Document   rag.DocumentID
	Version    int64
	Op         rag.ChangeOp
	// ContentHash is what the row wrote ("" for a delete), ParentHash what it replaced.
	ContentHash, ParentHash string
}

// EachGroup calls fn for every (mode, group) pair of a stamp, read groups first.
func EachGroup(read, write []string, fn func(mode, group string) error) error {
	for _, set := range []struct {
		mode   string
		groups []string
	}{{ModeRead, read}, {ModeWrite, write}} {
		for _, g := range set.groups {
			if err := fn(set.mode, g); err != nil {
				return err
			}
		}
	}
	return nil
}

// CheckCursor returns rag.ErrCursorExpired when 0 < after < the collection's
// gc_seq, read by query (tenant and collection id arguments): tombstones after
// that cursor were removed, so the reader could miss deletes.
func CheckCursor(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, after int64, query string, args ...any) error {
	var gc int64
	if err := q.QueryRowContext(ctx, query, args...).Scan(&gc); err != nil {
		return err
	}
	if after > 0 && after < gc {
		return fmt.Errorf("cursor %d is older than the kept tombstones (%d): %w", after, gc, rag.ErrCursorExpired)
	}
	return nil
}
