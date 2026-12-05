package store

import "github.com/szymonrychu/any-rag/internal/rag"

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
	ID      rag.DocumentID
	Version int64
	Deleted bool
}

// ChangeRow is one row of the changes feed to append.
type ChangeRow struct {
	Tenant     rag.TenantID
	Collection rag.CollectionID
	Document   rag.DocumentID
	Version    int64
	Op         rag.ChangeOp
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
