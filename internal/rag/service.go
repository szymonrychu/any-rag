// Package rag defines the Service interface, the one seam every frontend uses,
// and the domain types it exchanges.
package rag

import (
	"context"
	"io"
)

// ChangesRequest asks for the change feed after a cursor.
type ChangesRequest struct {
	Collection string `json:"collection"`
	After      int64  `json:"after"`
	Limit      int    `json:"limit,omitempty"`
	// Full marks a read that started at 0 and pages on: its cursor is not
	// checked against the collected tombstones (no 410).
	Full bool `json:"full,omitempty"`
}

// ApplyOptions tunes the sync push side.
type ApplyOptions struct {
	Collection string `json:"collection"`
	DryRun     bool   `json:"dry_run,omitempty"`
	// Force applies documents even when the receiver's version is not one the
	// sender descends from (otherwise reported as a conflict).
	Force bool `json:"force,omitempty"`
	// Wait blocks until the applied documents are embedded (local mode).
	Wait bool `json:"wait,omitempty"`
}

// ApplyReport counts what a push applied.
type ApplyReport struct {
	Applied   int      `json:"applied"`
	Skipped   int      `json:"skipped"`
	Conflicts []string `json:"conflicts,omitempty"`
	// Forbidden lists the paths the principal may not write.
	Forbidden []string `json:"forbidden,omitempty"`
	// Reembed counts applied documents the receiver embeds itself (no
	// vectors in its embedding space came with them).
	Reembed int `json:"reembed_queued,omitempty"`
	// Removed lists the documents a full pull deleted because the remote no
	// longer sends them (their tombstones were collected).
	Removed []string `json:"removed,omitempty"`
	// Cursor is the feed position of the applied records (their manifest's).
	Cursor int64 `json:"cursor,omitempty"`
}

// BackupReport describes a full backup archive: the source database and the
// rows of each table.
type BackupReport struct {
	Dialect       string           `json:"dialect"`
	SchemaVersion int64            `json:"schema_version"`
	InstanceID    InstanceID       `json:"instance_id"`
	Rows          map[string]int64 `json:"rows"`
}

// GetOptions tunes GetDocument.
type GetOptions struct {
	// Content fills Document.Content with the stored markdown.
	Content bool
	// Parts fills Document.PartSpans and implies Content.
	Parts bool
}

// Service is implemented by engine (local database) and client (remote API).
type Service interface {
	ListCollections(ctx context.Context, p Principal) ([]Collection, error)
	CreateCollection(ctx context.Context, p Principal, c CollectionSpec) (Collection, error)
	DeleteCollection(ctx context.Context, p Principal, name string) error
	Ingest(ctx context.Context, p Principal, req IngestRequest) (IngestResult, error)
	// GetDocument returns a readable document; opt.Content adds its markdown.
	GetDocument(ctx context.Context, p Principal, ref DocRef, opt GetOptions) (Document, error)
	DeleteDocument(ctx context.Context, p Principal, ref DocRef) error
	GetChunk(ctx context.Context, p Principal, id ChunkID) (Chunk, error)
	Search(ctx context.Context, p Principal, req SearchRequest) ([]SearchHit, error)
	Job(ctx context.Context, p Principal, id JobID) (Job, error)
	ListJobs(ctx context.Context, p Principal, f JobFilter) ([]Job, error)
	Changes(ctx context.Context, p Principal, req ChangesRequest) (io.ReadCloser, error)
	Apply(ctx context.Context, p Principal, recs io.ReadCloser, opt ApplyOptions) (ApplyReport, error)
	// ExportBundle writes a .tar.gz of the change feed of each named collection
	// (all readable when none is named) and returns the names written.
	ExportBundle(ctx context.Context, p Principal, w io.Writer, collections []string) ([]string, error)
	// ImportBundle applies each file of a bundle to the collection it names (or
	// opt.Collection) and returns one report per file.
	ImportBundle(ctx context.Context, p Principal, r io.Reader, opt ApplyOptions) (map[string]ApplyReport, error)
	Whoami(ctx context.Context, p Principal) (Principal, error)
	// AdminExport writes a .tar.gz full backup of every tenant: every row of
	// every table, ids, history, tombstones, jobs and sync cursors included.
	// Only an Admin principal (access.admins) may call it, else ErrForbidden.
	AdminExport(ctx context.Context, p Principal, w io.Writer) (BackupReport, error)
	// AdminImport restores a full backup. It refuses (ErrExists) a store
	// holding any collection or document unless replace, which wipes every
	// tenant's data first. Admin only, like AdminExport.
	AdminImport(ctx context.Context, p Principal, r io.Reader, replace bool) (BackupReport, error)
	// Link adds a link from a document the principal may write to a readable
	// one (idempotent). An empty Relation means relates_to, an unknown one is
	// ErrInvalid.
	Link(ctx context.Context, p Principal, l Link) error
	// Unlink removes the links from -> to of the relation (empty: every
	// relation) and returns how many it removed.
	Unlink(ctx context.Context, p Principal, from, to DocRef, relation Relation) (int, error)
	// Links returns the readable links touching the document, both directions.
	Links(ctx context.Context, p Principal, ref DocRef) ([]Link, error)
	// Graph returns the most linked readable documents and the links among them.
	Graph(ctx context.Context, p Principal, req GraphRequest) (Graph, error)
	// Similar returns the semantic neighbours among the readable documents of
	// req.Docs: for each, its K nearest others by the best cosine of one of
	// its windows with one of theirs, when at least Min. Documents compare only within one
	// embedding space; unreadable, missing or unembedded ones are skipped.
	Similar(ctx context.Context, p Principal, req SimilarRequest) ([]SimilarLink, error)
	// SetMeta sets and unsets keys of the document's meta or internal_meta (a
	// write group is needed) and returns the document. Values are strings; a
	// bad key, a value over 2048 bytes or more than 64 keys is ErrInvalid. A
	// change that alters nothing writes nothing.
	SetMeta(ctx context.Context, p Principal, c MetaChange) (Document, error)
	// FindByMeta pages the readable live documents holding the meta key (and
	// value, when given), by collection and path.
	FindByMeta(ctx context.Context, p Principal, q MetaQuery) (MetaPage, error)
	// MetaFields returns the configured internal_meta field definitions.
	MetaFields(ctx context.Context, p Principal) ([]MetaField, error)
	// Ready reports whether the backing store is reachable (readiness probe).
	Ready(ctx context.Context) error
}
