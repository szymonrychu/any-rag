package migrations

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

func TestUriPath(t *testing.T) {
	tests := []struct{ name, path, volume, want string }{
		{"unix", "/tmp/a.db", "", "/tmp/a.db"},
		{"drive letter", "C:/dir/f.db", "C:", "/C:/dir/f.db"},
		{"unc", "//host/share/f.db", `\\host\share`, "////host/share/f.db"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := uriPath(tc.path, tc.volume); got != tc.want {
				t.Errorf("uriPath(%q, %q) = %q, want %q", tc.path, tc.volume, got, tc.want)
			}
		})
	}
}

// busyError provokes a real SQLITE_BUSY: a second connection without
// busy_timeout asks for the write lock another connection holds.
func busyError(t *testing.T) error {
	t.Helper()
	path := filepath.Join(t.TempDir(), "busy.db")
	// Every handle is closed in t.Cleanup (registered after TempDir, so it runs first):
	// Windows cannot delete a file a *sql.Conn still holds,
	// and db.Close does not close a checked-out conn.
	open := func() *sql.Conn {
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		c, err := db.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	holder, other := open(), open()
	if _, err := holder.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = holder.ExecContext(context.Background(), "ROLLBACK") })
	_, err := other.ExecContext(context.Background(), "BEGIN IMMEDIATE")
	if err == nil {
		t.Fatal("want SQLITE_BUSY")
	}
	return err
}

func TestIsBusyMatchesSQLiteBusyOnly(t *testing.T) {
	if !isBusy(busyError(t)) {
		t.Error("real SQLITE_BUSY not recognised")
	}
	if isBusy(errors.New("database is locked")) {
		t.Error("a plain error with BUSY-like text must not match")
	}
	if isBusy(nil) {
		t.Error("nil is not busy")
	}
}

func TestRetryBusyRetriesUntilSuccess(t *testing.T) {
	busy := busyError(t)
	calls := 0
	err := retryBusy(context.Background(), func() error {
		calls++
		if calls < 3 {
			return busy
		}
		return nil
	})
	if err != nil || calls != 3 {
		t.Errorf("err = %v after %d calls, want nil after 3", err, calls)
	}
}

func TestRetryBusyStopsWhenContextEndsDuringBackoff(t *testing.T) {
	busy := busyError(t)
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	err := retryBusy(ctx, func() error {
		calls++
		cancel()
		return busy
	})
	if !errors.Is(err, context.Canceled) || calls != 1 {
		t.Errorf("err = %v after %d calls, want context.Canceled after 1", err, calls)
	}
}

func TestRetryBusyReturnsNonBusyErrorAtOnce(t *testing.T) {
	boom := errors.New("boom")
	calls := 0
	if err := retryBusy(context.Background(), func() error { calls++; return boom }); !errors.Is(err, boom) || calls != 1 {
		t.Errorf("err = %v after %d calls", err, calls)
	}
}
