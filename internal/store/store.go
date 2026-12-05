// Package store defines tenant-scoped persistence. Only internal/engine imports it.
//
// Every data method takes the Principal and reads the tenant from
// Principal.TenantID, so isolation is enforced below the engine and there is no
// second tenant argument to get out of step. The VectorIndex interface arrives
// with the vector milestone (M11) and LexicalIndex with the lexical-search
// milestone (M12); neither has a consumer before then.
package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/rag"
)

// Errors every implementation returns, matched with errors.Is.
var (
	ErrNotFound = errors.New("not found")
	ErrExists   = errors.New("already exists")
	// ErrForbidden: the principal can read the document but holds none of its write groups.
	ErrForbidden = rag.ErrForbidden
)

// GroupsJSON encodes the principal's groups for the SQL read-group join.
func GroupsJSON(p rag.Principal) string {
	b, _ := json.Marshal(append([]string{}, p.Groups...))
	return string(b)
}

// ACLStamp is the access groups a rule stamps onto a document.
type ACLStamp struct {
	RuleID      string
	Read, Write []string
}

// DocumentWrite is one new version of a document: the caller computes hashes
// and chunks, the store assigns the document id and version.
type DocumentWrite struct {
	Ref              rag.DocRef
	ContentHash      string
	ParentHash       string
	OriginInstanceID rag.InstanceID
	SizeBytes        int64
	FrontMatter      map[string]any
	// ACLRuleID and ACLConfigHash record which rule set stamped the groups.
	ACLRuleID, ACLConfigHash string
	ReadGroups               []string
	WriteGroups              []string
	// Chunks replace the document's chunks; their DocumentID is set by the store.
	Chunks []rag.Chunk
}

// Store is the persistence seam. Jobs, embeddings and indexes extend it in
// later milestones.
type Store interface {
	// InstanceID returns the id of this database (origin for sync).
	InstanceID(ctx context.Context) (rag.InstanceID, error)
	// EnsureTenant creates the tenant when it does not exist yet.
	EnsureTenant(ctx context.Context, id rag.TenantID) error
	// RegisterSpace records an embedding space (idempotent by space key) and
	// returns its id, to be passed to CreateCollection.
	RegisterSpace(ctx context.Context, sp embed.Space, maxTokens int) (rag.SpaceID, error)

	ListCollections(ctx context.Context, p rag.Principal) ([]rag.Collection, error)
	// CreateCollection returns ErrExists when the tenant already has the name.
	CreateCollection(ctx context.Context, p rag.Principal, c rag.CollectionSpec, space rag.SpaceID) (rag.Collection, error)
	// DeleteCollection removes the collection with its documents and chunks;
	// its change-feed entries are kept.
	DeleteCollection(ctx context.Context, p rag.Principal, name string) error

	// PutDocument writes a new version with its chunks, groups and a change
	// row in one transaction. The document starts pending and live again if it
	// was a tombstone.
	PutDocument(ctx context.Context, p rag.Principal, w DocumentWrite) (rag.Document, error)
	// Reads (GetDocument, GetChunk, ListChunks, Changes) see only documents
	// with a read group in common with the principal, admins excepted; the
	// join is inside the SQL. Writes to an existing document (PutDocument,
	// DeleteDocument) need one of its stamped write groups: ErrNotFound when
	// the principal cannot read it either, ErrForbidden when it can.
	//
	// StaleACL reports whether any document of the tenant carries another
	// rules hash; RestampACL rewrites the groups of those documents from
	// stamp (without a new version or change row) and returns how many.
	StaleACL(ctx context.Context, p rag.Principal, hash string) (bool, error)
	RestampACL(ctx context.Context, p rag.Principal, hash string, stamp func(rag.DocRef) ACLStamp) (int, error)

	// GetDocument also returns tombstones (Deleted is set).
	GetDocument(ctx context.Context, p rag.Principal, ref rag.DocRef) (rag.Document, error)
	// DeleteDocument tombstones the document, drops its chunks and records a
	// delete change with the next version.
	DeleteDocument(ctx context.Context, p rag.Principal, ref rag.DocRef) error
	GetChunk(ctx context.Context, p rag.Principal, id rag.ChunkID) (rag.Chunk, error)
	// ListChunks returns the document's chunks in ordinal order.
	ListChunks(ctx context.Context, p rag.Principal, ref rag.DocRef) ([]rag.Chunk, error)

	// Changes returns up to limit entries of the collection's feed with Seq > after.
	Changes(ctx context.Context, p rag.Principal, collection string, after int64, limit int) ([]rag.Change, error)
	Close() error
}
