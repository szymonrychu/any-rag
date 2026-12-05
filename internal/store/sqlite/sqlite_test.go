package sqlite_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/szymonrychu/any-rag/internal/store"
	"github.com/szymonrychu/any-rag/internal/store/sqlite"
	"github.com/szymonrychu/any-rag/internal/store/storetest"
)

func open(t *testing.T) store.Store { return openWith(t) }

func openWith(t *testing.T, opts ...sqlite.Option) store.Store {
	t.Helper()
	s, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "any-rag.db"), opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestConformancePart1(t *testing.T) { storetest.Run(t, open) }

func TestConformanceQueue(t *testing.T) { storetest.RunQueue(t, open) }

func TestConformanceVectorVec0(t *testing.T) { storetest.RunVector(t, open, true) }
func TestConformanceLexical(t *testing.T)    { storetest.RunLexical(t, open) }
func TestConformanceEmbedding(t *testing.T)  { storetest.RunEmbedding(t, open) }

func TestConformanceVectorBruteForce(t *testing.T) {
	storetest.RunVector(t, func(t *testing.T) store.Store { return openWith(t, sqlite.BruteForce()) }, true)
}

func TestReopenKeepsInstanceIDAndData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "any-rag.db")
	ctx := context.Background()
	first, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := first.InstanceID(ctx)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Close() }()
	if again, _ := second.InstanceID(ctx); again != id {
		t.Errorf("instance id after reopen = %q, want %q", again, id)
	}
}

func TestOpenRejectsInMemoryPaths(t *testing.T) {
	for _, path := range []string{":memory:", "file::memory:", "file:x?mode=memory&cache=shared"} {
		s, err := sqlite.Open(context.Background(), path)
		if err == nil {
			_ = s.Close()
			t.Errorf("Open(%q) succeeded, want an error", path)
		}
	}
}
