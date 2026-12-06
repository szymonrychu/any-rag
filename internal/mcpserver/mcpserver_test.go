package mcpserver_test

import (
	"context"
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
		{"limit over max", mcpserver.Options{}, "search", map[string]any{"query": "q", "limit": mcpserver.MaxLimit + 1}, "limit must be"},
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
