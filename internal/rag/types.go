package rag

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/szymonrychu/any-rag/internal/markdown"
)

// ErrForbidden means the principal lacks a write group for the target, or a
// token lacks a required claim.
var ErrForbidden = errors.New("forbidden")

// ErrUnauthenticated means a request carries no valid credentials (HTTP 401).
var ErrUnauthenticated = errors.New("unauthenticated")

// Unauthenticated is an ErrUnauthenticated with a fixed reason category
// (missing token, expired, bad audience, ...). It never carries token or
// claim values, so it is safe to log.
type Unauthenticated struct{ Reason string }

func (e Unauthenticated) Error() string { return "unauthenticated: " + e.Reason }

// Is makes errors.Is(err, ErrUnauthenticated) hold.
func (e Unauthenticated) Is(target error) bool { return target == ErrUnauthenticated }

// Refusal is a refusal whose text is written for the caller and shown to it as
// it is by every frontend: Error returns Text exactly and Unwrap returns Kind.
// An error that is not a Refusal is never shown, only its status: it may wrap
// store or driver text.
type Refusal struct {
	Kind error
	Text string
}

// Refused is a Refusal of kind with text.
func Refused(kind error, text string) error { return &Refusal{Kind: kind, Text: text} }

func (e *Refusal) Error() string { return e.Text }

// Unwrap returns the kind.
func (e *Refusal) Unwrap() error { return e.Kind }

// Errors every Service implementation returns, matched with errors.Is.
var (
	ErrNotFound       = errors.New("not found")
	ErrExists         = errors.New("already exists")
	ErrNotImplemented = errors.New("not implemented yet")
	// ErrInvalid marks malformed input (a bad sync record, for example).
	ErrInvalid = errors.New("invalid input")
	// ErrCursorExpired means a sync cursor is older than the tombstones kept
	// (HTTP 410): deletes may have been missed, so the peer resyncs in full.
	ErrCursorExpired = errors.New("sync cursor expired")
	// ErrBusy: the caller already runs as many searches as it may.
	ErrBusy = errors.New("too many searches in flight")
)

// Named identifiers keep the many string and integer ids from being mixed up.
type (
	// TenantID identifies a tenant; the only source of it is Principal.TenantID.
	TenantID string
	// CollectionID identifies a collection.
	CollectionID string
	// DocumentID identifies a document.
	DocumentID string
	// InstanceID identifies one database, the origin of its document versions.
	InstanceID string
	// SpaceID identifies a registered embedding space.
	SpaceID int64
	// Lang is a chunk's detected or declared language tag.
	Lang string
)

// Principal is the authenticated caller; the tenant comes from it. Whoami
// reports it as is.
type Principal struct {
	Subject  string   `json:"subject"`
	TenantID TenantID `json:"tenant_id"`
	Groups   []string `json:"groups"`
	Admin    bool     `json:"admin"`
	// AllGroups is trusted, never read from the wire or inferred from Groups:
	// only the local principal loader sets it, from config. It matches every
	// rule group (the default local principal).
	AllGroups bool `json:"-"`
}

// WildcardGroup is the config marker in local.principal.groups that makes the
// loader set AllGroups. It is not a stamp and is rejected in access config: a
// document stamped "*" is read by nobody.
const WildcardGroup = "*"

// BypassACL reports whether p skips the group join and the stamped-write check
// (admins and trusted all-groups principals); the tenant filter still applies.
func (p Principal) BypassACL() bool { return p.Admin || p.AllGroups }

// CollectionSpec is the input to create a collection.
type CollectionSpec struct {
	Name        string `json:"name"`
	Embedder    string `json:"embedder"`
	FTSLanguage string `json:"fts_language,omitempty"`
}

// Collection is a named set of documents bound to one embedding space.
type Collection struct {
	ID          CollectionID `json:"id"`
	Name        string       `json:"name"`
	SpaceID     SpaceID      `json:"space_id"`
	FTSLanguage string       `json:"fts_language"`
	CreatedAt   time.Time    `json:"created_at"`
}

// DocRef addresses a document by collection and path.
type DocRef struct {
	Collection string `json:"collection"`
	Path       string `json:"path"`
}

// Relation names how one document links to another (an edge of the mind map).
type Relation string

// The fixed set of relations; RelationRelatesTo is the default.
const (
	RelationRelatesTo   Relation = "relates_to"
	RelationBuildsOn    Relation = "builds_on"
	RelationDerivedFrom Relation = "derived_from"
	RelationContradicts Relation = "contradicts"
	RelationSupersedes  Relation = "supersedes"
	RelationSeeAlso     Relation = "see_also"
)

// Relations lists every relation, the default first.
func Relations() []Relation {
	return []Relation{RelationRelatesTo, RelationBuildsOn, RelationDerivedFrom, RelationContradicts, RelationSupersedes, RelationSeeAlso}
}

// RelationNames is the relations joined as "a, b, ... or z" for messages.
func RelationNames() string {
	var names []string
	for _, r := range Relations() {
		names = append(names, string(r))
	}
	return strings.Join(names[:len(names)-1], ", ") + " or " + names[len(names)-1]
}

// Valid reports whether r is one of the fixed relations.
func (r Relation) Valid() bool {
	return slices.Contains(Relations(), r)
}

// DocStatus is the ingestion state of a document.
type DocStatus string

// Document statuses.
const (
	DocPending DocStatus = "pending"
	DocReady   DocStatus = "ready"
	DocFailed  DocStatus = "failed"
)

// Document is one markdown file version.
type Document struct {
	ID               DocumentID     `json:"id"`
	Collection       string         `json:"collection"`
	Path             string         `json:"path"`
	ContentHash      string         `json:"content_hash"`
	ParentHash       string         `json:"parent_hash,omitempty"`
	Version          int64          `json:"version"`
	OriginInstanceID InstanceID     `json:"origin_instance_id"`
	SizeBytes        int64          `json:"size_bytes"`
	FrontMatter      map[string]any `json:"front_matter,omitempty"`
	// Meta and InternalMeta are out-of-band string maps (see MetaChange);
	// MetaUpdatedAt is the last change of either (zero when never set).
	Meta          map[string]string `json:"meta,omitempty"`
	InternalMeta  map[string]string `json:"internal_meta,omitempty"`
	MetaUpdatedAt time.Time         `json:"meta_updated_at,omitzero"`
	ReadGroups    []string          `json:"read_groups,omitempty"`
	WriteGroups   []string          `json:"write_groups,omitempty"`
	Status        DocStatus         `json:"status"`
	Deleted       bool              `json:"deleted"`
	UpdatedAt     time.Time         `json:"updated_at"`
	// Content is the full markdown, set only when asked for (GetOptions.Content).
	Content string `json:"content,omitempty"`
	// PartSpans are the bytes of Content each part holds, set with
	// GetOptions.Parts.
	PartSpans []PartSpan `json:"part_spans,omitempty"`
}

// NormalizeMarkdown is content as a store keeps it (line ends, Unicode form,
// trailing whitespace).
func NormalizeMarkdown(content string) string {
	return string(markdown.Normalize([]byte(content)))
}

// PartSpan is a half open byte range.
type PartSpan struct {
	Start int `json:"start_byte"`
	End   int `json:"end_byte"`
}

// Part is one numbered piece of a document: parts 1 to Of cover its Markdown.
type Part struct {
	Number    int    `json:"number"`
	Of        int    `json:"of"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Text      string `json:"text,omitempty"` // empty when it is the whole chunk text
}

// ChunkID identifies a chunk.
type ChunkID string

// ChunkKind is the markdown construct a chunk came from.
type ChunkKind string

// Chunk kinds.
const (
	KindParagraph ChunkKind = "paragraph"
	KindListItem  ChunkKind = "list_item"
	KindCode      ChunkKind = "code"
	KindTable     ChunkKind = "table"
	KindQuote     ChunkKind = "quote"
)

// Chunk is one paragraph-level unit of a document.
type Chunk struct {
	ID          ChunkID    `json:"id"`
	DocumentID  DocumentID `json:"document_id"`
	Ordinal     int        `json:"ordinal"`
	Kind        ChunkKind  `json:"kind"`
	ChunkHash   string     `json:"chunk_hash"`
	HeadingPath string     `json:"heading_path"`
	Text        string     `json:"text"`
	StartLine   int        `json:"start_line"`
	EndLine     int        `json:"end_line"`
	StartByte   int        `json:"start_byte"`
	EndByte     int        `json:"end_byte"`
	Lang        Lang       `json:"lang,omitempty"`
	// Part to LastPart of the document's Parts parts hold the chunk (set by
	// GetChunk); PartSpans are their bytes of Text, when over one.
	Part      int        `json:"part,omitempty"`
	LastPart  int        `json:"last_part,omitempty"`
	Parts     int        `json:"parts,omitempty"`
	PartSpans []PartSpan `json:"part_spans,omitempty"`
}

// ChangeOp is what a change-feed entry did to its document.
type ChangeOp string

// Change operations.
const (
	ChangeUpsert ChangeOp = "upsert"
	ChangeDelete ChangeOp = "delete"
)

// Change is one entry of a collection's change feed, ordered by Seq.
type Change struct {
	Seq        int64      `json:"seq"`
	Collection string     `json:"collection"`
	DocumentID DocumentID `json:"document_id"`
	Version    int64      `json:"version"`
	Op         ChangeOp   `json:"op"`
	At         time.Time  `json:"at"`
	// ContentHash is what the entry wrote ("" for a delete), ParentHash the
	// content hash it replaced.
	ContentHash string `json:"content_hash,omitempty"`
	ParentHash  string `json:"parent_hash,omitempty"`
}

// IngestRequest carries markdown files into a collection.
type IngestRequest struct {
	Collection string       `json:"collection"`
	Files      []IngestFile `json:"files"`
	Wait       bool         `json:"wait,omitempty"`
	// WarnMissing makes the engine warn (IngestResult.Warnings) about a new
	// document lacking required internal_meta fields instead of rejecting it.
	// The CLI sets it; over HTTP it travels as the warn_missing multipart
	// field. MCP never sets it. It is a caller choice, not an auth boundary.
	WarnMissing bool `json:"-"`
}

// IngestFile is one file of an ingest request.
type IngestFile struct {
	Path    string `json:"path"`
	Content []byte `json:"content"`
	// Links are edges from this file to existing documents, created after the
	// file is written with origin ingest. Only To and Relation are read.
	Links []Link `json:"links,omitempty"`
	// Meta and InternalMeta are merged into the document's maps after the
	// file is written, also when its content is unchanged.
	Meta         map[string]string `json:"meta,omitempty"`
	InternalMeta map[string]string `json:"internal_meta,omitempty"`
}

// IngestResult lists the jobs an ingest created and the paths whose content
// was already stored and so were skipped.
type IngestResult struct {
	JobIDs    []JobID  `json:"job_ids"`
	Unchanged []string `json:"unchanged,omitempty"`
	// Warnings name new documents lacking required internal_meta fields
	// (only with IngestRequest.WarnMissing).
	Warnings []string `json:"warnings,omitempty"`
}

// SearchMethod is one way a search finds chunks.
type SearchMethod string

// Search methods.
const (
	SearchVector  SearchMethod = "vector"
	SearchLexical SearchMethod = "lexical"
	SearchGraph   SearchMethod = "graph"
)

// Valid reports whether m is one of the known search methods.
func (m SearchMethod) Valid() bool {
	return m == SearchVector || m == SearchLexical || m == SearchGraph
}

// SearchRequest is a query against one or more collections.
type SearchRequest struct {
	Query string `json:"query"`
	// Queries are extra phrasings of the question; every query runs the same
	// retrieval and all ranked lists fuse in one pass.
	Queries     []string `json:"queries,omitempty"`
	Collections []string `json:"collections,omitempty"`
	Limit       int      `json:"limit,omitempty"`
	// Methods picks the ranked lists to fuse; empty means all of them.
	Methods []SearchMethod `json:"methods,omitempty"`
	// MaxPerDocument caps the hits of one document (0 means 10).
	MaxPerDocument int `json:"max_per_document,omitempty"`
	// Context adds the chunks within this many ordinals of each hit (0 to 3, clamped).
	Context int `json:"context,omitempty"`
	// IncludeContent sets DocumentContent on the first hit of each document.
	IncludeContent bool `json:"include_content,omitempty"`
	// Brief asks for BriefHit results: no context, links or document content.
	Brief bool `json:"brief,omitempty"`
	// Note, when set, receives what a degraded search has to tell the caller.
	Note *string `json:"-"`
}

// SearchHit is one ranked result with its citation.
type SearchHit struct {
	Chunk      Chunk   `json:"chunk"`
	Collection string  `json:"collection"`
	Path       string  `json:"path"`
	Score      float64 `json:"score"`
	Snippet    string  `json:"snippet"`
	// Part is the part of the document that matched.
	Part Part `json:"part"`
	// Similarity is the best cosine similarity of the hit (0 when no vector list held it).
	Similarity float64 `json:"similarity"`
	// LexicalMatched tells that the full-text list held the hit.
	LexicalMatched bool `json:"lexical_matched"`
	// GraphMatched tells that the graph list (linked neighbours of the top hits) held the hit.
	GraphMatched bool `json:"graph_matched"`
	// Context holds the neighbouring chunks of the same document in ordinal
	// order (before and after the hit), each with its own line range.
	Context []ContextChunk `json:"context,omitempty"`
	// Links are the readable links of the hit's document, both directions.
	Links []Link `json:"links,omitempty"`
	// DocumentContent is the full markdown of the hit's document, on its
	// first hit only, when SearchRequest.IncludeContent is set.
	DocumentContent string `json:"document_content,omitempty"`
}

// PartText is the text of the part that matched.
func (h SearchHit) PartText() string {
	if h.Part.Text != "" {
		return h.Part.Text
	}
	return h.Chunk.Text
}

// ContextChunk is a neighbour of a hit; its lines cite it exactly.
type ContextChunk struct {
	Ordinal   int    `json:"ordinal"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Text      string `json:"text"`
	Part      int    `json:"part"`
}

// JobID identifies a queue job.
type JobID string

// JobStatus is the queue state of a job.
type JobStatus string

// Job statuses.
const (
	JobQueued  JobStatus = "queued"
	JobRunning JobStatus = "running"
	JobDone    JobStatus = "done"
	JobFailed  JobStatus = "failed"
	JobDead    JobStatus = "dead"
)

// JobStatuses lists every job status.
var JobStatuses = []JobStatus{JobQueued, JobRunning, JobDone, JobFailed, JobDead}

// Valid reports whether s is one of JobStatuses.
func (s JobStatus) Valid() bool { return slices.Contains(JobStatuses, s) }

// JobKind names what a job does.
type JobKind string

// Job kinds.
const (
	JobEmbedDocument     JobKind = "embed_document"
	JobRestampACL        JobKind = "restamp_acl"
	JobReembedCollection JobKind = "reembed_collection"
	JobGCTombstones      JobKind = "gc_tombstones"
)

// Job is one unit of queued work.
type Job struct {
	ID        JobID     `json:"id"`
	Kind      JobKind   `json:"kind"`
	Status    JobStatus `json:"status"`
	Attempts  int       `json:"attempts"`
	LastError string    `json:"last_error,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// JobFilter narrows ListJobs.
type JobFilter struct {
	Status JobStatus `json:"status,omitempty"`
	Kind   JobKind   `json:"kind,omitempty"`
	Limit  int       `json:"limit,omitempty"`
}

// tenantRe is the tenant id shape: the lowercase [a-z0-9_-] of config names,
// at most 64 characters, since a tenant id is stored and comes from tokens.
var tenantRe = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)

// TenantPattern describes the valid tenant id shape for error messages.
const TenantPattern = "[a-z0-9_-]{1,64}"

// Valid reports whether t has the tenant id shape, TenantPattern.
func (t TenantID) Valid() bool { return tenantRe.MatchString(string(t)) }

// TenantHeader is the request header that selects one of the tenants a
// caller's groups grant (tenancy.tenants); servers ignore it otherwise.
const TenantHeader = "X-Any-Rag-Tenant"

// Link is a directed, typed edge between two documents. Callers set From, To
// and Relation (empty means relates_to); Origin, CreatedBy and CreatedAt are
// filled on read.
type Link struct {
	From      DocRef    `json:"from"`
	To        DocRef    `json:"to"`
	Relation  Relation  `json:"relation"`
	Origin    string    `json:"origin,omitempty"`
	CreatedBy string    `json:"created_by,omitempty"`
	CreatedAt time.Time `json:"created_at,omitempty"`
}

// GraphRequest asks for the most linked documents. Limit defaults to 50 and
// is clamped to 200.
type GraphRequest struct {
	Collections []string `json:"collections,omitempty"`
	Limit       int      `json:"limit,omitempty"`
}

// GraphNode is a document of a graph with its number of readable links.
type GraphNode struct {
	Collection string `json:"collection"`
	Path       string `json:"path"`
	Degree     int    `json:"degree"`
}

// Graph is the most linked documents and the links among them.
type Graph struct {
	Nodes []GraphNode `json:"nodes"`
	Edges []Link      `json:"edges"`
}

// SimilarRequest asks which of Docs are semantically close to each other.
// K is the most neighbours kept per document (default 3, at most 10), Min the
// lowest cosine kept (default 0.52). Docs holds at most 200 documents.
type SimilarRequest struct {
	Docs []DocRef `json:"docs"`
	K    int      `json:"k,omitempty"`
	Min  float64  `json:"min,omitempty"`
}

// SimilarLink is an undirected pair of documents and the cosine similarity
// of their best pair of windows. From sorts before To.
type SimilarLink struct {
	From  DocRef  `json:"from"`
	To    DocRef  `json:"to"`
	Score float64 `json:"score"`
}
