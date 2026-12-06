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
		{"invalid mode", mcpserver.Options{}, "search", map[string]any{"query": "q", "mode": "fuzzy"}, "mode must be"},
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
