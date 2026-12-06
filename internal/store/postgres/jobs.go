package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/szymonrychu/any-rag/internal/store"
)

// jobsChannel carries the LISTEN/NOTIFY wake-up hint; polling stays the truth.
const jobsChannel = "any_rag_jobs"

// jobsDialect claims with FOR UPDATE SKIP LOCKED, so concurrent replicas
// never block on or double-claim a row.
var jobsDialect = store.JobsDialect{
	Rewrite: func(q string) string {
		q = strings.NewReplacer("{now}", "now()", "{later}", "now() + make_interval(secs => ?)", "{json}", "?::jsonb",
			"{ts}", "CAST(CAST(? AS text) AS timestamptz)", "{edge_ms}", "date_trunc('milliseconds', edges.updated_at)",
			"{groups}", "SELECT jsonb_array_elements_text(?::jsonb)").Replace(q)
		var b strings.Builder
		n := 0
		for _, r := range q {
			if r == '?' {
				n++
				fmt.Fprintf(&b, "$%d", n)
				continue
			}
			b.WriteRune(r)
		}
		return b.String()
	},
	Duration:   func(d time.Duration) any { return d.Seconds() },
	SkipLocked: " FOR UPDATE SKIP LOCKED",
	Notify: func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, "SELECT pg_notify($1, '')", jobsChannel)
		return err
	},
	Listen: listen,
}

// listen holds one connection in LISTEN until ctx ends, reconnecting after
// errors (a hint is sent on reconnect, since notifications may have been
// missed). It returns once the first LISTEN succeeded.
func listen(ctx context.Context, db *sql.DB, wake chan<- struct{}) error {
	ready := make(chan error, 1)
	go func() {
		var once sync.Once
		for ctx.Err() == nil {
			err := listenOnce(ctx, db, wake, func() { once.Do(func() { ready <- nil }) })
			failedFirst := false
			once.Do(func() { ready <- err; failedFirst = true })
			if failedFirst {
				return
			}
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
		}
	}()
	return <-ready
}

// listenOnce returns only with an error (including ctx ending).
func listenOnce(ctx context.Context, db *sql.DB, wake chan<- struct{}, listening func()) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	return conn.Raw(func(dc any) error {
		c, ok := dc.(*stdlib.Conn)
		if !ok {
			return errors.New("listen: not a pgx connection")
		}
		if _, err := c.Conn().Exec(ctx, "LISTEN "+jobsChannel); err != nil {
			return err
		}
		listening()
		hint(wake)
		for {
			if _, err := c.Conn().WaitForNotification(ctx); err != nil {
				return err
			}
			hint(wake)
		}
	})
}

func hint(wake chan<- struct{}) {
	select {
	case wake <- struct{}{}:
	default:
	}
}
