package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/google/uuid"
	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/markdown"
	"github.com/szymonrychu/any-rag/internal/queue"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
)

// embedBatch is how many chunk hashes one embedding round loads and stores.
const embedBatch = 256

// ListCollections lists the tenant's collections.
func (e *Engine) ListCollections(ctx context.Context, p rag.Principal) ([]rag.Collection, error) {
	return e.st.ListCollections(ctx, p)
}

// CreateCollection creates a collection bound to the space of a configured
// embedder. Only admins (and the trusted all-groups local principal) may.
func (e *Engine) CreateCollection(ctx context.Context, p rag.Principal, c rag.CollectionSpec) (rag.Collection, error) {
	if !p.BypassACL() {
		return rag.Collection{}, fmt.Errorf("create collection %q: %w", c.Name, rag.ErrForbidden)
	}
	space, ok := e.byName[c.Embedder]
	if !ok {
		return rag.Collection{}, fmt.Errorf("create collection %q: embedder %q is not configured", c.Name, c.Embedder)
	}
	if err := e.st.EnsureTenant(ctx, p.TenantID); err != nil {
		return rag.Collection{}, err
	}
	return e.st.CreateCollection(ctx, p, c, space)
}

// DeleteCollection removes a collection; admins only.
func (e *Engine) DeleteCollection(ctx context.Context, p rag.Principal, name string) error {
	if !p.BypassACL() {
		return fmt.Errorf("delete collection %q: %w", name, rag.ErrForbidden)
	}
	return e.st.DeleteCollection(ctx, p, name)
}

// Ingest writes each changed file as a new document version and queues its
// collection's embedding; unchanged content is skipped. With Wait it runs the
// queue inline until every changed document is embedded (local blocking mode).
func (e *Engine) Ingest(ctx context.Context, p rag.Principal, req rag.IngestRequest) (rag.IngestResult, error) {
	var res rag.IngestResult
	var changed []rag.DocRef
	for _, f := range req.Files {
		ref := rag.DocRef{Collection: req.Collection, Path: f.Path}
		ok, err := e.ingestFile(ctx, p, ref, f.Content)
		if err != nil {
			// Files already written still need their embedding.
			if len(changed) > 0 {
				if _, enqueueErr := e.enqueueEmbed(ctx, p, rag.JobEmbedDocument, req.Collection); enqueueErr != nil {
					err = errors.Join(err, enqueueErr)
				}
			}
			return res, err
		}
		if ok {
			changed = append(changed, ref)
		} else {
			res.Unchanged = append(res.Unchanged, f.Path)
		}
	}
	if len(changed) == 0 {
		return res, nil
	}
	id, err := e.enqueueEmbed(ctx, p, rag.JobEmbedDocument, req.Collection)
	if err != nil {
		return res, err
	}
	res.JobIDs = append(res.JobIDs, id)
	if req.Wait {
		return res, e.waitEmbedded(ctx, p, id, req.Collection, changed)
	}
	return res, nil
}

// waitEmbedded waits for job id, then until none of refs is pending: a
// document still pending once its job is done (written again meanwhile)
// gets the collection's embedding queued again.
func (e *Engine) waitEmbedded(ctx context.Context, p rag.Principal, id rag.JobID, collection string, refs []rag.DocRef) error {
	sys := system(p.TenantID)
	for {
		if err := e.wait(ctx, p, id); err != nil {
			return err
		}
		pending := false
		for _, ref := range refs {
			doc, err := e.st.GetDocument(ctx, sys, ref)
			if err != nil {
				return err
			}
			if doc.Status == rag.DocFailed {
				return fmt.Errorf("document %s/%s: embedding failed", ref.Collection, ref.Path)
			}
			pending = pending || (!doc.Deleted && doc.Status == rag.DocPending)
		}
		if !pending {
			return nil
		}
		var err error
		if id, err = e.enqueueEmbed(ctx, p, rag.JobEmbedDocument, collection); err != nil {
			return err
		}
	}
}

// ingestFile writes one file and reports whether its content changed.
func (e *Engine) ingestFile(ctx context.Context, p rag.Principal, ref rag.DocRef, content []byte) (bool, error) {
	stamp, err := e.rules.AuthorizeWrite(p, ref)
	if err != nil {
		return false, err
	}
	src := markdown.Normalize(content)
	sum := sha256.Sum256(src)
	hash := hex.EncodeToString(sum[:])
	// Read as the system identity: the write is authorized, and the no-op
	// check must not depend on the caller's read groups.
	prev, err := e.st.GetDocument(ctx, system(p.TenantID), ref)
	switch {
	case err == nil && !prev.Deleted && prev.ContentHash == hash:
		return false, nil
	case err != nil && !isNotFound(err):
		return false, err
	}
	doc, err := markdown.Parse(src)
	if err != nil {
		return false, fmt.Errorf("%s/%s: %w", ref.Collection, ref.Path, err)
	}
	chunks := make([]rag.Chunk, len(doc.Chunks))
	for i, c := range doc.Chunks {
		id, err := uuid.NewV7()
		if err != nil {
			return false, err
		}
		chunks[i] = rag.Chunk{ID: rag.ChunkID(id.String()), Ordinal: c.Ordinal, Kind: rag.ChunkKind(c.Kind), ChunkHash: c.Hash,
			HeadingPath: c.HeadingPath, Text: c.Text, StartLine: c.StartLine, EndLine: c.EndLine,
			StartByte: c.StartByte, EndByte: c.EndByte, Lang: rag.Lang(c.Lang)}
	}
	origin, err := e.st.InstanceID(ctx)
	if err != nil {
		return false, err
	}
	_, err = e.st.PutDocument(ctx, p, store.DocumentWrite{Ref: ref, ContentHash: hash, ParentHash: prev.ContentHash,
		OriginInstanceID: origin, SizeBytes: int64(len(src)), FrontMatter: doc.FrontMatter,
		ACLRuleID: stamp.RuleID, ACLConfigHash: e.rules.Hash(), ReadGroups: stamp.Read, WriteGroups: stamp.Write, Chunks: chunks})
	return err == nil, err
}

// maxSettleRounds bounds how often one embed job finds new work after it
// thought it was done; past it the job retries later with backoff.
const maxSettleRounds = 8

// embedHandler runs embed_document and reembed_collection jobs: it embeds
// every chunk hash of the collection missing from its space, then marks ready
// the documents whose hashes are all embedded, and checks again for versions
// written meanwhile. A job for a collection that is gone completes as a
// no-op, as does one whose work an earlier job did.
func (e *Engine) embedHandler(ctx context.Context, j queue.Claimed) error {
	var pl embedPayload
	if err := json.Unmarshal(j.Payload, &pl); err != nil {
		return queue.Permanent(fmt.Errorf("%s payload: %w", j.Kind, err))
	}
	sys := system(j.TenantID)
	col, ok, err := e.collection(ctx, sys, pl.Collection)
	if err != nil || !ok {
		return err
	}
	emb, has := e.spaces[col.SpaceID]
	if !has {
		return queue.Permanent(fmt.Errorf("collection %q: no configured embedder for space %d", col.Name, col.SpaceID))
	}
	for settled := 0; ; {
		if err := ctx.Err(); err != nil {
			return err
		}
		missing, err := e.st.MissingEmbeddings(ctx, sys, col.Name, embedBatch)
		if err != nil {
			return err
		}
		if len(missing) == 0 {
			// Nothing new to store: the call only marks ready the documents
			// whose hashes are all embedded already (unchanged chunks, empty
			// documents).
			if err := e.st.PutEmbeddings(ctx, sys, col.SpaceID, nil); err != nil {
				return err
			}
			if missing, err = e.st.MissingEmbeddings(ctx, sys, col.Name, embedBatch); err != nil {
				return err
			}
			if len(missing) == 0 {
				return nil
			}
			if settled++; settled > maxSettleRounds {
				return fmt.Errorf("collection %q: still changing after %d rounds", col.Name, maxSettleRounds)
			}
		}
		if err := e.embed(ctx, sys, emb, col.SpaceID, missing); err != nil {
			return err
		}
	}
}

// collection returns the tenant's collection by name; false when it is gone.
func (e *Engine) collection(ctx context.Context, p rag.Principal, name string) (rag.Collection, bool, error) {
	cols, err := e.st.ListCollections(ctx, p)
	if err != nil {
		return rag.Collection{}, false, err
	}
	for _, c := range cols {
		if c.Name == name {
			return c, true, nil
		}
	}
	return rag.Collection{}, false, nil
}

// embed embeds the chunks window by window and stores the vectors.
func (e *Engine) embed(ctx context.Context, p rag.Principal, emb embed.Embedder, space rag.SpaceID, chunks []rag.Chunk) error {
	var texts []string
	var es []store.Embedding
	for _, c := range chunks {
		for w, t := range (markdown.Chunk{HeadingPath: c.HeadingPath, Text: c.Text}).Windows(emb.MaxTokens(), emb.MaxTokens()/8) {
			texts = append(texts, t)
			es = append(es, store.Embedding{ChunkHash: c.ChunkHash, Window: w})
		}
	}
	vecs, err := emb.EmbedDocuments(ctx, texts)
	if err != nil {
		return err
	}
	if len(vecs) != len(texts) {
		return queue.Permanent(fmt.Errorf("embedder returned %d vectors for %d texts", len(vecs), len(texts)))
	}
	for i := range es {
		es[i].Vector = vecs[i]
	}
	return e.st.PutEmbeddings(ctx, p, space, es)
}

// GetDocument returns a readable document.
func (e *Engine) GetDocument(ctx context.Context, p rag.Principal, ref rag.DocRef) (rag.Document, error) {
	return e.st.GetDocument(ctx, p, ref)
}

// DeleteDocument tombstones a document the principal may write.
func (e *Engine) DeleteDocument(ctx context.Context, p rag.Principal, ref rag.DocRef) error {
	if _, err := e.rules.AuthorizeWrite(p, ref); err != nil {
		return err
	}
	return e.st.DeleteDocument(ctx, p, ref)
}

// GetChunk returns a readable chunk.
func (e *Engine) GetChunk(ctx context.Context, p rag.Principal, id rag.ChunkID) (rag.Chunk, error) {
	return e.st.GetChunk(ctx, p, id)
}

func isNotFound(err error) bool { return errors.Is(err, rag.ErrNotFound) }

// Job returns a job of the principal's tenant.
func (e *Engine) Job(ctx context.Context, p rag.Principal, id rag.JobID) (rag.Job, error) {
	return e.st.GetJob(ctx, p, id)
}

// Whoami reports the principal as the engine sees it.
func (e *Engine) Whoami(_ context.Context, p rag.Principal) (rag.Principal, error) { return p, nil }

// ListJobs lists the principal's tenant's jobs, newest first.
func (e *Engine) ListJobs(ctx context.Context, p rag.Principal, f rag.JobFilter) ([]rag.Job, error) {
	return e.st.ListJobs(ctx, p, f)
}

// Changes arrives with sync (M22).
func (e *Engine) Changes(context.Context, rag.Principal, rag.ChangesRequest) (io.ReadCloser, error) {
	return nil, fmt.Errorf("changes: %w", rag.ErrNotImplemented)
}

// Apply arrives with sync (M22).
func (e *Engine) Apply(context.Context, rag.Principal, io.ReadCloser, rag.ApplyOptions) (rag.ApplyReport, error) {
	return rag.ApplyReport{}, fmt.Errorf("apply: %w", rag.ErrNotImplemented)
}

// Ready reaches the store with a real query (the instance id is cached, so it
// proves nothing about the connection).
func (e *Engine) Ready(ctx context.Context) error {
	_, err := e.st.ListCollections(ctx, e.principal)
	return err
}
