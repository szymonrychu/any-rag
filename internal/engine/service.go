package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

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
		ok, warn, err := e.ingestWithLinks(ctx, p, ref, f, req.WarnMissing)
		if warn != "" {
			res.Warnings = append(res.Warnings, warn)
		}
		if ok {
			changed = append(changed, ref)
		}
		if err != nil {
			// Files already written still need their embedding.
			if len(changed) > 0 {
				if _, enqueueErr := e.enqueueEmbed(ctx, p, rag.JobEmbedDocument, req.Collection); enqueueErr != nil {
					err = errors.Join(err, enqueueErr)
				}
			}
			return res, err
		}
		if !ok {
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

// ingestWithLinks writes the file and then its meta and links; every link target is
// checked first, so a bad link writes nothing. Links are added also when the
// content is unchanged.
func (e *Engine) ingestWithLinks(ctx context.Context, p rag.Principal, ref rag.DocRef, f rag.IngestFile, warnMissing bool) (bool, string, error) {
	if err := e.checkIngestLinks(ctx, p, ref, f.Links); err != nil {
		return false, "", err
	}
	if err := e.checkIngestMeta(ref, f); err != nil {
		return false, "", err
	}
	warn, err := e.precheckIngestMeta(ctx, p, ref, f, warnMissing)
	if err != nil {
		return false, "", err
	}
	ok, err := e.ingestFile(ctx, p, ref, f.Content, "")
	if err != nil {
		return false, "", err
	}
	// A written file is reported even when meta or linking then fails, so it
	// is still enqueued for embedding.
	if err := e.metaIngested(ctx, p, ref, f); err != nil {
		return ok, warn, err
	}
	return ok, warn, e.linkIngested(ctx, p, ref, f.Links)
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

// ingestFile writes one file and reports whether its content changed; source
// names the pull that wrote it (” for a local write).
func (e *Engine) ingestFile(ctx context.Context, p rag.Principal, ref rag.DocRef, content []byte, source string) (bool, error) {
	rules := e.rules.For(p.TenantID)
	stamp, err := rules.AuthorizeWrite(p, ref)
	if err != nil {
		return false, err
	}
	src, hash := normalized(content)
	// Read as the system identity: the write is authorized, and the no-op
	// check must not depend on the caller's read groups.
	prev, err := e.st.GetDocument(ctx, system(p.TenantID), ref)
	switch {
	case err == nil && !prev.Deleted && prev.ContentHash == hash:
		// Unchanged, but a failed document is tried again.
		if prev.Status != rag.DocFailed || !mayWrite(p, prev) {
			return false, nil
		}
		return true, e.st.RetryDocument(ctx, p, ref)
	case err != nil && !isNotFound(err):
		return false, err
	}
	doc, err := markdown.Parse(src)
	if err != nil {
		return false, fmt.Errorf("%s/%s: %w", ref.Collection, ref.Path, err)
	}
	merged := markdown.Merge(doc.Chunks, markdown.DefaultMinTokens, markdown.DefaultMaxTokens)
	chunks := make([]rag.Chunk, len(merged))
	for i, c := range merged {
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
		OriginInstanceID: origin, SizeBytes: int64(len(src)), Content: string(src), SyncSource: source, FrontMatter: doc.FrontMatter,
		ACLRuleID: stamp.RuleID, ACLConfigHash: rules.Hash(), ReadGroups: stamp.Read, WriteGroups: stamp.Write, Chunks: chunks})
	return err == nil, err
}

// normalized returns the normalised Markdown and its content hash.
func normalized(content []byte) ([]byte, string) {
	src := markdown.Normalize(content)
	sum := sha256.Sum256(src)
	return src, hex.EncodeToString(sum[:])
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
	// after is the keyset cursor of the pass over the missing hashes. A pass
	// that reaches the end rescans from the start for versions written
	// meanwhile. A batch failing permanently is logged and skipped, and a chunk
	// that breaks the embedder marks its documents failed; either error is
	// returned once the rest is embedded.
	iso := &isolation{p: sys, col: col, emb: emb}
	var after string
	var failed error
	for settled, rescan := 0, false; ; {
		if err := ctx.Err(); err != nil {
			return err
		}
		missing, err := e.st.MissingEmbeddings(ctx, sys, col.Name, after, embedBatch)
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
			if after == "" || failed != nil {
				return failed
			}
			after, rescan = "", true
			continue
		}
		if rescan {
			if settled++; settled > maxSettleRounds {
				return fmt.Errorf("collection %q: still changing after %d rounds", col.Name, maxSettleRounds)
			}
			rescan = false
		}
		after = missing[len(missing)-1].ChunkHash
		err = e.embedMissing(ctx, iso, missing)
		if iso.failed != nil {
			failed = iso.failed
		}
		if err != nil {
			if !queue.IsPermanent(err) {
				return err
			}
			slog.Warn("embed batch skipped", "collection", col.Name, "error", err)
			failed = err // not rescanned: the failed hashes would stay missing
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
	limit := windowLimit(emb, emb.Space().DocPrefix)
	err := e.embedWindows(ctx, p, emb, space, chunks, limit)
	if len(chunks) != 1 || !embed.TooLong(err) {
		return err
	}
	// The embedder takes less than it was said to: cut this chunk smaller.
	size := markdown.EstimateTokens(markdown.Chunk{HeadingPath: chunks[0].HeadingPath, Text: chunks[0].Text}.EmbedText())
	if limit > 0 {
		size = min(size, limit)
	}
	for size > minWindowTokens && embed.TooLong(err) {
		size = max(size/2, minWindowTokens)
		err = e.embedWindows(ctx, p, emb, space, chunks, size)
	}
	return err
}

// embedWindows embeds chunks in windows of at most limit estimated tokens and
// stores all their vectors at once.
func (e *Engine) embedWindows(ctx context.Context, p rag.Principal, emb embed.Embedder, space rag.SpaceID, chunks []rag.Chunk, limit int) error {
	var texts []string
	var es []store.Embedding
	for _, c := range chunks {
		for i, w := range (markdown.Chunk{HeadingPath: c.HeadingPath, Text: c.Text}).Windows(limit, limit/8) {
			texts = append(texts, w.Text)
			es = append(es, store.Embedding{ChunkHash: c.ChunkHash, Window: i, Start: w.Start, End: w.End})
		}
	}
	vecs, err := emb.EmbedDocuments(ctx, texts)
	if err != nil {
		if embed.Splittable(err) {
			return suspectError{unnamed(err)}
		}
		return unnamed(err)
	}
	if len(vecs) != len(texts) {
		return queue.Permanent(fmt.Errorf("embedder returned %d vectors for %d texts", len(vecs), len(texts)))
	}
	for i := range es {
		es[i].Vector = vecs[i]
	}
	return e.st.PutEmbeddings(ctx, p, space, es)
}

// DeleteDocument tombstones a document the principal may write.
func (e *Engine) DeleteDocument(ctx context.Context, p rag.Principal, ref rag.DocRef) error {
	if _, err := e.rules.For(p.TenantID).AuthorizeWrite(p, ref); err != nil {
		return err
	}
	return e.st.DeleteDocument(ctx, p, ref)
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

// Ready reaches the store with a real query (the instance id is cached, so it
// proves nothing about the connection).
func (e *Engine) Ready(ctx context.Context) error {
	_, err := e.st.ListCollections(ctx, e.principal)
	return err
}
