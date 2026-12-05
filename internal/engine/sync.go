package engine

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
	"github.com/szymonrychu/any-rag/internal/sync"
)

// changePage is how many feed entries one store call reads.
const changePage = 500

func invalidf(format string, a ...any) error {
	return fmt.Errorf("%w: %s", rag.ErrInvalid, fmt.Sprintf(format, a...))
}

// Changes returns the collection's records after the cursor as NDJSON: a
// manifest, then the current state of each changed document the principal may
// read (a document record with its embeddings, or a tombstone). Limit bounds
// the feed entries read; 0 reads them all.
func (e *Engine) Changes(ctx context.Context, p rag.Principal, req rag.ChangesRequest) (io.ReadCloser, error) {
	s, err := e.spoolChanges(ctx, p, req)
	if err != nil {
		return nil, err
	}
	return s, nil
}

// spool is a collection's record stream held in a temp file, with its size
// known up front (tar needs it). Close removes the file.
type spool struct {
	io.Reader
	size int64
	file *os.File
}

func (s *spool) Close() error { return errors.Join(s.file.Close(), os.Remove(s.file.Name())) }

// spoolChanges writes the records of one collection straight into a temp
// file, record by record, so no whole-collection buffer is held in memory. The
// manifest carries counts known only afterwards, so it is appended after the
// body and read ahead of it.
func (e *Engine) spoolChanges(ctx context.Context, p rag.Principal, req rag.ChangesRequest) (_ *spool, err error) {
	col, ok, err := e.collection(ctx, p, req.Collection)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("collection %q: %w", req.Collection, rag.ErrNotFound)
	}
	var spaceKey string
	if emb, has := e.spaces[col.SpaceID]; has {
		spaceKey = emb.Space().Key()
	}
	limit := cmp.Or(req.Limit, changePage)
	var order []rag.DocumentID
	seen := map[rag.DocumentID]bool{}
	cursor := req.After
	for {
		page, err := e.st.Changes(ctx, p, col.Name, cursor, limit)
		if err != nil {
			return nil, err
		}
		for _, c := range page {
			cursor = c.Seq
			if !seen[c.DocumentID] {
				seen[c.DocumentID] = true
				order = append(order, c.DocumentID)
			}
		}
		if req.Limit > 0 || len(page) < limit {
			break
		}
	}
	refs, err := e.st.DocRefs(ctx, p, order)
	if err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp("", "any-rag-changes-*.ndjson")
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, tmp.Close(), os.Remove(tmp.Name()))
		}
	}()
	body := bufio.NewWriter(tmp)
	counts := map[string]int{}
	for _, id := range order {
		ref, ok := refs[id]
		if !ok {
			continue
		}
		n, err := e.writeDocument(ctx, p, body, ref, spaceKey)
		if err != nil {
			return nil, err
		}
		counts[n.Type]++
		counts[sync.TypeEmbedding] += n.Embeddings
	}
	if err := body.Flush(); err != nil {
		return nil, err
	}
	bodySize, err := tmp.Seek(0, io.SeekCurrent)
	if err != nil {
		return nil, err
	}
	origin, err := e.st.InstanceID(ctx)
	if err != nil {
		return nil, err
	}
	// The manifest is written into the same file after the body, then read
	// back first through a section reader: no second file, no RAM copy.
	manifest := sync.Record{Type: sync.TypeManifest, Format: sync.Format, Source: origin, Tenant: p.TenantID,
		Collection: col.Name, SpaceKey: spaceKey, Counts: counts, Cursor: cursor}
	if err := sync.Encode(tmp, manifest); err != nil {
		return nil, err
	}
	total, err := tmp.Seek(0, io.SeekCurrent)
	if err != nil {
		return nil, err
	}
	r := io.MultiReader(io.NewSectionReader(tmp, bodySize, total-bodySize), io.NewSectionReader(tmp, 0, bodySize))
	return &spool{Reader: r, size: total, file: tmp}, nil
}

type written struct {
	Type       string
	Embeddings int
}

// writeDocument writes the record of the document's current state, followed by
// the embeddings of its chunks when the collection's space is known.
func (e *Engine) writeDocument(ctx context.Context, p rag.Principal, w io.Writer, ref rag.DocRef, spaceKey string) (written, error) {
	doc, err := e.st.GetDocument(ctx, p, ref)
	if err != nil {
		return written{}, err
	}
	at := doc.UpdatedAt
	if doc.Deleted {
		return written{Type: sync.TypeTombstone}, sync.Encode(w, sync.Record{Type: sync.TypeTombstone, Path: ref.Path,
			DocumentID: string(doc.ID), Version: doc.Version, DeletedAt: &at})
	}
	content, err := e.st.DocumentContent(ctx, p, ref)
	if err != nil {
		return written{}, err
	}
	if content == "" {
		return written{}, fmt.Errorf("document %s/%s has no stored content (ingested before content was kept): re-ingest it, then export again", ref.Collection, ref.Path)
	}
	rec := sync.Record{Type: sync.TypeDocument, Path: ref.Path, DocumentID: string(doc.ID), Version: doc.Version,
		ContentHash: doc.ContentHash, ParentHash: doc.ParentHash, Origin: doc.OriginInstanceID, UpdatedAt: &at,
		FrontMatter: doc.FrontMatter, Content: content, ReadGroups: doc.ReadGroups, WriteGroups: doc.WriteGroups}
	if err := sync.Encode(w, rec); err != nil || spaceKey == "" {
		return written{Type: sync.TypeDocument}, err
	}
	chunks, err := e.st.ListChunks(ctx, p, ref)
	if err != nil {
		return written{}, err
	}
	hashes := make([]string, len(chunks))
	for i, c := range chunks {
		hashes[i] = c.ChunkHash
	}
	es, err := e.st.ListEmbeddings(ctx, p, ref.Collection, hashes)
	if err != nil {
		return written{}, err
	}
	for _, em := range es {
		if err := sync.Encode(w, sync.Record{Type: sync.TypeEmbedding, SpaceKey: spaceKey, ChunkHash: em.ChunkHash,
			Window: em.Window, Vector: sync.EncodeVector(em.Vector)}); err != nil {
			return written{}, err
		}
	}
	return written{Type: sync.TypeDocument, Embeddings: len(es)}, nil
}

// Apply writes the records into a collection through the ingest path: the
// receiver chunks the Markdown, stamps groups from its own rules and embeds,
// so the sender's groups are informative only. Embedding records are taken
// when the manifest's space key is the collection's own, and only for chunk
// hashes of the document they follow; otherwise the documents are embedded
// locally. Dry runs arrive with sync over HTTP (M23).
func (e *Engine) Apply(ctx context.Context, p rag.Principal, recs io.ReadCloser, opt rag.ApplyOptions) (rep rag.ApplyReport, err error) {
	defer func() { err = errors.Join(err, recs.Close()) }()
	if opt.DryRun {
		return rep, fmt.Errorf("apply dry run: %w", rag.ErrNotImplemented)
	}
	dec := sync.NewDecoder(recs)
	first, err := dec.Next()
	if err != nil || first.Type != sync.TypeManifest {
		return rep, invalidf("records must start with a manifest (%v)", err)
	}
	name := cmp.Or(opt.Collection, first.Collection)
	col, ok, err := e.collection(ctx, p, name)
	if err != nil {
		return rep, err
	}
	if !ok {
		return rep, fmt.Errorf("collection %q: %w", name, rag.ErrNotFound)
	}
	emb, has := e.spaces[col.SpaceID]
	spaceMatches := has && first.SpaceKey == emb.Space().Key()
	sys := system(p.TenantID)

	var changed []rag.DocRef
	var batch []store.Embedding
	var accept map[string]bool // chunk hashes the preceding document may carry vectors for
	flush := func() error {
		defer func() { batch = nil }()
		if len(batch) == 0 {
			return nil
		}
		return e.st.PutEmbeddings(ctx, sys, col.SpaceID, batch)
	}
	for {
		r, err := dec.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return rep, fmt.Errorf("%w: %w", rag.ErrInvalid, err)
		}
		if r.Type != sync.TypeEmbedding {
			if err := flush(); err != nil {
				return rep, err
			}
			accept = nil
		}
		ref := rag.DocRef{Collection: name, Path: r.Path}
		switch r.Type {
		case sync.TypeManifest:
			return rep, invalidf("a second manifest in one record stream")
		case sync.TypeDocument:
			if r.Path == "" {
				return rep, invalidf("document record without a path")
			}
			if r.Content == "" {
				return rep, invalidf("document record %q has empty content", r.Path)
			}
			ok, err := e.ingestFile(ctx, p, ref, []byte(r.Content))
			switch {
			case errors.Is(err, rag.ErrForbidden):
				rep.Forbidden = append(rep.Forbidden, r.Path)
			case err != nil:
				return rep, err
			case !ok:
				rep.Skipped++
			default:
				rep.Applied++
				changed = append(changed, ref)
				if spaceMatches {
					if accept, err = e.chunkHashes(ctx, sys, ref); err != nil {
						return rep, err
					}
				}
			}
		case sync.TypeTombstone:
			cur, err := e.st.GetDocument(ctx, sys, ref)
			switch {
			case errors.Is(err, rag.ErrNotFound) || (err == nil && cur.Deleted):
				rep.Skipped++
			case err != nil:
				return rep, err
			default:
				switch err := e.DeleteDocument(ctx, p, ref); {
				case errors.Is(err, rag.ErrForbidden):
					rep.Forbidden = append(rep.Forbidden, r.Path)
				case err != nil:
					return rep, err
				default:
					rep.Applied++
				}
			}
		case sync.TypeEmbedding:
			if !accept[r.ChunkHash] || r.SpaceKey != first.SpaceKey {
				continue
			}
			v, err := sync.DecodeVector(r.Vector)
			if err != nil {
				return rep, invalidf("%v", err)
			}
			batch = append(batch, store.Embedding{ChunkHash: r.ChunkHash, Window: r.Window, Vector: v})
		}
	}
	if err := flush(); err != nil || len(changed) == 0 {
		return rep, err
	}
	id, err := e.enqueueEmbed(ctx, p, rag.JobEmbedDocument, name)
	if err != nil {
		return rep, err
	}
	if opt.Wait {
		err = e.waitEmbedded(ctx, p, id, name, changed)
	}
	return rep, err
}

func (e *Engine) chunkHashes(ctx context.Context, p rag.Principal, ref rag.DocRef) (map[string]bool, error) {
	chunks, err := e.st.ListChunks(ctx, p, ref)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(chunks))
	for _, c := range chunks {
		out[c.ChunkHash] = true
	}
	return out, nil
}
