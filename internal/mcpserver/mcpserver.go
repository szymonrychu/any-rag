// Package mcpserver exposes rag.Service as MCP tools on the official go-sdk,
// over stdio and stateless streamable HTTP. Every tool call runs through the
// Service with the caller's principal, so tenant and ACL checks stay in one
// place; this package never decides authorization.
package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/version"
)

// Input bounds of the tools.
const (
	MaxQuery     = 4096
	MaxText      = 4000 // bytes of each hit text in a search result
	MaxName      = 1024 // collection names, paths and ids
	DefaultLimit = 10
	// defaultContext is the neighbour count of a search that sets none.
	defaultContext = 1
	// DefaultMaxContent bounds one ingested document when Options.MaxContent
	// is zero; it equals the API's default upload bound.
	DefaultMaxContent = 64 << 20
)

// Options tune the server.
type Options struct {
	// MaxContent bounds the content of one ingested document, the same value
	// as the API's MaxUpload (DefaultMaxContent when zero). The HTTP body
	// limit sits 1 MiB above it.
	MaxContent int64
}

func (o Options) maxContent() int64 {
	if o.MaxContent <= 0 {
		return DefaultMaxContent
	}
	return o.MaxContent
}

// PrincipalFunc returns the principal of a tool call: fixed for stdio, the
// authenticated request's for HTTP.
type PrincipalFunc func(ctx context.Context) (rag.Principal, error)

// Fixed always returns p.
func Fixed(p rag.Principal) PrincipalFunc {
	return func(context.Context) (rag.Principal, error) { return p, nil }
}

// Tool inputs and outputs. The SDK derives the JSON schemas from them.
type (
	searchIn struct {
		Query       string   `json:"query,omitempty" jsonschema:"the search text; required unless queries is given"`
		Queries     []string `json:"queries,omitempty" jsonschema:"extra phrasings of the question (synonyms, sub-questions); all are searched and fused with query; at most 8 non-blank queries in total"`
		Collections []string `json:"collections,omitempty" jsonschema:"collections to search; all readable when empty"`
		Limit       int      `json:"limit,omitempty" jsonschema:"maximum number of hits, 1 to 100 (default 10)"`
		Mode        string   `json:"mode,omitempty" jsonschema:"hybrid (default), vector or lexical"`
		Context     *int     `json:"context,omitempty" jsonschema:"neighbouring chunks to return on each side of a hit, 0 to 3 (default 1); each keeps its own line range"`
	}
	searchOut struct {
		Hits []searchHit `json:"hits"`
	}
	// searchHit is a hit without its snippet and internal fields, texts capped
	// at MaxText bytes; the id feeds get_chunk when Truncated.
	searchHit struct {
		ID             string    `json:"id"`
		Collection     string    `json:"collection"`
		Path           string    `json:"path"`
		HeadingPath    string    `json:"heading_path"`
		StartLine      int       `json:"start_line"`
		EndLine        int       `json:"end_line"`
		Score          float64   `json:"score"`
		Similarity     float64   `json:"similarity"`
		LexicalMatched bool      `json:"lexical_matched"`
		Text           string    `json:"text"`
		Truncated      bool      `json:"truncated,omitempty"`
		Context        []ctxText `json:"context,omitempty"`
	}
	ctxText struct {
		StartLine int    `json:"start_line"`
		EndLine   int    `json:"end_line"`
		Text      string `json:"text"`
	}
	docIn struct {
		Collection string `json:"collection" jsonschema:"collection name"`
		Path       string `json:"path" jsonschema:"document path inside the collection"`
	}
	idIn struct {
		ID string `json:"id" jsonschema:"the id"`
	}
	collectionsOut struct {
		Collections []rag.Collection `json:"collections"`
	}
	ingestIn struct {
		Collection string `json:"collection" jsonschema:"collection name"`
		Path       string `json:"path" jsonschema:"document path inside the collection"`
		Content    string `json:"content" jsonschema:"the markdown text"`
		Wait       bool   `json:"wait,omitempty" jsonschema:"wait until the document is embedded"`
	}
	deletedOut struct {
		Deleted bool `json:"deleted"`
	}
)

// New builds the MCP server with the tools over svc. principal resolves the
// caller of each call; log gets only error categories, never tool arguments.
func New(svc rag.Service, principal PrincipalFunc, log *slog.Logger, opts Options) *mcp.Server {
	if log == nil {
		log = slog.Default()
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "any-rag", Version: version.Version}, &mcp.ServerOptions{Logger: log})
	t := tools{svc: svc, principal: principal, log: log, maxContent: opts.maxContent()}
	ro := &mcp.ToolAnnotations{ReadOnlyHint: true}
	mcp.AddTool(s, &mcp.Tool{Name: "search", Description: "Search the readable documents; returns ranked paragraphs with their citation.", Annotations: ro}, run(t, t.search))
	mcp.AddTool(s, &mcp.Tool{Name: "get_document", Description: "Get a document's metadata and status by collection and path.", Annotations: ro}, run(t, t.getDocument))
	mcp.AddTool(s, &mcp.Tool{Name: "get_chunk", Description: "Get one paragraph by chunk id.", Annotations: ro}, run(t, t.getChunk))
	mcp.AddTool(s, &mcp.Tool{Name: "list_collections", Description: "List the collections of the caller's tenant.", Annotations: ro}, run(t, t.listCollections))
	mcp.AddTool(s, &mcp.Tool{Name: "ingest", Description: "Store or update one markdown document (needs a write group)."}, run(t, t.ingest))
	mcp.AddTool(s, &mcp.Tool{Name: "delete_document", Description: "Delete one document (needs a write group)."}, run(t, t.deleteDocument))
	mcp.AddTool(s, &mcp.Tool{Name: "job_status", Description: "Get the status of an ingestion job by id.", Annotations: ro}, run(t, t.jobStatus))
	return s
}

// Handler serves the tools over stateless streamable HTTP: no session state,
// so any replica answers any request. The caller authenticates the request
// before it reaches the handler.
func Handler(svc rag.Service, principal PrincipalFunc, log *slog.Logger, opts Options) http.Handler {
	s := New(svc, principal, log, opts)
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, Logger: log, MaxRequestBodyBytes: opts.maxContent() + 1<<20})
}

type tools struct {
	svc        rag.Service
	principal  PrincipalFunc
	log        *slog.Logger
	maxContent int64
}

// run adapts a tool body to the SDK: it resolves the principal and turns a
// service error into a tool error with a fixed message (store errors wrap
// ids, paths and SQL text that must not reach the client).
func run[In, Out any](t tools, f func(ctx context.Context, p rag.Principal, in In) (Out, error)) mcp.ToolHandlerFor[In, Out] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		var out Out
		p, err := t.principal(ctx)
		if err == nil {
			out, err = f(ctx, p, in)
		}
		if err != nil {
			return nil, out, t.public(req.Params.Name, err)
		}
		return nil, out, nil
	}
}

type invalid struct{ msg string }

func (e invalid) Error() string { return e.msg }

func (t tools) public(tool string, err error) error {
	var in invalid
	for _, m := range []struct {
		target error
		msg    string
	}{
		{rag.ErrUnauthenticated, "unauthenticated"},
		{rag.ErrForbidden, "forbidden"},
		{rag.ErrNotFound, "not found"},
		{rag.ErrExists, "already exists"},
		{rag.ErrInvalid, "invalid input"},
		{rag.ErrNotImplemented, "not implemented"},
	} {
		if errors.Is(err, m.target) {
			t.log.Info("tool call rejected", "tool", tool, "reason", m.msg)
			return errors.New(m.msg)
		}
	}
	if errors.As(err, &in) {
		return in
	}
	t.log.Error("tool call failed", "tool", tool, "error", err)
	return errors.New("internal error")
}

// check validates a required, bounded string argument.
func check(name, v string, maxLen int) error {
	if v == "" {
		return invalid{name + " is required"}
	}
	if len(v) > maxLen || !utf8.ValidString(v) {
		return invalid{fmt.Sprintf("%s must be valid UTF-8 of at most %d bytes", name, maxLen)}
	}
	return nil
}

func checkDoc(in docIn) error {
	return errors.Join(check("collection", in.Collection, MaxName), check("path", in.Path, MaxName))
}

func (t tools) search(ctx context.Context, p rag.Principal, in searchIn) (searchOut, error) {
	all := slices.DeleteFunc(append([]string{in.Query}, in.Queries...), func(q string) bool { return strings.TrimSpace(q) == "" })
	if len(all) == 0 {
		return searchOut{}, invalid{"query is required"}
	}
	for _, q := range all {
		if err := check("query", q, MaxQuery); err != nil {
			return searchOut{}, err
		}
	}
	for _, c := range in.Collections {
		if err := check("collections", c, MaxName); err != nil {
			return searchOut{}, err
		}
	}
	if in.Limit == 0 {
		in.Limit = DefaultLimit
	}
	if in.Limit < 1 {
		return searchOut{}, invalid{"limit must be at least 1"}
	}
	mode := rag.SearchMode(in.Mode)
	if mode == "" {
		mode = rag.SearchHybrid
	}
	if !mode.Valid() {
		return searchOut{}, invalid{"mode must be hybrid, vector or lexical"}
	}
	context := defaultContext
	if in.Context != nil {
		context = *in.Context
	}
	hits, err := t.svc.Search(ctx, p, rag.SearchRequest{Query: in.Query, Queries: in.Queries, Collections: in.Collections, Limit: in.Limit, Mode: mode, Context: context})
	out := searchOut{Hits: []searchHit{}}
	for _, h := range hits {
		o := searchHit{ID: string(h.Chunk.ID), Collection: h.Collection, Path: h.Path, HeadingPath: h.Chunk.HeadingPath, StartLine: h.Chunk.StartLine, EndLine: h.Chunk.EndLine,
			Score: h.Score, Similarity: h.Similarity, LexicalMatched: h.LexicalMatched, Text: capText(h.Chunk.Text), Truncated: len(h.Chunk.Text) > MaxText}
		for _, c := range h.Context {
			o.Context = append(o.Context, ctxText{c.StartLine, c.EndLine, capText(c.Text)})
		}
		out.Hits = append(out.Hits, o)
	}
	return out, err
}

// capText cuts s to MaxText bytes on a UTF-8 boundary.
func capText(s string) string {
	if len(s) <= MaxText {
		return s
	}
	n := MaxText
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func (t tools) getDocument(ctx context.Context, p rag.Principal, in docIn) (rag.Document, error) {
	if err := checkDoc(in); err != nil {
		return rag.Document{}, err
	}
	return t.svc.GetDocument(ctx, p, rag.DocRef(in))
}

func (t tools) getChunk(ctx context.Context, p rag.Principal, in idIn) (rag.Chunk, error) {
	if err := check("id", in.ID, MaxName); err != nil {
		return rag.Chunk{}, err
	}
	return t.svc.GetChunk(ctx, p, rag.ChunkID(in.ID))
}

func (t tools) listCollections(ctx context.Context, p rag.Principal, _ struct{}) (collectionsOut, error) {
	cols, err := t.svc.ListCollections(ctx, p)
	return collectionsOut{Collections: nonNil(cols)}, err
}

func (t tools) ingest(ctx context.Context, p rag.Principal, in ingestIn) (rag.IngestResult, error) {
	if err := errors.Join(checkDoc(docIn{in.Collection, in.Path}), check("content", in.Content, int(t.maxContent))); err != nil {
		return rag.IngestResult{}, err
	}
	res, err := t.svc.Ingest(ctx, p, rag.IngestRequest{Collection: in.Collection, Wait: in.Wait,
		Files: []rag.IngestFile{{Path: in.Path, Content: []byte(in.Content)}}})
	res.JobIDs = nonNil(res.JobIDs)
	return res, err
}

func (t tools) deleteDocument(ctx context.Context, p rag.Principal, in docIn) (deletedOut, error) {
	if err := checkDoc(in); err != nil {
		return deletedOut{}, err
	}
	err := t.svc.DeleteDocument(ctx, p, rag.DocRef(in))
	return deletedOut{Deleted: err == nil}, err
}

func (t tools) jobStatus(ctx context.Context, p rag.Principal, in idIn) (rag.Job, error) {
	if err := check("id", in.ID, MaxName); err != nil {
		return rag.Job{}, err
	}
	return t.svc.Job(ctx, p, rag.JobID(in.ID))
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
