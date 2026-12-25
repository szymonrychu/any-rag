// Package store defines tenant-scoped persistence. Only internal/engine imports it.
//
// Every data method takes the Principal and reads the tenant from
// Principal.TenantID, so isolation is enforced below the engine and there is no
// second tenant argument to get out of step.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/szymonrychu/any-rag/internal/access"
	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/oidcsession"
	"github.com/szymonrychu/any-rag/internal/queue"
	"github.com/szymonrychu/any-rag/internal/rag"
)

// GroupsJSON encodes the principal's groups for the SQL read-group join.
func GroupsJSON(p rag.Principal) (string, error) {
	b, err := json.Marshal(append([]string{}, p.Groups...))
	return string(b), err
}

// DocumentWrite is one new version of a document: the caller computes hashes
// and chunks, the store assigns the document id and version.
type DocumentWrite struct {
	Ref              rag.DocRef
	ContentHash      string
	ParentHash       string
	OriginInstanceID rag.InstanceID
	SizeBytes        int64
	// Content is the normalised Markdown, kept so sync can carry the document.
	Content string
	// SyncSource names the pull that wrote this version ('' for a local write).
	SyncSource  string
	FrontMatter map[string]any
	// ACLRuleID and ACLConfigHash record which rule set stamped the groups.
	ACLRuleID, ACLConfigHash string
	ReadGroups               []string
	WriteGroups              []string
	// Chunks replace the document's chunks; their DocumentID is set by the store.
	Chunks []rag.Chunk
}

// Embedding is one vector of a chunk hash: Window numbers the overlapping
// windows of a long chunk (0 for a chunk that fits the model).
type Embedding struct {
	ChunkHash string
	Window    int
	Vector    []float32
	// Start and End are the bytes of the chunk text the vector stands for;
	// 0,0 means the whole chunk.
	Start, End int
}

// VectorQuery asks for the K chunks nearest to Vector among the named
// collections, which must all use Space.
type VectorQuery struct {
	Space       rag.SpaceID
	Collections []string
	Vector      []float32
	K           int
}

// VectorHit is a chunk scored by the cosine similarity of its best window.
type VectorHit struct {
	ChunkID    rag.ChunkID
	DocumentID rag.DocumentID
	Score      float64
	// Start and End are those of the best window.
	Start, End int
}

// VectorIndex stores embeddings and answers nearest-neighbour queries.
type VectorIndex interface {
	// PutEmbeddings stores vectors in the space (existing chunk hash and window
	// pairs are kept) and marks ready every pending document of the space whose
	// chunk hashes all have an embedding. All windows of a chunk hash belong in
	// one call.
	PutEmbeddings(ctx context.Context, p rag.Principal, space rag.SpaceID, es []Embedding) error
	// KNN returns up to K chunks of ready, live documents the principal may read
	// (a read group in Principal.Groups, or BypassACL), best first. The read-group
	// filter runs inside the query, never on its results.
	KNN(ctx context.Context, p rag.Principal, q VectorQuery) ([]VectorHit, error)
}

// LexicalQuery asks for the K chunks best matching the words of Query among
// the named collections.
type LexicalQuery struct {
	Collections []string
	Query       string
	K           int
}

// LexicalHit is a chunk scored by full-text relevance (higher is better; the
// scale is the store's own, only the order is meaningful).
type LexicalHit struct {
	ChunkID    rag.ChunkID
	DocumentID rag.DocumentID
	Score      float64
}

// LexicalIndex answers full-text queries over chunk text, heading path and
// document path (the paths weigh more): SQLite FTS5 bm25, Postgres tsvector
// ts_rank_cd. Chunks matching all words of the query come first, so identifiers
// and error codes find exactly their chunks; when they are fewer than K, chunks
// matching any word follow (AndThenOr), so a question still finds something.
type LexicalIndex interface {
	// Lexical returns up to K chunks of live documents the principal may read
	// (a read group in Principal.Groups, or BypassACL), best first, ties by
	// chunk id. Unlike KNN it does not wait for embeddings: a pending document
	// is searchable. The read-group filter runs inside the query.
	Lexical(ctx context.Context, p rag.Principal, q LexicalQuery) ([]LexicalHit, error)
}

// AndThenOr runs the all-words query and, when it returns fewer than k hits,
// appends the any-word hits not seen yet, up to k. query returns rows of
// chunk id, document id and score.
func AndThenOr(k int, query func(anyWord bool) (*sql.Rows, error)) ([]LexicalHit, error) {
	hits, err := lexicalHits(query(false))
	if err != nil || len(hits) >= k {
		return hits, err
	}
	more, err := lexicalHits(query(true))
	if err != nil {
		return nil, err
	}
	seen := map[rag.ChunkID]bool{}
	for _, h := range hits {
		seen[h.ChunkID] = true
	}
	for _, h := range more {
		if len(hits) < k && !seen[h.ChunkID] {
			hits = append(hits, h)
		}
	}
	return hits, nil
}

func lexicalHits(rows *sql.Rows, err error) ([]LexicalHit, error) {
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []LexicalHit
	for rows.Next() {
		var h LexicalHit
		if err := rows.Scan(&h.ChunkID, &h.DocumentID, &h.Score); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// TenantCollection names a collection of a tenant.
type TenantCollection struct {
	TenantID rag.TenantID
	Name     string
}

// Store is the persistence seam.
type Store interface {
	VectorIndex
	LexicalIndex
	Backup
	Graph
	Meta
	// Backend is the jobs table the queue workers claim from (all tenants).
	queue.Backend
	// EnqueueJob adds a job to the principal's tenant (see queue.Enqueue for dedup).
	EnqueueJob(ctx context.Context, p rag.Principal, e queue.Enqueue) (rag.JobID, error)
	// GetJob returns a job of the principal's tenant.
	GetJob(ctx context.Context, p rag.Principal, id rag.JobID) (rag.Job, error)
	// ListJobs returns the tenant's jobs, newest first, narrowed by status and kind.
	ListJobs(ctx context.Context, p rag.Principal, f rag.JobFilter) ([]rag.Job, error)
	// JobCounts counts jobs of every tenant by kind and status.
	JobCounts(ctx context.Context) ([]JobCount, error)
	// Sessions is the store of the web UI's browser sessions: no tenant, and
	// outside backups.
	Sessions() oidcsession.Store
	// InstanceID returns the id of this database (origin for sync).
	InstanceID(ctx context.Context) (rag.InstanceID, error)
	// EnsureTenant creates the tenant when it does not exist yet.
	EnsureTenant(ctx context.Context, id rag.TenantID) error
	// RegisterSpace records an embedding space (idempotent by space key),
	// ensures its vector index and returns its id, to be passed to
	// CreateCollection.
	RegisterSpace(ctx context.Context, sp embed.Space, maxTokens int) (rag.SpaceID, error)

	ListCollections(ctx context.Context, p rag.Principal) ([]rag.Collection, error)
	// CreateCollection returns ErrExists when the tenant already has the name.
	CreateCollection(ctx context.Context, p rag.Principal, c rag.CollectionSpec, space rag.SpaceID) (rag.Collection, error)
	// DeleteCollection removes the collection with its documents and chunks;
	// its change-feed entries are kept.
	DeleteCollection(ctx context.Context, p rag.Principal, name string) error
	// SetCollectionSpace rebinds the collection to another registered space
	// and marks its live documents pending until they are embedded there.
	SetCollectionSpace(ctx context.Context, p rag.Principal, name string, space rag.SpaceID) error
	// MissingEmbeddings returns up to limit chunks, one per chunk hash, of the
	// collection's live, not failed documents whose hash has no embedding in the
	// collection's space, ordered by hash and starting after the hash `after`
	// (only ChunkHash, HeadingPath and Text are set).
	MissingEmbeddings(ctx context.Context, p rag.Principal, collection, after string, limit int) ([]rag.Chunk, error)
	// FailChunk marks failed the pending documents of the collection that hold
	// the chunk hash, so it is not sent to the embedder again.
	FailChunk(ctx context.Context, p rag.Principal, collection, hash string) error
	// RetryDocument puts a failed document back to pending.
	RetryDocument(ctx context.Context, p rag.Principal, ref rag.DocRef) error
	// PendingCollections lists, across tenants, the collections holding
	// live pending documents (the startup sweep re-queues their embedding).
	PendingCollections(ctx context.Context) ([]TenantCollection, error)
	// DocRefs maps document ids of the tenant that the principal may read to
	// their collection and path; other ids are left out.
	DocRefs(ctx context.Context, p rag.Principal, ids []rag.DocumentID) (map[rag.DocumentID]rag.DocRef, error)

	// PutDocument writes a new version with its chunks, groups and a change
	// row in one transaction. The document starts pending and live again if it
	// was a tombstone.
	PutDocument(ctx context.Context, p rag.Principal, w DocumentWrite) (rag.Document, error)
	// Reads (GetDocument, GetChunk, ListChunks, Changes) see only documents
	// with a read group in common with the principal, admins excepted; the
	// join is inside the SQL. Writes to an existing document (PutDocument,
	// DeleteDocument) need one of its stamped write groups: rag.ErrNotFound when
	// the principal cannot read it either, rag.ErrForbidden when it can.
	//
	// StaleACL reports whether any document of the tenant carries another
	// rules hash; RestampACL rewrites the groups of those documents from
	// stamp (without a new version or change row) and returns how many.
	StaleACL(ctx context.Context, p rag.Principal, hash string) (bool, error)
	RestampACL(ctx context.Context, p rag.Principal, hash string, stamp func(rag.DocRef) access.Stamp) (int, error)

	// GetDocument also returns tombstones (Deleted is set).
	GetDocument(ctx context.Context, p rag.Principal, ref rag.DocRef) (rag.Document, error)
	// DeleteDocument tombstones the document, drops its chunks and records a
	// delete change with the next version.
	DeleteDocument(ctx context.Context, p rag.Principal, ref rag.DocRef) error
	GetChunk(ctx context.Context, p rag.Principal, id rag.ChunkID) (rag.Chunk, error)
	// GetChunks returns the readable ones of the tenant's chunks by id (one query).
	GetChunks(ctx context.Context, p rag.Principal, ids []rag.ChunkID) (map[rag.ChunkID]rag.Chunk, error)
	// ChunksAround returns the readable chunks of the document within n ordinals
	// of ordinal, the chunk at ordinal itself excluded, in ordinal order.
	ChunksAround(ctx context.Context, p rag.Principal, doc rag.DocumentID, ordinal, n int) ([]rag.Chunk, error)
	// DocumentContent returns the stored Markdown of a live document the principal may read.
	DocumentContent(ctx context.Context, p rag.Principal, ref rag.DocRef) (string, error)
	// ListEmbeddings returns the collection's embeddings, in its space, of the
	// chunk hashes (tenant-scoped; hashes name the caller's readable chunks).
	ListEmbeddings(ctx context.Context, p rag.Principal, collection string, hashes []string) ([]Embedding, error)
	// ListChunks returns the document's chunks in ordinal order.
	ListChunks(ctx context.Context, p rag.Principal, ref rag.DocRef) ([]rag.Chunk, error)

	// Changes returns up to limit entries of the collection's feed with Seq > after,
	// or rag.ErrCursorExpired when 0 < after < the highest seq GCTombstones removed,
	// unless full (a read from 0 paging on).
	Changes(ctx context.Context, p rag.Principal, collection string, after int64, limit int, full bool) ([]rag.Change, error)
	// GCTombstones removes, in every tenant, the documents deleted before
	// the cutoff with their feed entries, and returns how many it removed.
	GCTombstones(ctx context.Context, before time.Time) (int, error)
	// SyncCursors returns the pull and push cursors of a peer's collection (0 when new);
	// SetSyncCursors stores them.
	SyncCursors(ctx context.Context, p rag.Principal, peer, collection string) (pull, push int64, err error)
	SetSyncCursors(ctx context.Context, p rag.Principal, peer, collection string, pull, push int64) error
	// SyncedPaths returns the paths of the collection's live documents whose
	// last version a pull from source wrote.
	SyncedPaths(ctx context.Context, p rag.Principal, collection, source string) ([]string, error)
	Close() error
}
