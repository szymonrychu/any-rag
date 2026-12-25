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

	"github.com/google/jsonschema-go/jsonschema"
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
	// Instructions is sent to every client in the initialize result; empty sends none.
	Instructions string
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
		Query          string   `json:"query,omitempty" jsonschema:"the search text; required unless queries is given"`
		Queries        []string `json:"queries,omitempty" jsonschema:"extra phrasings of the question (synonyms, sub-questions); all are searched and fused with query; at most 8 non-blank queries in total"`
		Collections    []string `json:"collections,omitempty" jsonschema:"collections to search; all readable when empty"`
		Limit          int      `json:"limit,omitempty" jsonschema:"maximum number of hits, 1 to 100 (default 10)"`
		Methods        []string `json:"methods,omitempty" jsonschema:"search methods, any of: vector, lexical, graph; all when empty"`
		Context        *int     `json:"context,omitempty" jsonschema:"neighbouring chunks to return on each side of a hit, 0 to 3 (default 1); each keeps its own line range"`
		IncludeContent bool     `json:"include_content,omitempty" jsonschema:"add the full markdown of each hit document once, on its first hit, as document_content (default false)"`
		Brief          bool     `json:"brief,omitempty" jsonschema:"small answer: each hit is only id, collection, path, score, heading_path and a short snippet (default false)"`
	}
	// searchOut hits are searchHit, or rag.BriefHit when brief.
	searchOut struct {
		Hits []any  `json:"hits"`
		Note string `json:"note,omitempty"`
	}
	// metaOut documents are rag.Document, or rag.BriefDocument when brief.
	metaOut struct {
		Documents  []any  `json:"documents"`
		NextCursor string `json:"next_cursor,omitempty"`
	}
	// searchHit is a hit without its snippet and internal fields, texts capped
	// at MaxText bytes; the id feeds get_chunk when Truncated.
	searchHit struct {
		ID              string    `json:"id"`
		Collection      string    `json:"collection"`
		Path            string    `json:"path"`
		HeadingPath     string    `json:"heading_path"`
		StartLine       int       `json:"start_line"`
		EndLine         int       `json:"end_line"`
		Score           float64   `json:"score"`
		Similarity      float64   `json:"similarity"`
		LexicalMatched  bool      `json:"lexical_matched"`
		GraphMatched    bool      `json:"graph_matched"`
		Text            string    `json:"text"`
		Truncated       bool      `json:"truncated,omitempty"`
		Context         []ctxText `json:"context,omitempty"`
		Links           []hitLink `json:"links,omitempty"`
		DocumentContent string    `json:"document_content,omitempty"`
	}
	hitLink struct {
		Collection string `json:"collection"`
		Path       string `json:"path"`
		Relation   string `json:"relation"`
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
	getDocIn struct {
		Collection string `json:"collection" jsonschema:"collection name"`
		Path       string `json:"path" jsonschema:"document path inside the collection"`
		Content    bool   `json:"content,omitempty" jsonschema:"also return the full markdown in content (default false)"`
	}
	idIn struct {
		ID string `json:"id" jsonschema:"the id"`
	}
	collectionsOut struct {
		Collections []rag.Collection `json:"collections"`
	}
	ingestIn struct {
		Collection   string            `json:"collection" jsonschema:"collection name"`
		Path         string            `json:"path" jsonschema:"document path inside the collection"`
		Content      string            `json:"content" jsonschema:"the markdown text"`
		Wait         bool              `json:"wait,omitempty" jsonschema:"wait until the document is embedded"`
		Links        []linkTo          `json:"links,omitempty" jsonschema:"links from this document to existing documents, created with it"`
		Meta         map[string]string `json:"meta,omitempty" jsonschema:"meta keys to set on the document (user and agent facing); keys 1-64 of a-z 0-9 _ . -"`
		InternalMeta map[string]string `json:"internal_meta,omitempty" jsonschema:"internal_meta keys to set (owned by an integration, for lookups)"`
	}
	linkTo struct {
		Collection string `json:"collection" jsonschema:"collection of the target document"`
		Path       string `json:"path" jsonschema:"path of the target document"`
		Relation   string `json:"relation,omitempty" jsonschema:"one of relates_to (default), builds_on, derived_from, contradicts, supersedes, see_also"`
	}
	linkIn struct {
		From     docIn  `json:"from" jsonschema:"the document that links (needs a write group)"`
		To       docIn  `json:"to" jsonschema:"the existing document linked to"`
		Relation string `json:"relation,omitempty" jsonschema:"one of relates_to (default), builds_on, derived_from, contradicts, supersedes, see_also; for unlink empty removes every relation"`
	}
	linksOut struct {
		Links []rag.Link `json:"links"`
	}
	removedOut struct {
		Removed int `json:"removed"`
	}
	graphIn struct {
		Collections []string `json:"collections,omitempty" jsonschema:"collections to include; all readable when empty"`
		Limit       int      `json:"limit,omitempty" jsonschema:"maximum number of documents, 1 to 200 (default 50)"`
	}
	setMetaIn struct {
		Collection string            `json:"collection" jsonschema:"collection name"`
		Path       string            `json:"path" jsonschema:"document path inside the collection"`
		Set        map[string]string `json:"set,omitempty" jsonschema:"keys to set; keys 1-64 of a-z 0-9 _ . -, values at most 2048 bytes"`
		Unset      []string          `json:"unset,omitempty" jsonschema:"keys to remove, applied before set"`
		Internal   bool              `json:"internal,omitempty" jsonschema:"change internal_meta instead of meta"`
	}
	findByMetaIn struct {
		Key      string  `json:"key" jsonschema:"the meta key"`
		Value    *string `json:"value,omitempty" jsonschema:"exact value; any value when absent"`
		Internal bool    `json:"internal,omitempty" jsonschema:"look in internal_meta instead of meta"`
		Cursor   string  `json:"cursor,omitempty" jsonschema:"next_cursor of the previous page"`
		Limit    int     `json:"limit,omitempty" jsonschema:"page size, 1 to 200 (default 50)"`
		Brief    bool    `json:"brief,omitempty" jsonschema:"small answer: each document is only collection, path, title and status (default false)"`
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
	s := mcp.NewServer(&mcp.Implementation{Name: "any-rag", Version: version.Version}, &mcp.ServerOptions{Logger: log, Instructions: opts.Instructions})
	fields, err := svc.MetaFields(context.Background(), rag.Principal{})
	if err != nil {
		log.Warn("meta field definitions unavailable, tool descriptions are generic", "error", err)
	}
	t := tools{svc: svc, principal: principal, log: log, maxContent: opts.maxContent()}
	ro := &mcp.ToolAnnotations{ReadOnlyHint: true}
	mcp.AddTool(s, &mcp.Tool{Name: "search", Description: "Search the readable documents; returns ranked paragraphs with their citation.", Annotations: ro,
		OutputSchema: eitherItems[searchOut, searchHit, rag.BriefHit]("hits")}, run(t, t.search))
	mcp.AddTool(s, &mcp.Tool{Name: "get_document", Description: "Get a document's metadata and status by collection and path; with content true also the full markdown.", Annotations: ro}, run(t, t.getDocument))
	mcp.AddTool(s, &mcp.Tool{Name: "get_chunk", Description: "Get one paragraph by chunk id.", Annotations: ro}, run(t, t.getChunk))
	mcp.AddTool(s, &mcp.Tool{Name: "list_collections", Description: "List the collections of the caller's tenant.", Annotations: ro}, run(t, t.listCollections))
	addTool(s, &mcp.Tool{Name: "ingest", Description: "Store or update one markdown document (needs a write group)."}, run(t, t.ingest), fieldDescriptions[ingestIn](fields, "internal_meta"))
	mcp.AddTool(s, &mcp.Tool{Name: "delete_document", Description: "Delete one document (needs a write group)."}, run(t, t.deleteDocument))
	mcp.AddTool(s, &mcp.Tool{Name: "link", Description: "Link one document to another existing one with a typed relation (needs a write group on the source)."}, run(t, t.link))
	mcp.AddTool(s, &mcp.Tool{Name: "unlink", Description: "Remove the links from one document to another (needs a write group on the source)."}, run(t, t.unlink))
	mcp.AddTool(s, &mcp.Tool{Name: "links", Description: "List the readable links of a document, both directions.", Annotations: ro}, run(t, t.links))
	mcp.AddTool(s, &mcp.Tool{Name: "graph", Description: "Show the most linked readable documents and the links among them.", Annotations: ro}, run(t, t.graph))
	addTool(s, &mcp.Tool{Name: "set_meta", Description: "Set and unset meta keys of one document, or its internal_meta with internal (needs a write group)."}, run(t, t.setMeta), fieldDescriptions[setMetaIn](fields, "set"))
	mcp.AddTool(s, &mcp.Tool{Name: "find_by_meta", Description: "List the readable documents holding a meta (or internal_meta) key, optionally with an exact value; paged by cursor.", Annotations: ro,
		OutputSchema: eitherItems[metaOut, rag.Document, rag.BriefDocument]("documents")}, run(t, t.findByMeta))
	mcp.AddTool(s, &mcp.Tool{Name: "job_status", Description: "Get the status of an ingestion job by id.", Annotations: ro}, run(t, t.jobStatus))
	return s
}

// fieldDescriptions returns the input schema of In with the description of
// property prop extended by the internal_meta definitions (nil without any,
// which keeps the schema the SDK infers).
func fieldDescriptions[In any](fields []rag.MetaField, prop string) *jsonschema.Schema {
	if len(fields) == 0 {
		return nil
	}
	sc, err := jsonschema.For[In](nil)
	if err != nil || sc.Properties[prop] == nil {
		return nil
	}
	sc.Properties[prop].Description += "; internal_meta keys are limited to these definitions (a value must fully match its pattern; a new document must set the required ones):\n" + rag.DescribeMetaFields(fields)
	return sc
}

// eitherItems is the inferred schema of Out with the items of its list prop
// being a Full or a Brief (nil when it cannot be inferred).
func eitherItems[Out, Full, Brief any](prop string) any {
	out, err1 := jsonschema.For[Out](nil)
	full, err2 := jsonschema.For[Full](nil)
	brief, err3 := jsonschema.For[Brief](nil)
	if errors.Join(err1, err2, err3) != nil || out.Properties[prop] == nil {
		return nil
	}
	out.Properties[prop].Items = &jsonschema.Schema{AnyOf: []*jsonschema.Schema{full, brief}}
	return out
}

// addTool registers h; a non-nil schema replaces the inferred input schema.
func addTool[In, Out any](s *mcp.Server, tool *mcp.Tool, h mcp.ToolHandlerFor[In, Out], schema *jsonschema.Schema) {
	if schema != nil {
		tool.InputSchema = schema
	}
	mcp.AddTool(s, tool, h)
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
	var (
		in  invalid
		ref *rag.Refusal
	)
	if errors.As(err, &ref) {
		t.log.Info("tool call refused", "tool", tool)
		return errors.New(ref.Text)
	}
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
	methods := make([]rag.SearchMethod, len(in.Methods))
	for i, m := range in.Methods {
		methods[i] = rag.SearchMethod(m)
		if !methods[i].Valid() {
			return searchOut{}, invalid{"methods must be vector, lexical or graph"}
		}
	}
	context := defaultContext
	if in.Context != nil {
		context = *in.Context
	}
	var note string
	hits, err := t.svc.Search(ctx, p, rag.SearchRequest{Query: in.Query, Queries: in.Queries, Collections: in.Collections, Limit: in.Limit, Methods: methods, Context: context, IncludeContent: in.IncludeContent, Brief: in.Brief, Note: &note})
	out := searchOut{Hits: []any{}, Note: note}
	if in.Brief {
		for _, h := range rag.BriefHits(hits) {
			out.Hits = append(out.Hits, h)
		}
		return out, err
	}
	for _, h := range hits {
		o := searchHit{ID: string(h.Chunk.ID), Collection: h.Collection, Path: h.Path, HeadingPath: h.Chunk.HeadingPath, StartLine: h.Chunk.StartLine, EndLine: h.Chunk.EndLine,
			Score: h.Score, Similarity: h.Similarity, LexicalMatched: h.LexicalMatched, GraphMatched: h.GraphMatched, Text: capText(h.Chunk.Text), Truncated: len(h.Chunk.Text) > MaxText,
			DocumentContent: h.DocumentContent}
		self := rag.DocRef{Collection: h.Collection, Path: h.Path}
		for _, l := range h.Links {
			other := l.To
			if l.To == self {
				other = l.From
			}
			o.Links = append(o.Links, hitLink{other.Collection, other.Path, string(l.Relation)})
		}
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

func (t tools) getDocument(ctx context.Context, p rag.Principal, in getDocIn) (rag.Document, error) {
	if err := checkDoc(docIn{in.Collection, in.Path}); err != nil {
		return rag.Document{}, err
	}
	return t.svc.GetDocument(ctx, p, rag.DocRef{Collection: in.Collection, Path: in.Path}, rag.GetOptions{Content: in.Content})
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
	if err := errors.Join(rag.ValidateMetaSet(in.Meta), rag.ValidateMetaSet(in.InternalMeta)); err != nil {
		return rag.IngestResult{}, invalid{err.Error()}
	}
	var links []rag.Link
	for _, l := range in.Links {
		rel, err := relation(l.Relation)
		if err != nil {
			return rag.IngestResult{}, err
		}
		if err := checkDoc(docIn{l.Collection, l.Path}); err != nil {
			return rag.IngestResult{}, err
		}
		links = append(links, rag.Link{To: rag.DocRef{Collection: l.Collection, Path: l.Path}, Relation: rel})
	}
	res, err := t.svc.Ingest(ctx, p, rag.IngestRequest{Collection: in.Collection, Wait: in.Wait,
		Files: []rag.IngestFile{{Path: in.Path, Content: []byte(in.Content), Links: links, Meta: in.Meta, InternalMeta: in.InternalMeta}}})
	res.JobIDs = nonNil(res.JobIDs)
	return res, err
}

func (t tools) setMeta(ctx context.Context, p rag.Principal, in setMetaIn) (rag.Document, error) {
	if err := checkDoc(docIn{in.Collection, in.Path}); err != nil {
		return rag.Document{}, err
	}
	if err := rag.ValidateMetaChange(in.Set, in.Unset); err != nil {
		return rag.Document{}, invalid{err.Error()}
	}
	return t.svc.SetMeta(ctx, p, rag.MetaChange{Ref: rag.DocRef{Collection: in.Collection, Path: in.Path}, Set: in.Set, Unset: in.Unset, Internal: in.Internal})
}

func (t tools) findByMeta(ctx context.Context, p rag.Principal, in findByMetaIn) (metaOut, error) {
	if err := check("key", in.Key, rag.MetaMaxKeyLen); err != nil {
		return metaOut{}, err
	}
	pg, err := t.svc.FindByMeta(ctx, p, rag.MetaQuery{Internal: in.Internal, Key: in.Key, Value: in.Value, Cursor: in.Cursor, Limit: in.Limit, Brief: in.Brief})
	out := metaOut{Documents: []any{}, NextCursor: pg.NextCursor}
	if in.Brief {
		for _, d := range pg.Brief().Documents {
			out.Documents = append(out.Documents, d)
		}
		return out, err
	}
	for _, d := range pg.Documents {
		out.Documents = append(out.Documents, d)
	}
	return out, err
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

// relation validates an optional relation name.
func relation(s string) (rag.Relation, error) {
	r := rag.Relation(s)
	if r != "" && !r.Valid() {
		return "", invalid{"relation must be " + rag.RelationNames()}
	}
	return r, nil
}

// linkArgs validates the two documents and the relation of link and unlink.
func linkArgs(in linkIn) (from, to rag.DocRef, rel rag.Relation, err error) {
	if err = errors.Join(checkDoc(in.From), checkDoc(in.To)); err != nil {
		return
	}
	rel, err = relation(in.Relation)
	return rag.DocRef(in.From), rag.DocRef(in.To), rel, err
}

func (t tools) link(ctx context.Context, p rag.Principal, in linkIn) (rag.Link, error) {
	from, to, rel, err := linkArgs(in)
	if err != nil {
		return rag.Link{}, err
	}
	l := rag.Link{From: from, To: to, Relation: rel}
	if l.Relation == "" {
		l.Relation = rag.RelationRelatesTo
	}
	return l, t.svc.Link(ctx, p, l)
}

func (t tools) unlink(ctx context.Context, p rag.Principal, in linkIn) (removedOut, error) {
	from, to, rel, err := linkArgs(in)
	if err != nil {
		return removedOut{}, err
	}
	n, err := t.svc.Unlink(ctx, p, from, to, rel)
	return removedOut{Removed: n}, err
}

func (t tools) links(ctx context.Context, p rag.Principal, in docIn) (linksOut, error) {
	if err := checkDoc(in); err != nil {
		return linksOut{}, err
	}
	ls, err := t.svc.Links(ctx, p, rag.DocRef(in))
	return linksOut{Links: nonNil(ls)}, err
}

func (t tools) graph(ctx context.Context, p rag.Principal, in graphIn) (rag.Graph, error) {
	for _, c := range in.Collections {
		if err := check("collections", c, MaxName); err != nil {
			return rag.Graph{}, err
		}
	}
	g, err := t.svc.Graph(ctx, p, rag.GraphRequest{Collections: in.Collections, Limit: in.Limit})
	g.Nodes, g.Edges = nonNil(g.Nodes), nonNil(g.Edges)
	return g, err
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
