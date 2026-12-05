// Package store defines tenant-scoped persistence. Only internal/engine imports it.
package store

import (
	"context"

	"github.com/szymonrychu/any-rag/internal/rag"
)

// Store is the persistence seam. Every data method takes the tenant id from
// the principal, so isolation is enforced below the engine. Later milestones
// extend it with documents, chunks, embeddings, jobs and changes.
type Store interface {
	// InstanceID returns the id of this database (origin for sync).
	InstanceID(ctx context.Context) (string, error)
	ListCollections(ctx context.Context, tenantID string) ([]rag.Collection, error)
	CreateCollection(ctx context.Context, tenantID string, c rag.CollectionSpec, spaceID int64) (rag.Collection, error)
	DeleteCollection(ctx context.Context, tenantID, name string) error
	GetDocument(ctx context.Context, tenantID string, ref rag.DocRef) (rag.Document, error)
	GetChunk(ctx context.Context, tenantID string, id rag.ChunkID) (rag.Chunk, error)
	GetJob(ctx context.Context, tenantID string, id rag.JobID) (rag.Job, error)
	Close() error
}
