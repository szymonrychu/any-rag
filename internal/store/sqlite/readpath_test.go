package sqlite

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/access"
	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/oidcsession"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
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

func TestSessionReadDoesNotWaitForOpenWriteTx(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "any-rag.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := s.Sessions().Create(ctx, oidcsession.Record{ID: "a", Version: 1, Data: "x"}); err != nil {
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
	read := make(chan bool, 1)
	go func() { _, ok, err := s.Sessions().Get(ctx, "a"); read <- ok && err == nil }()
	select {
	case ok := <-read:
		if !ok {
			t.Fatal("session not read")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("session read blocked behind an open write transaction")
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

func TestDefaultLocalPrincipalReadsWhatItWrites(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "any-rag.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	cfg := config.Default()
	rules, err := access.New(config.Access{Rules: []config.AccessRule{{Collection: "*", Path: "**", Read: []string{"team"}, Write: []string{"team"}}}})
	if err != nil {
		t.Fatal(err)
	}
	p := rules.Resolve(access.LocalPrincipal(cfg.Local.Principal, "default"))
	space, err := s.RegisterSpace(ctx, embed.Space{Provider: "stub", Model: "m", Dims: 3}, 256)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateCollection(ctx, rag.Principal{TenantID: "default", Admin: true}, rag.CollectionSpec{Name: "c"}, space); err != nil {
		t.Fatal(err)
	}
	ref := rag.DocRef{Collection: "c", Path: "a.md"}
	st, err := rules.AuthorizeWrite(p, ref)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutDocument(ctx, p, store.DocumentWrite{Ref: ref, ContentHash: "h", OriginInstanceID: "o", ReadGroups: st.Read, WriteGroups: st.Write}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetDocument(ctx, p, ref); err != nil {
		t.Errorf("local principal cannot read its own write: %v", err)
	}
}
