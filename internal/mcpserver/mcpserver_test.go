package mcpserver_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/szymonrychu/any-rag/internal/mcpserver"
	"github.com/szymonrychu/any-rag/internal/rag"
)

// nilService panics on any call: every case below must be rejected before it
// reaches the Service.
type nilService struct{ rag.Service }

// Out-of-bound tool inputs come back as tool errors, never as a crash or a
// Service call.
func TestToolInputBoundsReturnToolErrors(t *testing.T) {
	cases := []struct {
		name string
		opts mcpserver.Options
		tool string
		args map[string]any
		want string
	}{
		{"query too long", mcpserver.Options{}, "search", map[string]any{"query": strings.Repeat("a", mcpserver.MaxQuery+1)}, "query must be"},
		{"whitespace query", mcpserver.Options{}, "search", map[string]any{"query": "   "}, "query is required"},
		{"limit below one", mcpserver.Options{}, "search", map[string]any{"query": "q", "limit": -1}, "limit must be"},
		{"invalid method", mcpserver.Options{}, "search", map[string]any{"query": "q", "methods": []string{"fuzzy"}}, "methods must be"},
		{"content over the configured bound", mcpserver.Options{MaxContent: 8}, "ingest", map[string]any{"collection": "c", "path": "p.md", "content": "123456789"}, "content must be"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			srv := mcpserver.New(nilService{}, mcpserver.Fixed(rag.Principal{}), slog.New(slog.NewTextHandler(io.Discard, nil)), c.opts)
			ct, st := mcp.NewInMemoryTransports()
			ss, err := srv.Connect(ctx, st, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ss.Close() }()
			cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = cs.Close() }()
			res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: c.tool, Arguments: c.args})
			if err != nil {
				t.Fatalf("protocol error, want a tool error: %v", err)
			}
			if !res.IsError || len(res.Content) == 0 {
				t.Fatalf("result = %+v, want a tool error", res)
			}
			if got := res.Content[0].(*mcp.TextContent).Text; !strings.Contains(got, c.want) {
				t.Fatalf("error %q, want it to contain %q", got, c.want)
			}
		})
	}
}

type searchSpy struct {
	rag.Service
	req rag.SearchRequest
}

func (s *searchSpy) Search(_ context.Context, _ rag.Principal, req rag.SearchRequest) ([]rag.SearchHit, error) {
	s.req = req
	return nil, nil
}

// The tool asks for one neighbour unless the caller says otherwise.
func TestSearchContextDefaultsToOne(t *testing.T) {
	for name, tc := range map[string]struct {
		args map[string]any
		want int
	}{"unset": {map[string]any{"query": "q"}, 1}, "zero": {map[string]any{"query": "q", "context": 0}, 0}, "two": {map[string]any{"query": "q", "context": 2}, 2}} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			spy := &searchSpy{}
			srv := mcpserver.New(spy, mcpserver.Fixed(rag.Principal{}), slog.New(slog.NewTextHandler(io.Discard, nil)), mcpserver.Options{})
			ct, st := mcp.NewInMemoryTransports()
			ss, err := srv.Connect(ctx, st, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ss.Close() }()
			cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = cs.Close() }()
			if res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "search", Arguments: tc.args}); err != nil || res.IsError {
				t.Fatalf("search = %+v, %v", res, err)
			}
			if spy.req.Context != tc.want {
				t.Errorf("context = %d, want %d", spy.req.Context, tc.want)
			}
		})
	}
}

type hitSpy struct{ rag.Service }

func (hitSpy) Search(context.Context, rag.Principal, rag.SearchRequest) ([]rag.SearchHit, error) {
	text := strings.Repeat("a", mcpserver.MaxText-1) + "éé"
	return []rag.SearchHit{{Chunk: rag.Chunk{ID: "c1", DocumentID: "d1", Text: text}, Snippet: "SNIPPET", Path: "p.md"}}, nil
}

// The output carries no snippet or document id, keeps the chunk id, flags truncation and each text stops on a rune boundary within the cap.
func TestSearchOutputIsTrimmed(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	srv := mcpserver.New(hitSpy{}, mcpserver.Fixed(rag.Principal{}), slog.New(slog.NewTextHandler(io.Discard, nil)), mcpserver.Options{})
	ct, st := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ss.Close() }()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "search", Arguments: map[string]any{"query": "q"}})
	if err != nil || res.IsError {
		t.Fatalf("search = %+v, %v", res, err)
	}
	var out struct {
		Hits []struct {
			ID, Text  string
			Truncated bool
		}
	}
	b, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(b, &out); err != nil || len(out.Hits) != 1 {
		t.Fatalf("output %s: %v", b, err)
	}
	if len(out.Hits[0].Text) != mcpserver.MaxText-1 || strings.Contains(string(b), "SNIPPET") || strings.Contains(string(b), "d1") || out.Hits[0].ID != "c1" || !out.Hits[0].Truncated {
		t.Fatalf("text %d bytes, output %.200s", len(out.Hits[0].Text), b)
	}
}

type linkSpy struct {
	rag.Service
	linked []rag.Link
	ingest rag.IngestRequest
	meta   []rag.MetaChange
	query  *rag.MetaQuery
}

func (s *linkSpy) Link(_ context.Context, _ rag.Principal, l rag.Link) error {
	s.linked = append(s.linked, l)
	return nil
}

func (s *linkSpy) Ingest(_ context.Context, _ rag.Principal, req rag.IngestRequest) (rag.IngestResult, error) {
	s.ingest = req
	return rag.IngestResult{}, nil
}

// linkClient connects an MCP client to a server over a linkSpy and returns a
// tool caller reporting whether the call was a tool error.
func linkClient(t *testing.T) (*linkSpy, func(tool string, args map[string]any) bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	spy := &linkSpy{}
	srv := mcpserver.New(spy, mcpserver.Fixed(rag.Principal{}), slog.New(slog.NewTextHandler(io.Discard, nil)), mcpserver.Options{})
	ct, st := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return spy, func(tool string, args map[string]any) bool {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		return res.IsError
	}
}

func linkArgs(relation string) map[string]any {
	return map[string]any{"from": map[string]any{"collection": "c", "path": "a.md"}, "to": map[string]any{"collection": "c", "path": "b.md"}, "relation": relation}
}

// link passes the typed relation to the service.
func TestLinkToolPassesRelationToService(t *testing.T) {
	spy, call := linkClient(t)
	if call("link", linkArgs("builds_on")) || len(spy.linked) != 1 || spy.linked[0].Relation != rag.RelationBuildsOn || spy.linked[0].To.Path != "b.md" {
		t.Fatalf("link reached the service as %+v", spy.linked)
	}
}

// An unknown relation is a tool error and reaches nothing.
func TestLinkToolRejectsUnknownRelation(t *testing.T) {
	spy, call := linkClient(t)
	if !call("link", linkArgs("bogus")) || len(spy.linked) != 0 {
		t.Errorf("unknown relation: want a tool error and no service call, got %+v", spy.linked)
	}
}

func TestIngestToolPassesLinksToService(t *testing.T) {
	spy, call := linkClient(t)
	if call("ingest", map[string]any{"collection": "c", "path": "a.md", "content": "# A", "links": []any{map[string]any{"collection": "c", "path": "b.md", "relation": "see_also"}}}) ||
		len(spy.ingest.Files) != 1 || len(spy.ingest.Files[0].Links) != 1 || spy.ingest.Files[0].Links[0].Relation != rag.RelationSeeAlso {
		t.Errorf("ingest links reached the service as %+v", spy.ingest)
	}
}

func (s *linkSpy) SetMeta(_ context.Context, _ rag.Principal, c rag.MetaChange) (rag.Document, error) {
	s.meta = append(s.meta, c)
	return rag.Document{Collection: c.Ref.Collection, Path: c.Ref.Path, Meta: c.Set}, nil
}

func (s *linkSpy) FindByMeta(_ context.Context, _ rag.Principal, q rag.MetaQuery) (rag.MetaPage, error) {
	s.query = &q
	return rag.MetaPage{}, nil
}

func TestSetMetaToolPassesChangeToService(t *testing.T) {
	spy, call := linkClient(t)
	if call("set_meta", map[string]any{"collection": "c", "path": "a.md", "set": map[string]any{"k": "v"}, "unset": []any{"old"}, "internal": true}) || len(spy.meta) != 1 {
		t.Fatalf("set_meta reached the service as %+v", spy.meta)
	}
	got := spy.meta[0]
	if got.Ref != (rag.DocRef{Collection: "c", Path: "a.md"}) || got.Set["k"] != "v" || len(got.Unset) != 1 || !got.Internal {
		t.Errorf("change = %+v", got)
	}
}

func TestSetMetaToolRejectsBadKey(t *testing.T) {
	spy, call := linkClient(t)
	if !call("set_meta", map[string]any{"collection": "c", "path": "a.md", "set": map[string]any{"Bad Key": "v"}}) || len(spy.meta) != 0 {
		t.Errorf("bad key: want a tool error and no service call, got %+v", spy.meta)
	}
}

func TestFindByMetaToolPassesQueryToService(t *testing.T) {
	spy, call := linkClient(t)
	if call("find_by_meta", map[string]any{"key": "task-uid", "value": "u1", "internal": true, "cursor": "c/a.md", "limit": 7}) || spy.query == nil {
		t.Fatal("find_by_meta did not reach the service")
	}
	q := spy.query
	if q.Key != "task-uid" || q.Value == nil || *q.Value != "u1" || !q.Internal || q.Cursor != "c/a.md" || q.Limit != 7 {
		t.Errorf("query = %+v", q)
	}
}

func TestIngestToolPassesMetaToService(t *testing.T) {
	spy, call := linkClient(t)
	if call("ingest", map[string]any{"collection": "c", "path": "a.md", "content": "# A", "meta": map[string]any{"k": "v"}, "internal_meta": map[string]any{"uid": "1"}}) ||
		len(spy.ingest.Files) != 1 || spy.ingest.Files[0].Meta["k"] != "v" || spy.ingest.Files[0].InternalMeta["uid"] != "1" {
		t.Errorf("ingest meta reached the service as %+v", spy.ingest)
	}
}

func (nilService) MetaFields(context.Context, rag.Principal) ([]rag.MetaField, error) {
	return nil, nil
}

func (*searchSpy) MetaFields(context.Context, rag.Principal) ([]rag.MetaField, error) {
	return nil, nil
}

func (hitSpy) MetaFields(context.Context, rag.Principal) ([]rag.MetaField, error) { return nil, nil }

// fieldSpy serves field definitions.
type fieldSpy struct{ rag.Service }

func (fieldSpy) MetaFields(context.Context, rag.Principal) ([]rag.MetaField, error) {
	return []rag.MetaField{{Name: "task-uid", Description: "uid of the owning task", Pattern: `T-\d+`, Required: true}}, nil
}

func (s *linkSpy) MetaFields(context.Context, rag.Principal) ([]rag.MetaField, error) {
	return nil, nil
}

func TestToolDescriptionsListTheConfiguredFields(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	srv := mcpserver.New(fieldSpy{}, mcpserver.Fixed(rag.Principal{}), slog.New(slog.NewTextHandler(io.Discard, nil)), mcpserver.Options{})
	ct, st := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ss.Close() }()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
	list, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for tool, prop := range map[string]string{"ingest": "internal_meta", "set_meta": "set"} {
		found := false
		for _, tl := range list.Tools {
			if tl.Name != tool {
				continue
			}
			b, _ := json.Marshal(tl.InputSchema)
			var sc struct {
				Properties map[string]struct {
					Description string `json:"description"`
				} `json:"properties"`
			}
			if err := json.Unmarshal(b, &sc); err != nil {
				t.Fatal(err)
			}
			d := sc.Properties[prop].Description
			found = strings.Contains(d, "task-uid") && strings.Contains(d, "required") && strings.Contains(d, `T-\d+`) && strings.Contains(d, "uid of the owning task")
		}
		if !found {
			t.Errorf("%s.%s description lacks the field definition", tool, prop)
		}
	}
}

func TestInitializeInstructions(t *testing.T) {
	for name, want := range map[string]string{"set": "use any-rag", "unset": ""} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			srv := mcpserver.New(fieldSpy{}, mcpserver.Fixed(rag.Principal{}), slog.New(slog.NewTextHandler(io.Discard, nil)), mcpserver.Options{Instructions: want})
			ct, st := mcp.NewInMemoryTransports()
			ss, err := srv.Connect(ctx, st, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ss.Close() }()
			cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = cs.Close() }()
			if got := cs.InitializeResult().Instructions; got != want {
				t.Errorf("instructions = %q, want %q", got, want)
			}
		})
	}
}

type docSpy struct{ hitSpy }

func (docSpy) GetDocument(_ context.Context, _ rag.Principal, ref rag.DocRef, opt rag.GetOptions) (rag.Document, error) {
	d := rag.Document{Collection: ref.Collection, Path: ref.Path}
	if opt.Content {
		d.Content = "# Body"
	}
	return d, nil
}

// get_document returns the markdown only when content is true.
func TestGetDocumentContentIsOptIn(t *testing.T) {
	for name, tc := range map[string]struct {
		args map[string]any
		want string
	}{"default": {map[string]any{"collection": "c", "path": "p.md"}, ""}, "content": {map[string]any{"collection": "c", "path": "p.md", "content": true}, "# Body"}} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			srv := mcpserver.New(docSpy{}, mcpserver.Fixed(rag.Principal{}), slog.New(slog.NewTextHandler(io.Discard, nil)), mcpserver.Options{})
			ct, st := mcp.NewInMemoryTransports()
			ss, err := srv.Connect(ctx, st, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ss.Close() }()
			cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = cs.Close() }()
			res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "get_document", Arguments: tc.args})
			if err != nil || res.IsError {
				t.Fatalf("get_document = %+v, %v", res, err)
			}
			var d rag.Document
			b, _ := json.Marshal(res.StructuredContent)
			if err := json.Unmarshal(b, &d); err != nil || d.Content != tc.want {
				t.Fatalf("content %q, want %q (%v)", d.Content, tc.want, err)
			}
		})
	}
}
