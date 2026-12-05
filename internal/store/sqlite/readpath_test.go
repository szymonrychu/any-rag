package sqlite

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/rag"
)

func TestReadDoesNotWaitForOpenWriteTx(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "any-rag.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	p := rag.Principal{Subject: "u", TenantID: "default"}
	space, err := s.RegisterSpace(ctx, embed.Space{Provider: "stub", Model: "m", Dims: 3}, 256)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateCollection(ctx, p, rag.CollectionSpec{Name: "c"}, space); err != nil {
		t.Fatal(err)
	}

	held, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- s.tx(ctx, func(*sql.Tx) error {
			close(held)
			<-release
			return nil
		})
	}()
	<-held
	defer func() {
		close(release)
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()

	read := make(chan error, 1)
	go func() { _, err := s.ListCollections(ctx, p); read <- err }()
	select {
	case err := <-read:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("read blocked behind an open write transaction")
	}
}

func TestReadOnlyPoolRejectsWrites(t *testing.T) {
	s, err := Open(context.Background(), filepath.Join(t.TempDir(), "any-rag.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if _, err := s.ro.Exec("INSERT INTO tenants (id, name) VALUES ('x', 'x')"); err == nil {
		t.Error("read-only pool accepted a write")
	}
}
