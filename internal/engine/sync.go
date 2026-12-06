package engine

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"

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
	size   int64
	file   *os.File
	closed bool
}

// Close is idempotent: an HTTP client closes a request body it sent as well.
func (s *spool) Close() error {
	if s.closed {
		return nil
	}
	s.closed = true
	return errors.Join(s.file.Close(), os.Remove(s.file.Name()))
}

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
	hist := map[rag.DocumentID][]string{} // content hashes of each document since the cursor
	cursor := req.After
	for {
		// Pages after the first continue a read already checked.
		page, err := e.st.Changes(ctx, p, col.Name, cursor, limit, req.Full || cursor != req.After)
		if err != nil {
			return nil, err
		}
		for _, c := range page {
			cursor = c.Seq
			h, seen := hist[c.DocumentID]
			if !seen {
				order = append(order, c.DocumentID)
			}
			hist[c.DocumentID] = ancestors(h, c.ParentHash, c.ContentHash)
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
		n, err := e.writeDocument(ctx, p, body, ref, spaceKey, hist[id])
		if err != nil {
			return nil, err
		}
		counts[n.Type]++
		counts[sync.TypeEmbedding] += n.Embeddings
		counts[sync.TypeLinks] += n.Links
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

// maxAncestors bounds the hashes a record names (the most recent are kept).
const maxAncestors = 64

// ancestors adds the non-empty hashes not yet in h, keeping the last maxAncestors.
func ancestors(h []string, hashes ...string) []string {
	for _, x := range hashes {
		if x != "" && !slices.Contains(h, x) {
			h = append(h, x)
		}
	}
	return h[max(0, len(h)-maxAncestors):]
}

type written struct {
	Type       string
	Embeddings int
	Links      int
}

// writeDocument writes the record of the document's current state, followed by
// the embeddings of its chunks when the collection's space is known.
func (e *Engine) writeDocument(ctx context.Context, p rag.Principal, w io.Writer, ref rag.DocRef, spaceKey string, hist []string) (written, error) {
	doc, err := e.st.GetDocument(ctx, p, ref)
	if err != nil {
		return written{}, err
	}
	at := doc.UpdatedAt
	if doc.Deleted {
		return written{Type: sync.TypeTombstone}, sync.Encode(w, sync.Record{Type: sync.TypeTombstone, Path: ref.Path,
			DocumentID: string(doc.ID), Version: doc.Version, DeletedAt: &at, ParentHash: doc.ContentHash, Ancestors: hist})
	}
	content, err := e.st.DocumentContent(ctx, p, ref)
	if err != nil {
		return written{}, err
	}
	if content == "" {
		return written{}, fmt.Errorf("document %s/%s has no stored content (ingested before content was kept): re-ingest it, then export again", ref.Collection, ref.Path)
	}
	rec := sync.Record{Type: sync.TypeDocument, Path: ref.Path, DocumentID: string(doc.ID), Version: doc.Version,
		ContentHash: doc.ContentHash, ParentHash: doc.ParentHash, Ancestors: hist, Origin: doc.OriginInstanceID, UpdatedAt: &at,
		FrontMatter: doc.FrontMatter, Content: content, ReadGroups: doc.ReadGroups, WriteGroups: doc.WriteGroups}
	if err := sync.Encode(w, rec); err != nil {
		return written{Type: sync.TypeDocument}, err
	}
	n := 0
	if spaceKey != "" {
		if n, err = e.writeEmbeddings(ctx, p, w, ref, spaceKey); err != nil {
			return written{}, err
		}
	}
	if err := e.writeLinks(ctx, p, w, ref, doc.ID); err != nil {
		return written{}, err
	}
	return written{Type: sync.TypeDocument, Embeddings: n, Links: 1}, nil
}

// writeLinks writes the document's whole outgoing link set (readable by p;
// empty when none) so the receiver can also see links removed.
func (e *Engine) writeLinks(ctx context.Context, p rag.Principal, w io.Writer, ref rag.DocRef, id rag.DocumentID) error {
	edges, err := e.st.Edges(ctx, p, []rag.DocumentID{id})
	if err != nil {
		return err
	}
	rec := sync.Record{Type: sync.TypeLinks, Path: ref.Path}
	for _, ed := range edges {
		if ed.FromID == id {
			rec.Links = append(rec.Links, sync.LinkRef{Collection: ed.To.Collection, Path: ed.To.Path, Relation: string(ed.Relation), Origin: ed.Origin})
		}
	}
	return sync.Encode(w, rec)
}

// writeEmbeddings writes the embeddings of the document's chunks and returns how many.
func (e *Engine) writeEmbeddings(ctx context.Context, p rag.Principal, w io.Writer, ref rag.DocRef, spaceKey string) (int, error) {
	chunks, err := e.st.ListChunks(ctx, p, ref)
	if err != nil {
		return 0, err
	}
	hashes := make([]string, len(chunks))
	for i, c := range chunks {
		hashes[i] = c.ChunkHash
	}
	es, err := e.st.ListEmbeddings(ctx, p, ref.Collection, hashes)
	if err != nil {
		return 0, err
	}
	for _, em := range es {
		if err := sync.Encode(w, sync.Record{Type: sync.TypeEmbedding, SpaceKey: spaceKey, ChunkHash: em.ChunkHash,
			Window: em.Window, Vector: sync.EncodeVector(em.Vector)}); err != nil {
			return 0, err
		}
	}
	return len(es), nil
}

// Apply writes the records into a collection through the ingest path: the
// receiver chunks the Markdown, stamps groups from its own rules and embeds,
// so the sender's groups are informative only. Embedding records are taken
// when the manifest's space key is the collection's own, and only for chunk
// hashes of the document they follow; otherwise the documents are embedded
// locally. Unless opt.Force, a record whose document here is live with a
// content hash the sender never had (not its parent nor an ancestor) is a
// conflict and left alone. A dry run classifies the records and writes nothing.
func (e *Engine) Apply(ctx context.Context, p rag.Principal, recs io.ReadCloser, opt rag.ApplyOptions) (rag.ApplyReport, error) {
	return e.apply(ctx, p, recs, opt, "", nil)
}

// apply is Apply recording source on the documents it writes and the path of
// every document and tombstone record in seen (when not nil).
func (e *Engine) apply(ctx context.Context, p rag.Principal, recs io.ReadCloser, opt rag.ApplyOptions, source string, seen map[string]bool) (rep rag.ApplyReport, err error) {
	defer func() { err = errors.Join(err, recs.Close()) }()
	dec := sync.NewDecoder(recs)
	first, err := dec.Next()
	if err != nil || first.Type != sync.TypeManifest {
		return rep, invalidf("records must start with a manifest (%v)", err)
	}
	rep.Cursor = first.Cursor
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
	links := map[string][]sync.LinkRef{} // the last links record per path
	linkable := map[string]bool{}        // paths whose document record was applied or unchanged
	carried := map[string]bool{}         // paths with a document or tombstone record in this stream
	var accept map[string]bool           // chunk hashes the preceding document may carry vectors for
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
		if r.Type == sync.TypeDocument || r.Type == sync.TypeTombstone {
			if r.Path == "" {
				return rep, invalidf("%s record without a path", r.Type)
			}
			carried[r.Path] = true
			if seen != nil {
				seen[r.Path] = true
			}
		}
		switch r.Type {
		case sync.TypeManifest:
			return rep, invalidf("a second manifest in one record stream")
		case sync.TypeDocument:
			if r.Content == "" {
				return rep, invalidf("document record %q has empty content", r.Path)
			}
			_, hash := normalized([]byte(r.Content))
			before := rep.Applied + rep.Skipped
			ok, err := e.applyRecord(ctx, p, &rep, ref, r, hash, opt, func() (bool, error) { return e.ingestFile(ctx, p, ref, []byte(r.Content), source) })
			if rep.Applied+rep.Skipped > before {
				linkable[r.Path] = true
			}
			switch {
			case err != nil:
				return rep, err
			case !ok:
			case !spaceMatches:
				rep.Reembed++
				changed = append(changed, ref)
			case !opt.DryRun:
				changed = append(changed, ref)
				if accept, err = e.chunkHashes(ctx, sys, ref); err != nil {
					return rep, err
				}
			}
		case sync.TypeTombstone:
			delete(linkable, r.Path)
			if _, err := e.applyRecord(ctx, p, &rep, ref, r, "", opt, func() (bool, error) { return true, e.DeleteDocument(ctx, p, ref) }); err != nil {
				return rep, err
			}
		case sync.TypeLinks:
			links[r.Path] = r.Links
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
	if err := flush(); err != nil {
		return rep, err
	}
	if err := e.applyLinks(ctx, p, &rep, name, linkable, carried, links, !opt.DryRun); err != nil {
		return rep, err
	}
	if len(changed) == 0 || opt.DryRun {
		return rep, nil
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

// applyRecord counts one record into rep: forbidden when the rules or the
// document's own write groups refuse the principal (checked first), skipped when the target
// state (hash, "" for deleted) is already here, a conflict when the live
// version here is not one the sender descends from (unless opt.Force), else
// applied with write (not on a dry run). It reports whether it was applied.
func (e *Engine) applyRecord(ctx context.Context, p rag.Principal, rep *rag.ApplyReport, ref rag.DocRef, r sync.Record, hash string,
	opt rag.ApplyOptions, write func() (bool, error)) (bool, error) {
	forbidden := func() (bool, error) {
		rep.Forbidden = append(rep.Forbidden, ref.Path)
		return false, nil
	}
	if _, err := e.rules.AuthorizeWrite(p, ref); errors.Is(err, rag.ErrForbidden) {
		return forbidden()
	} else if err != nil {
		return false, err
	}
	cur, err := e.st.GetDocument(ctx, system(p.TenantID), ref)
	live := err == nil && !cur.Deleted
	switch {
	case err != nil && !isNotFound(err):
		return false, err
	case err == nil && !p.BypassACL() && !slices.ContainsFunc(cur.WriteGroups, func(g string) bool { return slices.Contains(p.Groups, g) }):
		// The document's own write groups refuse the principal: decided before
		// comparing hashes, so skipped and conflict counts reveal nothing.
		return forbidden()
	case live && cur.ContentHash == hash || !live && hash == "":
		rep.Skipped++
		return false, nil
	case live && !opt.Force && cur.ContentHash != r.ParentHash && !slices.Contains(r.Ancestors, cur.ContentHash):
		rep.Conflicts = append(rep.Conflicts, ref.Path)
		return false, nil
	case opt.DryRun:
		rep.Applied++
		return true, nil
	}
	ok, err := write()
	switch {
	case errors.Is(err, rag.ErrForbidden) || isNotFound(err): // stamped write groups refuse the principal
		return forbidden()
	case err != nil:
		return false, err
	case !ok:
		rep.Skipped++
		return false, nil
	}
	rep.Applied++
	return true, nil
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

// applyLinks makes the outgoing links of each linkable document equal to its
// links record (a path without one is left alone), as the applying principal:
// write on the document, read on a target. Only links to targets in this
// stream's collection whose target path has a document or tombstone record in
// this stream (carried) are removed; any other target may have been invisible
// to the sender, so sync only adds such links. An invalid entry or a missing or unreadable
// target is skipped, a refusal reported forbidden. Without write it only
// counts, treating the linkable documents as present.
func (e *Engine) applyLinks(ctx context.Context, p rag.Principal, rep *rag.ApplyReport, collection string,
	linkable, carried map[string]bool, recs map[string][]sync.LinkRef, write bool) error {
	sys := system(p.TenantID)
	type key struct {
		to  rag.DocRef
		rel rag.Relation
	}
	for _, path := range slices.Sorted(maps.Keys(recs)) {
		if !linkable[path] {
			continue
		}
		from := rag.DocRef{Collection: collection, Path: path}
		cur := map[key]bool{}
		if doc, err := e.st.GetDocument(ctx, sys, from); err == nil {
			have, err := e.st.Edges(ctx, sys, []rag.DocumentID{doc.ID})
			if err != nil {
				return err
			}
			for _, ed := range have {
				if ed.FromID == doc.ID {
					cur[key{ed.To, ed.Relation}] = true
				}
			}
		} else if !isNotFound(err) {
			return err
		}
		// change counts one link change into rep and, with write, runs it.
		change := func(to rag.DocRef, run func() error) error {
			err := e.readable(ctx, p, to)
			if !write && isNotFound(err) && to.Collection == collection && linkable[to.Path] {
				err = nil // the real run creates it before the links apply
			}
			if err == nil && write {
				err = run()
			}
			switch {
			case errors.Is(err, rag.ErrForbidden):
				if !slices.Contains(rep.Forbidden, path) {
					rep.Forbidden = append(rep.Forbidden, path)
				}
			case isNotFound(err):
				rep.Skipped++
			case err != nil:
				return err
			default:
				rep.Applied++
			}
			return nil
		}
		want := map[key]bool{}
		for _, l := range recs[path] {
			k := key{rag.DocRef{Collection: l.Collection, Path: l.Path}, rag.Relation(l.Relation)}
			if want[k] {
				continue
			}
			want[k] = true
			if cur[k] {
				continue
			}
			if !k.rel.Valid() || k.to.Collection == "" || k.to.Path == "" || k.to == from ||
				l.Origin != store.OriginManual && l.Origin != store.OriginIngest {
				rep.Skipped++
				continue
			}
			if err := change(k.to, func() error {
				return e.link(ctx, p, rag.Link{From: from, To: k.to, Relation: k.rel, Origin: l.Origin})
			}); err != nil {
				return err
			}
		}
		for k := range cur {
			if want[k] || k.to.Collection != collection || !carried[k.to.Path] {
				continue
			}
			if err := change(k.to, func() error { _, err := e.Unlink(ctx, p, from, k.to, k.rel); return err }); err != nil {
				return err
			}
		}
	}
	return nil
}

// readable is rag.ErrNotFound unless ref is live and p may read it.
func (e *Engine) readable(ctx context.Context, p rag.Principal, ref rag.DocRef) error {
	doc, err := e.st.GetDocument(ctx, p, ref)
	if err == nil && doc.Deleted {
		return rag.ErrNotFound
	}
	return err
}
