package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/legacy"

	"github.com/szymonrychu/any-rag/internal/api"
	"github.com/szymonrychu/any-rag/internal/rag"
)

// contract sends requests to a real engine behind the API and validates each
// request and each response (status, headers, body) against openapi.yaml, so
// a field that drifts between the Go types and the document fails the test.
type contract struct {
	t      *testing.T
	router routers.Router
	base   string
	seen   map[string]bool // "METHOD /path" templates exercised
}

func newContract(t *testing.T) *contract {
	t.Helper()
	for _, ct := range []string{"text/markdown", "application/x-ndjson"} {
		openapi3filter.RegisterBodyDecoder(ct, openapi3filter.FileBodyDecoder)
	}
	doc, err := openapi3.NewLoader().LoadFromFile("../../docs/reference/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := doc.Validate(context.Background()); err != nil {
		t.Fatalf("openapi.yaml is not a valid document: %v", err)
	}
	router, err := legacy.NewRouter(doc)
	if err != nil {
		t.Fatal(err)
	}
	gate := make(chan struct{})
	close(gate)
	e := newEngine(t, gate)
	ts := httptest.NewServer(api.New(api.Options{Service: e, Auth: api.Local(e.LocalPrincipal()),
		Resource: api.NewProtectedResource("https://rag.example.com/", "https://idp.example.com")}).Handler())
	t.Cleanup(ts.Close)
	return &contract{t: t, router: router, base: ts.URL, seen: map[string]bool{}}
}

// call performs the request, validates both sides and returns the body.
func (c *contract) call(method, target, ctype string, body []byte, want int) []byte {
	c.t.Helper()
	req, err := http.NewRequest(method, c.base+target, bytes.NewReader(body))
	if err != nil {
		c.t.Fatal(err)
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	route, params, err := c.router.FindRoute(req)
	if err != nil {
		c.t.Fatalf("%s %s: no openapi route: %v", method, target, err)
	}
	c.seen[method+" "+route.Path] = true
	opts := &openapi3filter.Options{IncludeResponseStatus: true}
	in := &openapi3filter.RequestValidationInput{Request: req, PathParams: params, Route: route, Options: opts}
	if err := openapi3filter.ValidateRequest(context.Background(), in); err != nil {
		c.t.Fatalf("%s %s: request violates openapi.yaml: %v", method, target, err)
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	got, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != want {
		c.t.Fatalf("%s %s = %d, want %d; body %s", method, target, resp.StatusCode, want, got)
	}
	out := &openapi3filter.ResponseValidationInput{RequestValidationInput: in, Status: resp.StatusCode, Header: resp.Header, Options: opts}
	out.SetBodyBytes(got)
	if err := openapi3filter.ValidateResponse(context.Background(), out); err != nil {
		c.t.Fatalf("%s %s: response violates openapi.yaml: %v\nbody: %s", method, target, err, got)
	}
	return got
}

func TestOpenAPIContractHoldsForEveryRoute(t *testing.T) {
	c := newContract(t)
	const js = "application/json"

	c.call("GET", "/healthz", "", nil, 200)
	c.call("GET", "/readyz", "", nil, 200)
	c.call("GET", "/.well-known/oauth-protected-resource", "", nil, 200)
	c.call("GET", "/api/v1/whoami", "", nil, 200)
	c.call("GET", "/api/v1/tenants", "", nil, 200)
	c.call("GET", "/api/v1/collections", "", nil, 200)
	c.call("POST", "/api/v1/collections", js, []byte(`{"name":"notes","embedder":"e"}`), 201)
	c.call("POST", "/api/v1/collections", js, []byte(`{"name":"notes","embedder":"e"}`), 409)

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	w, _ := mw.CreateFormFile("file", "a.md")
	_, _ = w.Write([]byte("# A\n\nbirds sing at dawn\n"))
	_ = mw.Close()
	c.call("POST", "/api/v1/collections/notes/documents", mw.FormDataContentType(), buf.Bytes(), 202)
	var res rag.IngestResult
	raw := c.call("POST", "/api/v1/collections/notes/documents?path="+url.QueryEscape("b.md"), "text/markdown", []byte("# B\n\nbirds\n"), 202)
	if err := json.Unmarshal(raw, &res); err != nil || len(res.JobIDs) != 1 {
		t.Fatalf("ingest result %s: %v", raw, err)
	}
	c.call("POST", "/api/v1/collections/notes/documents", "text/markdown", []byte("# B"), 400)

	c.call("GET", "/api/v1/jobs/"+string(res.JobIDs[0]), "", nil, 200)
	c.call("GET", "/api/v1/jobs/nope", "", nil, 404)
	c.call("GET", "/api/v1/jobs", "", nil, 200)
	c.call("GET", "/api/v1/jobs?status=bogus", "", nil, 400)
	for q, want := range map[string]string{"": "", "?content=true": "# A\n\nbirds sing at dawn\n"} {
		var d rag.Document
		if raw := c.call("GET", "/api/v1/collections/notes/documents/a.md"+q, "", nil, 200); json.Unmarshal(raw, &d) != nil || d.Content != want {
			t.Fatalf("document%s content %q, want %q", q, d.Content, want)
		}
	}
	for q, spans := range map[string]bool{"?content=true": false, "?parts=true": true} {
		var d rag.Document
		raw := c.call("GET", "/api/v1/collections/notes/documents/a.md"+q, "", nil, 200)
		if json.Unmarshal(raw, &d) != nil || d.Content == "" || (len(d.PartSpans) > 0) != spans {
			t.Fatalf("document%s: %s", q, raw)
		}
	}
	c.call("PATCH", "/api/v1/collections/notes/documents/a.md", js, []byte(`{"set":{"k":"v"},"unset":["x"]}`), 200)
	c.call("PATCH", "/api/v1/collections/notes/documents/a.md", js, []byte(`{"set":{"Bad Key":"v"}}`), 400)
	c.call("PATCH", "/api/v1/collections/notes/documents/a.md", js, []byte(`{"set":{"uid":"u1"},"internal":true}`), 200)
	c.call("GET", "/api/v1/meta/meta/k?brief=true", "", nil, 200)
	c.call("GET", "/api/v1/meta/meta/k/v?brief=true", "", nil, 200)
	c.call("POST", "/api/v1/search", js, []byte(`{"query":"birds","brief":true}`), 200)
	c.call("GET", "/api/v1/meta/fields", "", nil, 200)
	c.call("GET", "/api/v1/meta/meta/k", "", nil, 200)
	c.call("GET", "/api/v1/meta/internal/uid/u1?limit=5", "", nil, 200)

	raw = c.call("POST", "/api/v1/search", js, []byte(`{"query":"birds","collections":["notes"],"methods":["lexical"]}`), 200)
	var hits []rag.SearchHit
	if err := json.Unmarshal(raw, &hits); err != nil || len(hits) == 0 {
		t.Fatalf("search %s: %v", raw, err)
	}
	raw = c.call("POST", "/api/v1/search", js, []byte(`{"query":"birds","collections":["notes"],"methods":["lexical"],"include_content":true}`), 200)
	hits = nil
	if err := json.Unmarshal(raw, &hits); err != nil || len(hits) == 0 || !strings.HasPrefix(hits[0].DocumentContent, "# ") {
		t.Fatalf("search include_content %s: %v", raw, err)
	}
	c.call("POST", "/api/v1/search", js, []byte(`{"query":""}`), 400)
	c.call("GET", "/api/v1/chunks/"+string(hits[0].Chunk.ID), "", nil, 200)
	c.call("GET", "/api/v1/chunks/nope", "", nil, 404)

	c.call("POST", "/api/v1/links", js, []byte(`{"from":{"collection":"notes","path":"a.md"},"to":{"collection":"notes","path":"b.md"},"relation":"see_also"}`), 204)
	c.call("GET", "/api/v1/collections/notes/links/a.md", "", nil, 200)
	c.call("GET", "/api/v1/graph?collection=notes&limit=5", "", nil, 200)
	c.call("POST", "/api/v1/graph/similar", js, []byte(`{"docs":[{"collection":"notes","path":"a.md"},{"collection":"notes","path":"b.md"}],"min":0.01}`), 200)
	c.call("DELETE", "/api/v1/links?from=notes/a.md&to=notes/b.md&relation=see_also", "", nil, 200)
	c.call("DELETE", "/api/v1/links?from=notes&to=notes/b.md", "", nil, 400)

	c.call("GET", "/api/v1/sync/changes?collection=notes", "", nil, 200)
	c.call("POST", "/api/v1/sync/apply?collection=notes", "application/x-ndjson", []byte("{}\n"), 400)

	c.call("DELETE", "/api/v1/collections/notes/documents/a.md", "", nil, 204)
	c.call("DELETE", "/api/v1/collections/notes", "", nil, 204)
	c.call("DELETE", "/api/v1/collections/notes", "", nil, 404)

	var want []string
	for _, rt := range api.Routes() {
		method, pattern, _ := strings.Cut(rt, " ")
		want = append(want, method+" "+strings.ReplaceAll(pattern, "...}", "}"))
	}
	for _, rt := range want {
		if !c.seen[rt] {
			t.Errorf("route %s is registered but the contract test never exercised it (or openapi.yaml lacks it)", rt)
		}
	}
	if len(c.seen) != len(want) {
		t.Errorf("openapi.yaml documents %d operations, the server registers %d routes", len(c.seen), len(want))
	}
}

// TestOpenAPIRejectsDriftedResponse proves the validator has teeth: a
// response with a field the document does not declare must fail.
func TestOpenAPIRejectsDriftedResponse(t *testing.T) {
	c := newContract(t)
	req, _ := http.NewRequest("GET", c.base+"/api/v1/whoami", nil)
	route, params, err := c.router.FindRoute(req)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	rec.Header().Set("Content-Type", "application/json")
	in := &openapi3filter.RequestValidationInput{Request: req, PathParams: params, Route: route}
	out := &openapi3filter.ResponseValidationInput{RequestValidationInput: in, Status: 200, Header: rec.Header()}
	out.SetBodyBytes([]byte(`{"subject":"s","tenant_id":"t","groups":[],"admin":false,"extra":1}`))
	if err := openapi3filter.ValidateResponse(context.Background(), out); err == nil {
		t.Fatal("a response with an undeclared field passed validation")
	}
}
