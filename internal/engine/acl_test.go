package engine_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/access"
	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/engine"
	"github.com/szymonrychu/any-rag/internal/queue"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
	"github.com/szymonrychu/any-rag/internal/store/sqlite"
)

func rules(t *testing.T, read string) *access.Rules {
	t.Helper()
	r, err := access.New(config.Access{Rules: []config.AccessRule{{Collection: "*", Path: "**", Read: []string{read}, Write: []string{"w"}}}})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestChangedRulesEnqueueOneRestampThatRestamps(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	admin := rag.Principal{Subject: "a", TenantID: "default", Admin: true}
	space, err := st.RegisterSpace(ctx, embed.Space{Provider: "stub", Model: "m", Dims: 3}, 64)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateCollection(ctx, admin, rag.CollectionSpec{Name: "docs"}, space); err != nil {
		t.Fatal(err)
	}
	ref := rag.DocRef{Collection: "docs", Path: "a.md"}
	old := rules(t, "old")
	stamp, _ := old.Match(ref)
	if _, err := st.PutDocument(ctx, admin, store.DocumentWrite{Ref: ref, ContentHash: "h", ACLRuleID: stamp.RuleID,
		ACLConfigHash: old.Hash(), ReadGroups: stamp.Read, WriteGroups: stamp.Write}); err != nil {
		t.Fatal(err)
	}

	if _, ok, err := engine.EnqueueRestamp(ctx, st, old, admin); err != nil || ok {
		t.Fatalf("unchanged rules enqueued a restamp (%v)", err)
	}
	cur := rules(t, "new")
	first, ok, err := engine.EnqueueRestamp(ctx, st, cur, admin)
	if err != nil || !ok {
		t.Fatalf("changed rules: enqueued %v, %v", ok, err)
	}
	if again, _, _ := engine.EnqueueRestamp(ctx, st, cur, admin); again != first {
		t.Fatalf("second start enqueued %s next to %s", again, first)
	}
	w := &queue.Worker{Backend: st, Name: "t", Lease: time.Minute,
		Handlers: map[rag.JobKind]queue.Handler{rag.JobRestampACL: engine.RestampHandler(st, cur)}}
	if err := w.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if j, err := st.GetJob(ctx, admin, first); err != nil || j.Status != rag.JobDone {
		t.Fatalf("restamp job = %+v, %v", j, err)
	}
	if _, err := st.GetDocument(ctx, rag.Principal{TenantID: "default", Groups: []string{"new"}}, ref); err != nil {
		t.Fatalf("new group cannot read after restamp: %v", err)
	}
	if _, err := st.GetDocument(ctx, rag.Principal{TenantID: "default", Groups: []string{"old"}}, ref); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("old group still reads after restamp: %v", err)
	}
}
