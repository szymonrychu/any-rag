package mcpserver_test

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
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
	return []rag.SearchHit{{Chunk: rag.Chunk{ID: "c1", DocumentID: "d1", Text: "whole chunk", StartLine: 1, EndLine: 9}, Snippet: "SNIPPET", Path: "p.md",
		Part: rag.Part{Number: 2, Of: 3, StartLine: 4, EndLine: 5, Text: "the part"}},
		// As a server without parts answers.
		{Chunk: rag.Chunk{ID: "c2", Text: "old chunk", StartLine: 11, EndLine: 19}, Path: "o.md"}}, nil
}

// The output carries no snippet or document id, keeps the chunk id and cites
// the part that matched.
func TestSearchOutputIsTrimmed(t *testing.T) {
	var out struct {
		Hits []struct {
			ID, Text  string
			Part      int `json:"part"`
			Parts     int `json:"parts"`
			StartLine int `json:"start_line"`
			EndLine   int `json:"end_line"`
		}
	}
	raw, msg := session(t, hitSpy{})("search", map[string]any{"query": "q"}, &out)
	if msg != "" || len(out.Hits) != 2 || out.Hits[1].StartLine != 11 || out.Hits[1].EndLine != 19 || out.Hits[1].Text != "old chunk" {
		t.Fatalf("output %s %q", raw, msg)
	}
	h := out.Hits[0]
	if h.Text != "the part" || h.Part != 2 || h.Parts != 3 || h.StartLine != 4 || h.EndLine != 5 || h.ID != "c1" || strings.Contains(raw, "SNIPPET") || strings.Contains(raw, "d1") {
		t.Fatalf("output %s", raw)
	}
}

// session connects a client to a server over svc and returns a tool caller
// that decodes the answer into out and returns its JSON and tool error text.
func session(t *testing.T, svc rag.Service) func(tool string, args map[string]any, out any) (string, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	srv := mcpserver.New(svc, mcpserver.Fixed(rag.Principal{}), slog.New(slog.NewTextHandler(io.Discard, nil)), mcpserver.Options{})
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
	return func(tool string, args map[string]any, out any) (string, string) {
		t.Helper()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		if res.IsError {
			return "", res.Content[0].(*mcp.TextContent).Text
		}
		b, _ := json.Marshal(res.StructuredContent)
		if out != nil {
			if err := json.Unmarshal(b, out); err != nil {
				t.Fatalf("output %s: %v", b, err)
			}
		}
		return string(b), ""
	}
}

// pagedSpy serves one stored document and records the writes.
type pagedSpy struct {
	rag.Service
	content string
	hash    string // "current" when empty
	ingests int
}

func (*pagedSpy) MetaFields(context.Context, rag.Principal) ([]rag.MetaField, error) {
	return nil, nil
}

func (s *pagedSpy) GetDocument(_ context.Context, _ rag.Principal, ref rag.DocRef, opt rag.GetOptions) (rag.Document, error) {
	if ref.Path != "p.md" {
		return rag.Document{}, rag.ErrNotFound
	}
	d := rag.Document{Collection: ref.Collection, Path: ref.Path, ContentHash: cmp.Or(s.hash, "current")}
	if opt.Content || opt.Parts {
		d.Content = s.content
	}
	for i := 0; opt.Parts && i < len(s.content); i += 2000 {
		d.PartSpans = append(d.PartSpans, rag.PartSpan{Start: i, End: min(i+2000, len(s.content))})
	}
	return d, nil
}

func (s *pagedSpy) Ingest(context.Context, rag.Principal, rag.IngestRequest) (rag.IngestResult, error) {
	s.ingests++
	return rag.IngestResult{}, nil
}

// readWhole is the base_hash of a read of version hash up to part 45.
func readWhole(hash string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(hash + ":45"))
}

var longText = strings.TrimSpace(strings.Repeat("abcd efgh\n", 9000))

type pageOut struct {
	Content    string `json:"content"`
	Part       int    `json:"part"`
	LastPart   int    `json:"last_part"`
	Parts      int    `json:"parts"`
	NextPart   int    `json:"next_part"`
	NextCursor string `json:"next_cursor"`
	Note       string `json:"note"`
	BaseHash   string `json:"base_hash"`
	PartSpans  []any  `json:"part_spans"`
}

func getArgs(extra map[string]any) map[string]any {
	args := map[string]any{"collection": "c", "path": "p.md", "content": true}
	maps.Copy(args, extra)
	return args
}

func TestGetDocumentSaysWhichPartsItHolds(t *testing.T) {
	call := session(t, &pagedSpy{content: longText})
	var joined strings.Builder
	args := getArgs(nil)
	for answers := 0; ; answers++ {
		var out pageOut
		raw, msg := call("get_document", args, &out)
		if msg != "" || out.PartSpans != nil || out.Parts != 45 || len(raw) > 50000 {
			t.Fatalf("answer %.300s %q", raw, msg)
		}
		joined.WriteString(out.Content)
		if out.LastPart == out.Parts {
			want := fmt.Sprintf("Parts %d to 45 of 45, the end of the document.", out.Part)
			if answers == 0 || out.NextPart != 0 || out.NextCursor != "" || out.BaseHash != readWhole("current") || out.Note != want {
				t.Fatalf("last answer: next %d %q, base_hash %q, note %q", out.NextPart, out.NextCursor, out.BaseHash, out.Note)
			}
			break
		}
		want := fmt.Sprintf("Parts %d to %d of 45, not the whole document. For the rest call get_document again with cursor set to next_cursor. To change the document, read it from part 1 to its last part, following next_cursor.", out.Part, out.LastPart)
		if out.NextPart != out.LastPart+1 || out.NextCursor == "" || out.BaseHash != "" || out.Note != want {
			t.Fatalf("next %d %q, base_hash %q, note %q", out.NextPart, out.NextCursor, out.BaseHash, out.Note)
		}
		args = getArgs(map[string]any{"cursor": out.NextCursor})
	}
	if joined.String() != longText {
		t.Fatal("the answers do not join to the document")
	}
	for name, tc := range map[string]struct {
		args map[string]any
		want string
	}{
		"part past the end": {getArgs(map[string]any{"part": 46}), "part must be 1 to 45"},
		"cursor and part":   {getArgs(map[string]any{"cursor": "x", "part": 2}), "give cursor or part, not both"},
		"malformed cursor":  {getArgs(map[string]any{"cursor": "nonsense"}), "invalid cursor"},
	} {
		if _, msg := call("get_document", tc.args, nil); msg != tc.want {
			t.Errorf("%s: %q", name, msg)
		}
	}
}

// Only a read from part 1 to the end, in one version, gives base_hash.
func TestGetDocumentGivesNoHashForAPartialRead(t *testing.T) {
	spy := &pagedSpy{content: longText}
	call := session(t, spy)
	for _, from := range []int{4, 45} {
		var out pageOut
		if _, msg := call("get_document", getArgs(map[string]any{"part": from}), &out); msg != "" || out.BaseHash != "" || out.NextCursor != "" || !strings.Contains(out.Note, "for reading only") {
			t.Fatalf("part %d: base_hash %q, cursor %q, note %q %q", from, out.BaseHash, out.NextCursor, out.Note, msg)
		}
	}
	if _, msg := call("ingest", map[string]any{"collection": "c", "path": "p.md", "content": "# New"}, nil); msg == "" || spy.ingests != 0 {
		t.Fatalf("ingest after a jump: %q, %d writes", msg, spy.ingests)
	}
	var first pageOut
	call("get_document", getArgs(nil), &first)
	spy.hash = "rewritten"
	_, msg := call("get_document", getArgs(map[string]any{"cursor": first.NextCursor}), nil)
	if msg != "the document changed since you read part 1: start again without a cursor" {
		t.Fatalf("cursor over a rewrite: %q", msg)
	}
}

type linkedHit struct{ rag.Service }

func (linkedHit) MetaFields(context.Context, rag.Principal) ([]rag.MetaField, error) {
	return nil, nil
}

func (linkedHit) Search(context.Context, rag.Principal, rag.SearchRequest) ([]rag.SearchHit, error) {
	h := rag.SearchHit{Chunk: rag.Chunk{ID: "c", Text: "chunk"}, Collection: "docs", Path: "p.md", Part: rag.Part{Number: 1, Of: 1}}
	for i := range 400 {
		h.Links = append(h.Links, rag.Link{From: rag.DocRef{Collection: "docs", Path: "p.md"},
			To: rag.DocRef{Collection: "docs", Path: fmt.Sprintf("%s/%d.md", strings.Repeat("d", 100), i)}, Relation: rag.RelationRelatesTo})
	}
	return []rag.SearchHit{h}, nil
}

func TestSearchReturnsAHitWithManyLinks(t *testing.T) {
	var out struct {
		Hits []struct {
			Text  string
			Links []any
		}
		Note string
	}
	raw, msg := session(t, linkedHit{})("search", map[string]any{"query": "q"}, &out)
	if msg != "" || len(out.Hits) != 1 || len(raw) >= 50000 || len(out.Hits[0].Links) == 0 {
		t.Fatalf("output %.300s %q", raw, msg)
	}
	want := fmt.Sprintf("%d links did not fit: call links for a document", 400-len(out.Hits[0].Links))
	if out.Note != want {
		t.Fatalf("note %q, want %q", out.Note, want)
	}
}

func TestIngestRefusesToCutALongDocument(t *testing.T) {
	const noHash = "this document has 45 parts and does not fit one get_document answer: read it from part 1 to its last part, following next_cursor, and pass the base_hash of that answer, or the rest of it is lost"
	const oldHash = "the document changed since you read it: read it again from part 1 to its last part, following next_cursor, and use the new base_hash"
	for name, tc := range map[string]struct {
		stored, path, content, hash, refusal string
	}{
		"long, no hash":                            {longText, "p.md", "# New", "", noHash},
		"long, current hash":                       {longText, "p.md", "# New", readWhole("current"), ""},
		"long, content_hash":                       {longText, "p.md", "# New", "current", noHash},
		"long, old hash":                           {longText, "p.md", "# New", readWhole("old"), oldHash},
		"long, same content":                       {longText, "p.md", longText, "", ""},
		"long, same with CRLF and trailing spaces": {longText, "p.md", strings.ReplaceAll(longText, "\n", "  \r\n"), "", ""},
		"short, no hash":                           {"# Old", "p.md", "# New", "", ""},
		"new path":                                 {longText, "new.md", "# New", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			spy := &pagedSpy{content: tc.stored}
			args := map[string]any{"collection": "c", "path": tc.path, "content": tc.content}
			if tc.hash != "" {
				args["base_hash"] = tc.hash
			}
			_, msg := session(t, spy)("ingest", args, nil)
			written := 0
			if tc.refusal == "" {
				written = 1
			}
			if msg != tc.refusal || spy.ingests != written {
				t.Fatalf("error %q, %d writes", msg, spy.ingests)
			}
		})
	}
}

type manyHits struct{ rag.Service }

func (manyHits) MetaFields(context.Context, rag.Principal) ([]rag.MetaField, error) {
	return nil, nil
}

func (manyHits) Search(context.Context, rag.Principal, rag.SearchRequest) ([]rag.SearchHit, error) {
	hits := make([]rag.SearchHit, 100)
	for i := range hits {
		hits[i] = rag.SearchHit{Chunk: rag.Chunk{ID: "c", Text: "chunk"}, Path: "p.md",
			Part:    rag.Part{Number: 1, Of: 1, Text: strings.Repeat("word ", 400)},
			Context: []rag.ContextChunk{{Text: strings.Repeat("near ", 400), Part: 2}}}
	}
	return hits, nil
}

func TestSearchAnswerStaysWithinTheLimit(t *testing.T) {
	var out struct {
		Hits []struct{ Text string }
		Note string
	}
	raw, msg := session(t, manyHits{})("search", map[string]any{"query": "q", "limit": 100}, &out)
	if msg != "" || len(out.Hits) == 0 || len(out.Hits) == 100 || len(raw) >= 50000 {
		t.Fatalf("%d hits, %d characters %q", len(out.Hits), len(raw), msg)
	}
	want := fmt.Sprintf("%d of 100 hits did not fit: lower limit or use brief", 100-len(out.Hits))
	if out.Note != want || out.Hits[0].Text != strings.Repeat("word ", 400) {
		t.Fatalf("note %q, text %.40q", out.Note, out.Hits[0].Text)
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

func (*linkSpy) GetDocument(context.Context, rag.Principal, rag.DocRef, rag.GetOptions) (rag.Document, error) {
	return rag.Document{}, rag.ErrNotFound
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
