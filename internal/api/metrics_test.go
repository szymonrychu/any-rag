package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/szymonrychu/any-rag/internal/api"
	"github.com/szymonrychu/any-rag/internal/metrics"
	"github.com/szymonrychu/any-rag/internal/rag"
)

type missingDocs struct{ rag.Service }

func (missingDocs) GetDocument(context.Context, rag.Principal, rag.DocRef, rag.GetOptions) (rag.Document, error) {
	return rag.Document{}, rag.ErrNotFound
}

func newMetricsServer(t *testing.T, o api.Options) string {
	t.Helper()
	ts := httptest.NewServer(api.New(o).Handler())
	t.Cleanup(ts.Close)
	return ts.URL
}

// Requests are counted by route pattern, never by raw path.
func TestMetricsCountRequestsByRoutePattern(t *testing.T) {
	for name, tc := range map[string]struct{ path, want string }{
		"plain route": {"/healthz", `anyrag_http_requests_total{code="2xx",method="GET",route="GET /healthz"} 1`},
		"parameterised route": {"/api/v1/collections/docs/documents/a/b.md",
			`anyrag_http_requests_total{code="4xx",method="GET",route="GET /api/v1/collections/{c}/documents/{path...}"} 1`},
		"unknown path": {"/no/such/path/1234",
			`anyrag_http_requests_total{code="4xx",method="GET",route="unmatched"} 1`},
		"unknown path under the UI catch-all": {"/no/such/path/1234",
			`anyrag_http_requests_total{code="2xx",method="GET",route="/"} 1`},
	} {
		t.Run(name, func(t *testing.T) {
			o := api.Options{Service: missingDocs{}, Auth: api.Local(rag.Principal{}), Metrics: metrics.New("test", "abc")}
			if strings.Contains(name, "UI") {
				o.UI = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
			}
			ts := newMetricsServer(t, o)
			do(t, "GET", ts+tc.path, "", nil)
			code, body := do(t, "GET", ts+"/metrics", "", nil)
			wantStatus(t, code, body, http.StatusOK)
			if !strings.Contains(string(body), tc.want+"\n") {
				t.Fatalf("metrics lack %q:\n%s", tc.want, body)
			}
			if strings.Contains(string(body), "no/such/path") {
				t.Fatalf("metrics carry the raw path:\n%s", body)
			}
		})
	}
}

// Without Metrics (local and CLI modes) there is no /metrics.
func TestMetricsAbsentWithoutMetrics(t *testing.T) {
	ts := newMetricsServer(t, api.Options{Service: missingDocs{}, Auth: api.Local(rag.Principal{})})
	code, body := do(t, "GET", ts+"/metrics", "", nil)
	wantStatus(t, code, body, http.StatusNotFound)
}
