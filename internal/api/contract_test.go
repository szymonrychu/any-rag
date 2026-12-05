package api_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/szymonrychu/any-rag/internal/api"
	"github.com/szymonrychu/any-rag/internal/rag"
)

type openAPI struct {
	// Path items also hold parameters (a list), so operations stay untyped.
	Paths map[string]map[string]any `yaml:"paths"`
}

func stringsReader(s string) *strings.Reader { return strings.NewReader(s) }

// TestOpenAPIDocumentsEveryRoute walks every registered route: the document
// must list exactly the routes the server registers, and each route's answer
// to an empty request must be a documented status.
func TestOpenAPIDocumentsEveryRoute(t *testing.T) {
	raw, err := os.ReadFile("../../docs/reference/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc openAPI
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	documented := map[string][]string{} // "METHOD /path" -> statuses
	for path, ops := range doc.Paths {
		for method, op := range ops {
			if !slices.Contains([]string{"get", "post", "put", "patch", "delete"}, method) {
				continue
			}
			var statuses []string
			for s := range op.(map[string]any)["responses"].(map[string]any) {
				statuses = append(statuses, s)
			}
			documented[strings.ToUpper(method)+" "+path] = statuses
		}
	}
	srv := api.New(api.Options{Service: stubService{}, Auth: api.Local(rag.Principal{})})
	ts := newTestServerFor(t, srv)
	routes := api.Routes()
	for _, rt := range routes {
		method, pattern, _ := strings.Cut(rt, " ")
		pattern = strings.ReplaceAll(pattern, "...}", "}")
		statuses, ok := documented[method+" "+pattern]
		if !ok {
			t.Errorf("route %s is not in openapi.yaml", rt)
			continue
		}
		url := ts.URL + strings.NewReplacer("{c}", "docs", "{id}", "x", "{path}", "a.md").Replace(pattern)
		req, _ := http.NewRequest(method, url, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if !slices.Contains(statuses, strconv.Itoa(resp.StatusCode)) {
			t.Errorf("%s answered %d, documented %v", rt, resp.StatusCode, statuses)
		}
	}
	if len(documented) != len(routes) {
		t.Errorf("openapi.yaml documents %d operations, the server registers %d routes", len(documented), len(routes))
	}
}

// stubService answers every call with not-found, enough to exercise routing.
type stubService struct{ rag.Service }

func (stubService) ListCollections(context.Context, rag.Principal) ([]rag.Collection, error) {
	return nil, nil
}

func (stubService) DeleteCollection(context.Context, rag.Principal, string) error {
	return rag.ErrNotFound
}

func (stubService) GetDocument(context.Context, rag.Principal, rag.DocRef) (rag.Document, error) {
	return rag.Document{}, rag.ErrNotFound
}

func (stubService) DeleteDocument(context.Context, rag.Principal, rag.DocRef) error {
	return rag.ErrNotFound
}

func (stubService) GetChunk(context.Context, rag.Principal, rag.ChunkID) (rag.Chunk, error) {
	return rag.Chunk{}, rag.ErrNotFound
}

func (stubService) Job(context.Context, rag.Principal, rag.JobID) (rag.Job, error) {
	return rag.Job{}, rag.ErrNotFound
}

func (stubService) ListJobs(context.Context, rag.Principal, rag.JobFilter) ([]rag.Job, error) {
	return nil, rag.ErrNotImplemented
}

func (stubService) Changes(context.Context, rag.Principal, rag.ChangesRequest) (io.ReadCloser, error) {
	return nil, rag.ErrNotImplemented
}

func (stubService) Apply(context.Context, rag.Principal, io.ReadCloser, rag.ApplyOptions) (rag.ApplyReport, error) {
	return rag.ApplyReport{}, rag.ErrNotImplemented
}

func (stubService) Whoami(_ context.Context, p rag.Principal) (rag.Principal, error) { return p, nil }

func newTestServerFor(t *testing.T, srv *api.Server) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts
}
