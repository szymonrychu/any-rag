package postgres_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/szymonrychu/any-rag/internal/store"
	"github.com/szymonrychu/any-rag/internal/store/postgres"
	"github.com/szymonrychu/any-rag/internal/store/storetest"
)

// open returns a store on its own fresh database inside the server named by
// ANY_RAG_TEST_POSTGRES_URL (CI provides it), so packages testing in parallel
// never share state. Without the variable the test is skipped.
func open(t *testing.T) store.Store {
	t.Helper()
	base := os.Getenv("ANY_RAG_TEST_POSTGRES_URL")
	if base == "" {
		t.Skip("ANY_RAG_TEST_POSTGRES_URL not set; the Postgres store is proven in CI")
	}
	admin, err := sql.Open("pgx", base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	name := "store_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.Exec(fmt.Sprintf("CREATE DATABASE %s", name)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(fmt.Sprintf("DROP DATABASE %s WITH (FORCE)", name)) })
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	s, err := postgres.Open(context.Background(), u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestConformancePart1(t *testing.T) { storetest.Run(t, open) }
