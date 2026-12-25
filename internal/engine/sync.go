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
		FrontMatter: doc.FrontMatter, Content: content, ReadGroups: doc.ReadGroups, WriteGroups: doc.WriteGroups,
		Meta: doc.Meta, InternalMeta: doc.InternalMeta}
	if !doc.MetaUpdatedAt.IsZero() {
		rec.MetaUpdatedAt = &doc.MetaUpdatedAt
	}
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

// writeLinks writes every edge touching the document, both directions and
// unlinked ones included, whose endpoints p may both read (empty when none):
// the record of either endpoint can then carry a link or its removal.
func (e *Engine) writeLinks(ctx context.Context, p rag.Principal, w io.Writer, ref rag.DocRef, id rag.DocumentID) error {
	edges, err := e.st.SyncEdges(ctx, p, id)
	if err != nil {
		return err
	}
	rec := sync.Record{Type: sync.TypeLinks, Path: ref.Path}
	for _, ed := range edges {
		rec.Links = append(rec.Links, sync.LinkRef{From: ed.From, To: ed.To, Relation: string(ed.Relation), Origin: ed.Origin, Deleted: ed.Deleted, UpdatedAt: ed.UpdatedAt})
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
			Window: em.Window, Vector: sync.EncodeVector(em.Vector), StartByte: em.Start, EndByte: em.End}); err != nil {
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
	refused := map[string]bool{}         // paths whose document record was a conflict or forbidden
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
			linkable[r.Path] = rep.Applied+rep.Skipped > before
			refused[r.Path] = !linkable[r.Path]
			if err == nil && linkable[r.Path] {
				err = e.applyMeta(ctx, p, &rep, ref, r, ok, !opt.DryRun)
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
			batch = append(batch, store.Embedding{ChunkHash: r.ChunkHash, Window: r.Window, Vector: v, Start: r.StartByte, End: r.EndByte})
		}
	}
	if err := flush(); err != nil {
		return rep, err
	}
	if err := e.applyLinks(ctx, p, &rep, name, linkable, refused, links, !opt.DryRun); err != nil {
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
	if _, err := e.rules.For(p.TenantID).AuthorizeWrite(p, ref); errors.Is(err, rag.ErrForbidden) {
		return forbidden()
	} else if err != nil {
		return false, err
	}
	cur, err := e.st.GetDocument(ctx, system(p.TenantID), ref)
	live := err == nil && !cur.Deleted
	switch {
	case err != nil && !isNotFound(err):
		return false, err
	case err == nil && !mayWrite(p, cur):
		// The document's own write groups refuse the principal: decided before
		// comparing hashes, so skipped and conflict counts reveal nothing.
		return forbidden()
	case live && cur.ContentHash == hash && cur.Status != rag.DocFailed || !live && hash == "":
		rep.Skipped++
		return false, nil
	case live && !opt.Force && cur.ContentHash != hash && cur.ContentHash != r.ParentHash && !slices.Contains(r.Ancestors, cur.ContentHash):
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

// applyMeta replaces the document's meta and internal_meta with the record's
// when the record's meta_updated_at is newer than the local one, whether or not
// the content changed (a meta-only change arrives as a content-hash match). A
// document whose content was skipped but whose meta changed counts as applied.
// Without write nothing is written; a document the stream would create is not
// here yet and is left alone.
func (e *Engine) applyMeta(ctx context.Context, p rag.Principal, rep *rag.ApplyReport, ref rag.DocRef, r sync.Record, contentApplied, write bool) error {
	if r.MetaUpdatedAt == nil {
		return nil
	}
	changed, err := e.st.ApplyMeta(ctx, p, store.MetaApply{Ref: ref, Meta: r.Meta, InternalMeta: r.InternalMeta, At: *r.MetaUpdatedAt}, !write)
	switch {
	case errors.Is(err, rag.ErrForbidden) || isNotFound(err): // checked by applyRecord, or not created yet (dry run)
		return nil
	case errors.Is(err, rag.ErrInvalid):
		return invalidf("document record %q: %v", r.Path, err)
	case err != nil:
		return err
	}
	if changed && !contentApplied {
		rep.Skipped--
		rep.Applied++
	}
	return nil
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

// mayWrite reports whether the document's own write groups admit p.
func mayWrite(p rag.Principal, doc rag.Document) bool {
	return p.BypassACL() || slices.ContainsFunc(doc.WriteGroups, func(g string) bool { return slices.Contains(p.Groups, g) })
}

type edgeKey struct {
	from, to rag.DocRef
	rel      rag.Relation
}

// applyLinks applies the edges carried by the links records of the linkable
// documents, as the applying principal, with the sender's state and time: the
// store writes an entry only when it is newer than the edge here (last writer
// wins, deleted wins a tie; see store.Graph.ApplyEdge), so the order of the
// entries does not matter. An edge is left alone, uncounted, when an
// endpoint's document record in this stream was refused (conflict or
// forbidden), and unless both endpoints are live and readable here and p may
// write the source: the record of its other endpoint, in a later page or
// collection, carries the same edge. Applied counts the edges changed, Skipped
// the invalid entries, including one not touching its record's own document.
// Without write nothing is written, and an edge to a document the stream
// creates counts as changed.
func (e *Engine) applyLinks(ctx context.Context, p rag.Principal, rep *rag.ApplyReport, collection string,
	linkable, refused map[string]bool, recs map[string][]sync.LinkRef, write bool) error {
	isRefused := func(ref rag.DocRef) bool { return ref.Collection == collection && refused[ref.Path] }
	want := map[edgeKey][]sync.LinkRef{}
	var order []edgeKey
	for _, path := range slices.Sorted(maps.Keys(recs)) {
		if !linkable[path] {
			continue
		}
		own := rag.DocRef{Collection: collection, Path: path}
		for _, l := range recs[path] {
			k := edgeKey{l.From, l.To, rag.Relation(l.Relation)}
			if !k.rel.Valid() || k.from.Collection == "" || k.from.Path == "" || k.to.Collection == "" || k.to.Path == "" ||
				k.from == k.to || k.from != own && k.to != own || l.Origin != store.OriginManual && l.Origin != store.OriginIngest {
				rep.Skipped++
				continue
			}
			if isRefused(k.from) || isRefused(k.to) {
				continue
			}
			if want[k] == nil {
				order = append(order, k)
			}
			want[k] = append(want[k], l)
		}
	}
	// present: the document is live and readable here (on a dry run, also
	// when the stream creates it); its id is empty when it is not yet here.
	present := func(ref rag.DocRef) (rag.Document, bool, error) {
		doc, err := e.st.GetDocument(ctx, p, ref)
		switch {
		case err == nil && !doc.Deleted:
			return doc, true, nil
		case err != nil && !isNotFound(err):
			return doc, false, err
		}
		return rag.Document{}, !write && ref.Collection == collection && linkable[ref.Path], nil
	}
	for _, k := range order {
		from, ok, err := present(k.from)
		if err != nil {
			return err
		}
		if !ok || from.ID != "" && !mayWrite(p, from) {
			continue
		}
		if _, err := e.rules.For(p.TenantID).AuthorizeWrite(p, k.from); errors.Is(err, rag.ErrForbidden) {
			continue
		} else if err != nil {
			return err
		}
		to, ok, err := present(k.to)
		if err != nil {
			return err
		} else if !ok {
			continue
		}
		changed := from.ID == "" || to.ID == "" // a dry run of documents the stream creates
		for _, l := range want[k] {
			if changed && !write {
				break
			}
			ed := store.Edge{From: k.from, To: k.to, Relation: k.rel, Origin: l.Origin, UpdatedAt: l.UpdatedAt, Deleted: l.Deleted}
			c, err := e.st.ApplyEdge(ctx, p, ed, !write)
			switch {
			case errors.Is(err, rag.ErrForbidden) || isNotFound(err): // changed since the checks above
				continue
			case err != nil:
				return err
			}
			changed = changed || c
		}
		if changed {
			rep.Applied++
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
