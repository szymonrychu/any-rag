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

// bulkySpy answers with a hit and a document of an ordinary size.
type bulkySpy struct{ rag.Service }

func (bulkySpy) Search(_ context.Context, _ rag.Principal, req rag.SearchRequest) ([]rag.SearchHit, error) {
	text := strings.Repeat("word ", 300)
	ref := rag.DocRef{Collection: "docs", Path: "p.md"}
	h := rag.SearchHit{Chunk: rag.Chunk{ID: "c1", HeadingPath: "H", Text: text}, Collection: ref.Collection, Path: ref.Path, Snippet: text[:200]}
	if !req.Brief {
		h.Context = []rag.ContextChunk{{Text: text}, {Text: text}}
		for range 5 {
			h.Links = append(h.Links, rag.Link{From: ref, To: rag.DocRef{Collection: "docs", Path: "other.md"}, Relation: rag.RelationRelatesTo})
		}
	}
	return []rag.SearchHit{h}, nil
}

func (bulkySpy) FindByMeta(context.Context, rag.Principal, rag.MetaQuery) (rag.MetaPage, error) {
	hash := strings.Repeat("a", 64)
	return rag.MetaPage{Documents: []rag.Document{{ID: "d1", Collection: "docs", Path: "p.md", ContentHash: hash, ParentHash: hash,
		Meta: map[string]string{"title": "T", "k": "v"}, InternalMeta: map[string]string{"ref": "x"}, ReadGroups: []string{"r"}, WriteGroups: []string{"w"}, Status: "ready"}}}, nil
}

func (bulkySpy) MetaFields(context.Context, rag.Principal) ([]rag.MetaField, error) { return nil, nil }

func TestBriefAnswersAreSmall(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	srv := mcpserver.New(bulkySpy{}, mcpserver.Fixed(rag.Principal{}), slog.New(slog.NewTextHandler(io.Discard, nil)), mcpserver.Options{})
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
	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if tool.Name != "search" && tool.Name != "find_by_meta" {
			continue
		}
		if b, err := json.Marshal(tool.OutputSchema); err != nil || !strings.Contains(string(b), `"anyOf"`) || !strings.Contains(string(b), `"collection"`) {
			t.Errorf("%s output schema lost its item types: %s, %v", tool.Name, b, err)
		}
	}
	for tool, c := range map[string]struct {
		args map[string]any
		keys string
	}{
		"search":       {map[string]any{"query": "q"}, `{"hits":[{"collection":"docs","heading_path":"H","id":"c1","part":0,"parts":0,"path":"p.md","score":0,"snippet":`},
		"find_by_meta": {map[string]any{"key": "k"}, `{"documents":[{"collection":"docs","path":"p.md","status":"ready","title":"T"}]}`},
	} {
		size := map[bool]int{}
		for _, brief := range []bool{false, true} {
			c.args["brief"] = brief
			res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: c.args})
			if err != nil || res.IsError {
				t.Fatalf("%s = %+v, %v", tool, res, err)
			}
			b, err := json.Marshal(res.StructuredContent)
			if err != nil {
				t.Fatal(err)
			}
			size[brief] = len(b)
			if brief && !strings.HasPrefix(string(b), c.keys) {
				t.Errorf("%s brief = %s", tool, b)
			}
		}
		t.Logf("%s: full %d bytes, brief %d bytes", tool, size[false], size[true])
		if size[true] >= size[false] {
			t.Errorf("%s: brief is not smaller: %v", tool, size)
		}
	}
}
