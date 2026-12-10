package engine_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/engine"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
	"github.com/szymonrychu/any-rag/internal/sync"
)

// exportAll reads the whole change feed of docs.
func exportAll(t *testing.T, e *engine.Engine) []byte {
	t.Helper()
	rc, err := e.Changes(context.Background(), e.LocalPrincipal(), rag.ChangesRequest{Collection: "docs"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(rc)
	if err != nil || rc.Close() != nil {
		t.Fatal(err)
	}
	return b
}

// TestExportImportRoundTrip moves a collection between two databases of every
// driver pair: documents arrive searchable and a tombstone does not resurrect;
// vectors travel when the embedding space matches and are recomputed when it
// does not.
func TestExportImportRoundTrip(t *testing.T) {
	dbs := databases(t)
	pairs := []struct{ from, to string }{{"sqlite", "sqlite"}, {"postgres", "sqlite"}, {"sqlite", "postgres"}}
	for _, pair := range pairs {
		for _, tc := range []struct {
			name, toModel string
			reembeds      bool
		}{{"same space", "a", false}, {"mismatched space", "b", true}} {
			t.Run(pair.from+" to "+pair.to+" "+tc.name, func(t *testing.T) {
				ctx := context.Background()
				var embeddedSrc, embeddedDst atomic.Int64
				src := open(t, stubConfig(dbs[pair.from](t), "a"), &embeddedSrc)
				sp := src.LocalPrincipal()
				files := append([]rag.IngestFile{{Path: "gone.md", Content: []byte("# Gone\n\nTemporary note.\n")}}, corpus...)
				if _, err := src.Ingest(ctx, sp, rag.IngestRequest{Collection: "docs", Files: files, Wait: true}); err != nil {
					t.Fatal(err)
				}
				if err := src.DeleteDocument(ctx, sp, rag.DocRef{Collection: "docs", Path: "gone.md"}); err != nil {
					t.Fatal(err)
				}

				dst := open(t, stubConfig(dbs[pair.to](t), tc.toModel), &embeddedDst)
				dp := dst.LocalPrincipal()
				rep, err := dst.Apply(ctx, dp, io.NopCloser(bytes.NewReader(exportAll(t, src))), rag.ApplyOptions{Collection: "docs", Wait: true})
				if err != nil || rep.Applied != 2 || rep.Skipped != 1 {
					t.Fatalf("Apply = %+v, %v; want 2 applied (documents) and 1 skipped (tombstone of an unknown document)", rep, err)
				}
				for _, mode := range []rag.SearchMethod{rag.SearchLexical, rag.SearchVector} {
					hits, err := dst.Search(ctx, dp, rag.SearchRequest{Query: "postman bark", Methods: []rag.SearchMethod{mode}})
					if err != nil || len(hits) == 0 || hits[0].Path != "dogs.md" {
						t.Fatalf("%s search after import = %+v, %v; want dogs.md first", mode, hits, err)
					}
				}
				want, _ := src.GetDocument(ctx, sp, rag.DocRef{Collection: "docs", Path: "cats.md"}, rag.GetOptions{})
				got, err := dst.GetDocument(ctx, dp, rag.DocRef{Collection: "docs", Path: "cats.md"}, rag.GetOptions{})
				if err != nil || got.ContentHash != want.ContentHash || got.Status != rag.DocReady {
					t.Fatalf("imported cats.md = %+v, %v; want ready with hash %s", got, err, want.ContentHash)
				}
				if _, err := dst.GetDocument(ctx, dp, rag.DocRef{Collection: "docs", Path: "gone.md"}, rag.GetOptions{}); !errors.Is(err, rag.ErrNotFound) {
					t.Fatalf("tombstoned gone.md arrived: %v", err)
				}
				if reembedded := embeddedDst.Load() > 0; reembedded != tc.reembeds {
					t.Fatalf("destination embedded %d texts, want re-embedding = %v", embeddedDst.Load(), tc.reembeds)
				}
			})
		}
	}
}

// metaNode is one instance of a meta sync test.
type metaNode struct {
	t *testing.T
	e *engine.Engine
	p rag.Principal
}

var catsRef = rag.DocRef{Collection: "docs", Path: "cats.md"}

// newMetaNodes opens n sqlite instances; the first holds the corpus and every
// other one has pulled it, so the next change is meta-only.
func newMetaNodes(t *testing.T, n int) []*metaNode {
	t.Helper()
	var emb atomic.Int64
	var nodes []*metaNode
	for range n {
		e := open(t, stubConfig(databases(t)["sqlite"](t), "a"), &emb)
		nodes = append(nodes, &metaNode{t: t, e: e, p: e.LocalPrincipal()})
	}
	if _, err := nodes[0].e.Ingest(context.Background(), nodes[0].p, rag.IngestRequest{Collection: "docs", Files: corpus, Wait: true}); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < n; i++ {
		nodes[i].pull(exportAll(t, nodes[i-1].e), false)
	}
	return nodes
}

func (n *metaNode) pull(feed []byte, dry bool) rag.ApplyReport {
	n.t.Helper()
	rep, err := n.e.Apply(context.Background(), n.p, io.NopCloser(bytes.NewReader(feed)), rag.ApplyOptions{Collection: "docs", Wait: true, DryRun: dry})
	if err != nil {
		n.t.Fatal(err)
	}
	return rep
}

func (n *metaNode) setMeta(c rag.MetaChange) {
	n.t.Helper()
	c.Ref = catsRef
	if _, err := n.e.SetMeta(context.Background(), n.p, c); err != nil {
		n.t.Fatal(err)
	}
}

func (n *metaNode) feed() []byte { n.t.Helper(); return exportAll(n.t, n.e) }

func (n *metaNode) wantMeta(m, im map[string]string) {
	n.t.Helper()
	d, err := n.e.GetDocument(context.Background(), n.p, catsRef, rag.GetOptions{})
	if err != nil {
		n.t.Fatal(err)
	}
	if !maps.Equal(d.Meta, m) || !maps.Equal(d.InternalMeta, im) {
		n.t.Fatalf("meta %v internal %v, want %v %v", d.Meta, d.InternalMeta, m, im)
	}
}

// stamped rewrites the meta_updated_at of every record of feed that has one,
// so a test sets the sender's time instead of waiting for the clock.
func stamped(t *testing.T, feed []byte, at time.Time) []byte {
	t.Helper()
	var out bytes.Buffer
	for _, line := range bytes.Split(bytes.TrimSpace(feed), []byte("\n")) {
		var rec map[string]json.RawMessage
		if err := json.Unmarshal(line, &rec); err != nil {
			t.Fatal(err)
		}
		if _, ok := rec["meta_updated_at"]; ok {
			rec["meta_updated_at"], _ = json.Marshal(at.UTC())
		}
		b, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		out.Write(append(b, '\n'))
	}
	return out.Bytes()
}

var (
	longAgo   = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	farFuture = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
)

// metaOnlyFeed is a feed from a sender whose only change since the receiver's
// last pull is meta (the content hash matches).
func metaOnlyFeed(t *testing.T, a *metaNode) []byte {
	t.Helper()
	a.setMeta(rag.MetaChange{Set: map[string]string{"source": "from-a"}})
	a.setMeta(rag.MetaChange{Set: map[string]string{"uid": "1"}, Internal: true})
	return stamped(t, a.feed(), farFuture)
}

// TestSyncMetaInvalidRecordFailsApply: a document record whose meta breaks the
// key or value limits fails the apply with ErrInvalid and writes nothing.
func TestSyncMetaInvalidRecordFailsApply(t *testing.T) {
	for name, meta := range map[string]map[string]string{
		"bad key":    {"Bad Key": "v"},
		"long value": {"source": strings.Repeat("x", rag.MetaMaxValueBytes+1)},
	} {
		t.Run(name, func(t *testing.T) {
			n := newMetaNodes(t, 2)
			var out bytes.Buffer
			for _, line := range bytes.Split(bytes.TrimSpace(metaOnlyFeed(t, n[0])), []byte("\n")) {
				var rec map[string]json.RawMessage
				if err := json.Unmarshal(line, &rec); err != nil {
					t.Fatal(err)
				}
				if _, ok := rec["meta_updated_at"]; ok {
					rec["meta"], _ = json.Marshal(meta)
				}
				b, err := json.Marshal(rec)
				if err != nil {
					t.Fatal(err)
				}
				out.Write(append(b, '\n'))
			}
			_, err := n[1].e.Apply(context.Background(), n[1].p, io.NopCloser(&out), rag.ApplyOptions{Collection: "docs", Wait: true})
			if !errors.Is(err, rag.ErrInvalid) {
				t.Fatalf("err = %v, want ErrInvalid", err)
			}
			n[1].wantMeta(nil, nil)
		})
	}
}

func TestSyncMetaDryRunWritesNothing(t *testing.T) {
	n := newMetaNodes(t, 2)
	rep := n[1].pull(metaOnlyFeed(t, n[0]), true)
	if rep.Applied != 1 || rep.Skipped != 1 {
		t.Fatalf("dry run = %+v, want the meta change counted as 1 applied", rep)
	}
	n[1].wantMeta(nil, nil)
}

func TestSyncMetaOnlyChangeAppliesBothMaps(t *testing.T) {
	n := newMetaNodes(t, 2)
	rep := n[1].pull(metaOnlyFeed(t, n[0]), false)
	if rep.Applied != 1 || rep.Skipped != 1 {
		t.Fatalf("apply = %+v, want 1 applied (meta) and 1 skipped (unchanged content)", rep)
	}
	n[1].wantMeta(map[string]string{"source": "from-a"}, map[string]string{"uid": "1"})
}

func TestSyncMetaReapplyAppliesNothing(t *testing.T) {
	n := newMetaNodes(t, 2)
	feed := metaOnlyFeed(t, n[0])
	n[1].pull(feed, false)
	if rep := n[1].pull(feed, false); rep.Applied != 0 {
		t.Fatalf("re-apply = %+v, want nothing applied", rep)
	}
}

// A sender's meta replaces the receiver's only when its time is newer, and a
// newer one carries an unset.
func TestSyncMetaLastWriterWins(t *testing.T) {
	for _, tc := range []struct {
		name     string
		senderAt time.Time
		unset    bool
		applied  int
		wantMeta map[string]string
	}{
		{"older sender loses", longAgo, false, 0, map[string]string{"source": "from-b"}},
		{"newer sender wins", farFuture, false, 1, map[string]string{"source": "from-a"}},
		{"newer sender's unset travels", farFuture, true, 1, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := newMetaNodes(t, 2)
			a, b := n[0], n[1]
			a.setMeta(rag.MetaChange{Set: map[string]string{"source": "from-a"}})
			if tc.unset {
				a.setMeta(rag.MetaChange{Unset: []string{"source"}})
			}
			b.setMeta(rag.MetaChange{Set: map[string]string{"source": "from-b"}})
			if rep := b.pull(stamped(t, a.feed(), tc.senderAt), false); rep.Applied != tc.applied {
				t.Fatalf("apply = %+v, want %d applied", rep, tc.applied)
			}
			b.wantMeta(tc.wantMeta, nil)
		})
	}
}

// A meta-only change travels A to B to C: B re-exports it with the sender's
// time, so C accepts it.
func TestSyncMetaTravelsAcrossThreeInstances(t *testing.T) {
	n := newMetaNodes(t, 3)
	n[0].setMeta(rag.MetaChange{Set: map[string]string{"source": "from-a"}})
	n[1].pull(n[0].feed(), false)
	n[2].pull(n[1].feed(), false)
	n[2].wantMeta(map[string]string{"source": "from-a"}, nil)
}

// A meta-only change travels through the export and import bundle.
func TestSyncMetaTravelsThroughTheBundle(t *testing.T) {
	ctx := context.Background()
	n := newMetaNodes(t, 2)
	n[0].setMeta(rag.MetaChange{Set: map[string]string{"source": "from-a"}})
	var bundle bytes.Buffer
	if _, err := n[0].e.ExportBundle(ctx, n[0].p, &bundle, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := n[1].e.ImportBundle(ctx, n[1].p, &bundle, rag.ApplyOptions{Wait: true}); err != nil {
		t.Fatal(err)
	}
	n[1].wantMeta(map[string]string{"source": "from-a"}, nil)
}

func TestApplyTombstoneDeletesAndRerunIsIdempotent(t *testing.T) {
	ctx := context.Background()
	var n atomic.Int64
	a := open(t, stubConfig(databases(t)["sqlite"](t), "a"), &n)
	b := open(t, stubConfig(databases(t)["sqlite"](t), "a"), &n)
	ap, bp := a.LocalPrincipal(), b.LocalPrincipal()
	if _, err := a.Ingest(ctx, ap, rag.IngestRequest{Collection: "docs", Files: corpus, Wait: true}); err != nil {
		t.Fatal(err)
	}
	apply := func(feed []byte) rag.ApplyReport {
		t.Helper()
		rep, err := b.Apply(ctx, bp, io.NopCloser(bytes.NewReader(feed)), rag.ApplyOptions{Collection: "docs", Wait: true})
		if err != nil {
			t.Fatal(err)
		}
		return rep
	}
	first := exportAll(t, a)
	apply(first)
	if rep := apply(first); rep.Applied != 0 || rep.Skipped != 2 {
		t.Fatalf("re-applying the same records = %+v, want all skipped", rep)
	}
	if err := a.DeleteDocument(ctx, ap, rag.DocRef{Collection: "docs", Path: "cats.md"}); err != nil {
		t.Fatal(err)
	}
	if rep := apply(exportAll(t, a)); rep.Applied != 1 {
		t.Fatalf("applying the delete = %+v, want 1 applied", rep)
	}
	if d, err := b.GetDocument(ctx, bp, rag.DocRef{Collection: "docs", Path: "cats.md"}, rag.GetOptions{}); err != nil || !d.Deleted {
		t.Fatalf("cats.md after delete = %+v, %v; want a tombstone", d, err)
	}
}

// TestApplyAuthorizesTheDocumentBeforeComparingIt: a principal the rules let
// write but the document's own stamped write groups do not (rules changed, the
// restamp not run yet) gets forbidden for both an identical and a diverged
// record, so skipped and conflict counts never reveal the stored content hash.
func TestApplyAuthorizesTheDocumentBeforeComparingIt(t *testing.T) {
	ctx := context.Background()
	var n atomic.Int64
	cfg := stubConfig(databases(t)["sqlite"](t), "a")
	cfg.Access.Rules[0].Write = []string{"old"}
	first := open(t, cfg, &n)
	if _, err := first.Ingest(ctx, first.LocalPrincipal(), rag.IngestRequest{Collection: "docs", Files: corpus[:1], Wait: true}); err != nil {
		t.Fatal(err)
	}
	_ = first.Close()
	cfg.Access.Rules[0].Write = []string{"w"}
	e := open(t, cfg, &n) // no Drain: the documents keep the "old" write group
	writer := rag.Principal{Subject: "w", TenantID: "default", Groups: []string{"w"}}
	for name, content := range map[string]string{"identical": string(corpus[0].Content), "diverged": "# Cats\n\nSomething else.\n"} {
		t.Run(name, func(t *testing.T) {
			var feed bytes.Buffer
			for _, r := range []sync.Record{{Type: sync.TypeManifest, Format: sync.Format, Collection: "docs"},
				{Type: sync.TypeDocument, Path: "cats.md", ParentHash: "unrelated", Content: content}} {
				if err := sync.Encode(&feed, r); err != nil {
					t.Fatal(err)
				}
			}
			rep, err := e.Apply(ctx, writer, io.NopCloser(&feed), rag.ApplyOptions{Collection: "docs"})
			if err != nil || rep.Applied != 0 || rep.Skipped != 0 || len(rep.Conflicts) != 0 || !slices.Equal(rep.Forbidden, []string{"cats.md"}) {
				t.Fatalf("Apply = %+v, %v; want only cats.md forbidden", rep, err)
			}
		})
	}
}

func TestApplyRejectsRecordsWithoutManifest(t *testing.T) {
	var n atomic.Int64
	e := open(t, stubConfig(databases(t)["sqlite"](t), "a"), &n)
	_, err := e.Apply(context.Background(), e.LocalPrincipal(), io.NopCloser(bytes.NewBufferString("{\"type\":\"document\",\"path\":\"x.md\"}\n")), rag.ApplyOptions{Collection: "docs"})
	if !errors.Is(err, rag.ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
}

// TestApplyTombstoneDeletesDestinationDocument: a tombstone for a document the
// destination holds deletes it there, for every driver pair.
func TestApplyTombstoneDeletesDestinationDocument(t *testing.T) {
	dbs := databases(t)
	for _, pair := range []struct{ from, to string }{{"sqlite", "sqlite"}, {"postgres", "sqlite"}, {"sqlite", "postgres"}} {
		t.Run(pair.from+" to "+pair.to, func(t *testing.T) {
			ctx := context.Background()
			var n atomic.Int64
			src := open(t, stubConfig(dbs[pair.from](t), "a"), &n)
			dst := open(t, stubConfig(dbs[pair.to](t), "a"), &n)
			sp, dp := src.LocalPrincipal(), dst.LocalPrincipal()
			ref := rag.DocRef{Collection: "docs", Path: "cats.md"}
			if _, err := src.Ingest(ctx, sp, rag.IngestRequest{Collection: "docs", Files: corpus, Wait: true}); err != nil {
				t.Fatal(err)
			}
			opt := rag.ApplyOptions{Collection: "docs", Wait: true}
			if _, err := dst.Apply(ctx, dp, io.NopCloser(bytes.NewReader(exportAll(t, src))), opt); err != nil {
				t.Fatal(err)
			}
			if d, err := dst.GetDocument(ctx, dp, ref, rag.GetOptions{}); err != nil || d.Deleted {
				t.Fatalf("cats.md before the tombstone = %+v, %v", d, err)
			}
			if err := src.DeleteDocument(ctx, sp, ref); err != nil {
				t.Fatal(err)
			}
			rep, err := dst.Apply(ctx, dp, io.NopCloser(bytes.NewReader(exportAll(t, src))), opt)
			if err != nil || rep.Applied != 1 {
				t.Fatalf("Apply = %+v, %v; want the tombstone applied", rep, err)
			}
			if d, err := dst.GetDocument(ctx, dp, ref, rag.GetOptions{}); err != nil && !errors.Is(err, rag.ErrNotFound) || err == nil && !d.Deleted {
				t.Fatalf("cats.md on the destination = %+v, %v; want deleted", d, err)
			}
		})
	}
}

// emptyContentStore reports no stored content, as documents ingested before
// the content migration do.
type emptyContentStore struct{ store.Store }

func (emptyContentStore) DocumentContent(context.Context, rag.Principal, rag.DocRef) (string, error) {
	return "", nil
}

func TestExportFailsForLiveDocumentWithoutContent(t *testing.T) {
	ctx := context.Background()
	var n atomic.Int64
	cfg := stubConfig(databases(t)["sqlite"](t), "a")
	e, err := engine.New(ctx, &cfg,
		engine.WithLocalFactory(func(c config.Embedder) (embed.Embedder, error) { return stub{model: c.Model, embedded: &n}, nil }),
		engine.WithStoreWrapper(func(s store.Store) store.Store { return emptyContentStore{s} }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	p := e.LocalPrincipal()
	if _, err := e.Ingest(ctx, p, rag.IngestRequest{Collection: "docs", Files: corpus, Wait: true}); err != nil {
		t.Fatal(err)
	}
	_, err = e.Changes(ctx, p, rag.ChangesRequest{Collection: "docs"})
	if err == nil || !strings.Contains(err.Error(), "docs/cats.md") || !strings.Contains(err.Error(), "re-ingest") {
		t.Fatalf("Changes = %v; want an error naming the document and telling to re-ingest", err)
	}
}

func TestApplyRejectsLiveDocumentWithEmptyContent(t *testing.T) {
	var n atomic.Int64
	e := open(t, stubConfig(databases(t)["sqlite"](t), "a"), &n)
	feed := "{\"type\":\"manifest\",\"format\":1,\"collection\":\"docs\"}\n{\"type\":\"document\",\"path\":\"x.md\"}\n"
	_, err := e.Apply(context.Background(), e.LocalPrincipal(), io.NopCloser(bytes.NewBufferString(feed)), rag.ApplyOptions{Collection: "docs"})
	if !errors.Is(err, rag.ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
}

func TestImportBundleReturnsReportsAppliedBeforeFailure(t *testing.T) {
	ctx := context.Background()
	var n atomic.Int64
	dbs := databases(t)
	src := open(t, stubConfig(dbs["sqlite"](t), "a"), &n)
	if _, err := src.Ingest(ctx, src.LocalPrincipal(), rag.IngestRequest{Collection: "docs", Files: corpus, Wait: true}); err != nil {
		t.Fatal(err)
	}
	var bundle bytes.Buffer
	if err := writeBundle(&bundle, map[string][]byte{"docs": exportAll(t, src), "zzz": []byte("not json\n")}); err != nil {
		t.Fatal(err)
	}
	dst := open(t, stubConfig(dbs["sqlite"](t), "a"), &n)
	reports, err := dst.ImportBundle(ctx, dst.LocalPrincipal(), &bundle, rag.ApplyOptions{Wait: true})
	if err == nil || reports["docs"].Applied == 0 {
		t.Fatalf("ImportBundle = %+v, %v; want the error and the reports of files applied before it", reports, err)
	}
}

// writeBundle builds a bundle through the production BundleWriter.
func writeBundle(w io.Writer, files map[string][]byte) error {
	bw := sync.NewBundleWriter(w)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := bw.Add(name, int64(len(files[name])), bytes.NewReader(files[name])); err != nil {
			return err
		}
	}
	return bw.Close()
}

// TestTombstoneGCExpiresOlderCursors: the gc_tombstones job (queued at start)
// removes tombstones past sync.tombstone_retention with their feed entries; a
// cursor from before them is then refused (410 over HTTP) while a full read
// from 0 works and no longer carries the tombstone.
func TestTombstoneGCExpiresOlderCursors(t *testing.T) {
	for name, db := range databases(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			var n atomic.Int64
			cfg := stubConfig(db(t), "a")
			cfg.Sync.TombstoneRetention = time.Nanosecond
			e := open(t, cfg, &n)
			p := e.LocalPrincipal()
			if _, err := e.Ingest(ctx, p, rag.IngestRequest{Collection: "docs", Files: corpus, Wait: true}); err != nil {
				t.Fatal(err)
			}
			if err := e.DeleteDocument(ctx, p, rag.DocRef{Collection: "docs", Path: "cats.md"}); err != nil {
				t.Fatal(err)
			}
			if _, err := e.Changes(ctx, p, rag.ChangesRequest{Collection: "docs", After: 1}); err != nil {
				t.Fatalf("cursor before the GC: %v", err)
			}
			again := open(t, cfg, &n) // starting queues the GC job; Drain runs it
			if err := again.Drain(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := again.Changes(ctx, p, rag.ChangesRequest{Collection: "docs", After: 1}); !errors.Is(err, rag.ErrCursorExpired) {
				t.Fatalf("cursor older than the removed tombstone: err = %v, want ErrCursorExpired", err)
			}
			feed := string(exportAll(t, again))
			if strings.Contains(feed, "cats.md") || !strings.Contains(feed, "dogs.md") {
				t.Fatalf("full feed after GC = %s; want dogs.md and no cats.md tombstone", feed)
			}
		})
	}
}

// localRemote serves an engine as a pull source under its local principal.
type localRemote struct{ *engine.Engine }

func (r localRemote) Whoami(ctx context.Context, _ rag.Principal) (rag.Principal, error) {
	return r.Engine.Whoami(ctx, r.LocalPrincipal())
}

func (r localRemote) Changes(ctx context.Context, _ rag.Principal, req rag.ChangesRequest) (io.ReadCloser, error) {
	return r.Engine.Changes(ctx, r.LocalPrincipal(), req)
}

// TestPullFullFailsWhenDocumentsCannotBeRemoved: a full pull that leaves
// local copies it could not delete (forbidden) returns an error naming the
// count; a copy that is already gone (not found) counts as removed.
func TestPullFullFailsWhenDocumentsCannotBeRemoved(t *testing.T) {
	tests := []struct {
		name      string
		deleteErr error
		wantErr   string
		forbidden []string
		kept      bool
	}{
		{"forbidden", rag.ErrForbidden, "1 documents", []string{"cats.md"}, true},
		{"already gone", rag.ErrNotFound, "", nil, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			var n atomic.Int64
			cfg := stubConfig(config.Database{Driver: "sqlite", URL: "file:" + filepath.Join(t.TempDir(), "remote.db")}, "a")
			cfg.Sync.TombstoneRetention = time.Nanosecond
			remote := open(t, cfg, &n)
			rp := remote.LocalPrincipal()
			if _, err := remote.Ingest(ctx, rp, rag.IngestRequest{Collection: "docs", Files: corpus, Wait: true}); err != nil {
				t.Fatal(err)
			}
			hook := &hookStore{}
			local := openHooked(t, stubConfig(config.Database{Driver: "sqlite", URL: "file:" + filepath.Join(t.TempDir(), "local.db")}, "a"), &n, hook)
			req := engine.SyncRequest{Peer: "http://remote.example.com", Collection: "docs"}
			if _, err := local.Pull(ctx, local.LocalPrincipal(), localRemote{remote}, req); err != nil {
				t.Fatal(err)
			}
			if err := remote.DeleteDocument(ctx, rp, rag.DocRef{Collection: "docs", Path: "cats.md"}); err != nil {
				t.Fatal(err)
			}
			if err := open(t, cfg, &n).Drain(ctx); err != nil { // the GC drops the tombstone
				t.Fatal(err)
			}
			hook.deleteErr, req.Full = tc.deleteErr, true
			rep, err := local.Pull(ctx, local.LocalPrincipal(), localRemote{remote}, req)
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("pull --full err = %v, want none", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("pull --full err = %v, want one containing %q", err, tc.wantErr)
			}
			if !slices.Equal(rep.Forbidden, tc.forbidden) {
				t.Fatalf("Forbidden = %v, want %v", rep.Forbidden, tc.forbidden)
			}
			if !slices.Equal(rep.Removed, []string{"cats.md"}) && !tc.kept {
				t.Fatalf("Removed = %v, want [cats.md]", rep.Removed)
			}
			if tc.kept && len(rep.Removed) != 0 {
				t.Fatalf("Removed = %v, want none", rep.Removed)
			}
			if tc.kept && !strings.Contains(string(exportAll(t, local)), "cats.md") {
				t.Fatal("the unremovable local cats.md is gone")
			}
		})
	}
}

// countingRemote counts every call; any call at all is a failure here.
type countingRemote struct {
	rag.Service
	calls atomic.Int64
}

func (r *countingRemote) Whoami(context.Context, rag.Principal) (rag.Principal, error) {
	r.calls.Add(1)
	return rag.Principal{}, errors.New("remote contacted")
}

func (r *countingRemote) Changes(context.Context, rag.Principal, rag.ChangesRequest) (io.ReadCloser, error) {
	r.calls.Add(1)
	return nil, errors.New("remote contacted")
}

// TestPeerSyncOfUnknownLocalCollectionNeverContactsTheRemote: push and pull
// of a collection that does not exist locally fail with ErrNotFound before
// any remote call.
func TestPeerSyncOfUnknownLocalCollectionNeverContactsTheRemote(t *testing.T) {
	for _, dir := range []string{"push", "pull"} {
		t.Run(dir, func(t *testing.T) {
			ctx := context.Background()
			var n atomic.Int64
			local := open(t, stubConfig(config.Database{Driver: "sqlite", URL: "file:" + filepath.Join(t.TempDir(), "local.db")}, "a"), &n)
			remote := &countingRemote{}
			req := engine.SyncRequest{Peer: "http://remote.example.com", Collection: "ghost"}
			sync := local.Push
			if dir == "pull" {
				sync = local.Pull
			}
			if _, err := sync(ctx, local.LocalPrincipal(), remote, req); !errors.Is(err, rag.ErrNotFound) {
				t.Fatalf("err = %v, want ErrNotFound", err)
			}
			if c := remote.calls.Load(); c != 0 {
				t.Fatalf("remote calls = %d, want 0", c)
			}
		})
	}
}

// applyAs applies the whole feed of src to dst as p.
func applyAs(t *testing.T, dst, src *engine.Engine, p rag.Principal, opt rag.ApplyOptions) rag.ApplyReport {
	t.Helper()
	opt.Collection = "docs"
	rep, err := dst.Apply(context.Background(), p, io.NopCloser(bytes.NewReader(exportAll(t, src))), opt)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

var (
	linkA = rag.DocRef{Collection: "docs", Path: "a.md"}
	linkB = rag.DocRef{Collection: "docs", Path: "b.md"}
	linkC = rag.DocRef{Collection: "docs", Path: "c.md"}
	linkX = rag.DocRef{Collection: "other", Path: "x.md"}
)

// linkPeer opens an engine with collections docs and other holding files;
// rules go before the default rule.
func linkPeer(t *testing.T, files map[rag.DocRef]string, rules ...config.AccessRule) (*engine.Engine, rag.Principal) {
	t.Helper()
	cfg := stubConfig(config.Database{Driver: "sqlite", URL: "file:" + filepath.Join(t.TempDir(), "db")}, "a")
	cfg.Access.Rules = append(rules, cfg.Access.Rules...)
	cfg.Collections = append(cfg.Collections, config.Collection{Name: "other", Embedder: "e"})
	var n atomic.Int64
	e := open(t, cfg, &n)
	p := e.LocalPrincipal()
	for ref, content := range files {
		f := []rag.IngestFile{{Path: ref.Path, Content: []byte(content)}}
		if _, err := e.Ingest(context.Background(), p, rag.IngestRequest{Collection: ref.Collection, Files: f, Wait: true}); err != nil {
			t.Fatal(err)
		}
	}
	return e, p
}

// outLinks lists the links from a.md (none when missing) as "relation collection/path origin", sorted.
func outLinks(t *testing.T, e *engine.Engine, p rag.Principal) []string {
	t.Helper()
	ls, err := e.Links(context.Background(), p, linkA)
	if err != nil && !errors.Is(err, rag.ErrNotFound) {
		t.Fatal(err)
	}
	var out []string
	for _, l := range ls {
		if l.From == linkA {
			out = append(out, fmt.Sprintf("%s %s/%s %s", l.Relation, l.To.Collection, l.To.Path, l.Origin))
		}
	}
	slices.Sort(out)
	return out
}

func mustLink(t *testing.T, e *engine.Engine, p rag.Principal, to rag.DocRef) {
	t.Helper()
	if err := e.Link(context.Background(), p, rag.Link{From: linkA, To: to, Relation: rag.RelationRelatesTo}); err != nil {
		t.Fatal(err)
	}
}

const docA, docB = "# A\n\nalpha\n", "# B\n\nbeta\n"

func (r localRemote) Apply(ctx context.Context, _ rag.Principal, recs io.ReadCloser, opt rag.ApplyOptions) (rag.ApplyReport, error) {
	return r.Engine.Apply(ctx, r.LocalPrincipal(), recs, opt)
}

// push pushes docs from src to dst.
func push(t *testing.T, src, dst *engine.Engine) {
	t.Helper()
	req := engine.SyncRequest{Peer: "http://remote.example.com", Collection: "docs"}
	if _, err := src.Push(context.Background(), src.LocalPrincipal(), localRemote{dst}, req); err != nil {
		t.Fatal(err)
	}
}

func TestSyncedLinkKeepsOriginAndUnlinkPropagatesOnPush(t *testing.T) {
	ctx := context.Background()
	src, sp := linkPeer(t, map[rag.DocRef]string{linkB: docB})
	a := rag.IngestFile{Path: linkA.Path, Content: []byte(docA), Links: []rag.Link{{To: linkB, Relation: rag.RelationBuildsOn}}}
	if _, err := src.Ingest(ctx, sp, rag.IngestRequest{Collection: "docs", Files: []rag.IngestFile{a}, Wait: true}); err != nil {
		t.Fatal(err)
	}
	dst, dp := linkPeer(t, nil)
	push(t, src, dst)
	if got := outLinks(t, dst, dp); !slices.Equal(got, []string{"builds_on docs/b.md ingest"}) {
		t.Fatalf("links after push = %q; want the ingest link", got)
	}
	if _, err := src.Unlink(ctx, sp, linkA, linkB, ""); err != nil {
		t.Fatal(err)
	}
	push(t, src, dst)
	if got := outLinks(t, dst, dp); len(got) != 0 {
		t.Fatalf("links after the unlink was pushed = %q; want none", got)
	}
}

// TestImportBundleKeepsCrossCollectionLink: docs is applied before other, so
// the target of docs/a.md -> other/x.md is missing when docs is applied.
func TestImportBundleKeepsCrossCollectionLink(t *testing.T) {
	ctx := context.Background()
	src, sp := linkPeer(t, map[rag.DocRef]string{linkA: docA, linkX: "# X\n"})
	mustLink(t, src, sp, linkX)
	var bundle bytes.Buffer
	if _, err := src.ExportBundle(ctx, sp, &bundle, nil); err != nil {
		t.Fatal(err)
	}
	dst, dp := linkPeer(t, nil)
	if _, err := dst.ImportBundle(ctx, dp, &bundle, rag.ApplyOptions{Wait: true}); err != nil {
		t.Fatal(err)
	}
	if got := outLinks(t, dst, dp); !slices.Equal(got, []string{"relates_to other/x.md manual"}) {
		t.Fatalf("links after import = %q; want a -> other/x.md", got)
	}
}

// TestSyncLeavesLinksOfRefusedDocuments: a document whose record is a
// conflict or forbidden keeps its local links, also against the edge carried
// by the record of its unchanged other endpoint.
func TestSyncLeavesLinksOfRefusedDocuments(t *testing.T) {
	src, sp := linkPeer(t, map[rag.DocRef]string{linkA: docA, linkB: docB})
	mustLink(t, src, sp, linkB)
	for name, tc := range map[string]struct {
		localA string
		as     func(rag.Principal) rag.Principal
		check  func(rag.ApplyReport) bool
	}{
		"conflict": {"# A\n\nlocal edit\n", func(p rag.Principal) rag.Principal { return p }, func(r rag.ApplyReport) bool {
			return slices.Equal(r.Conflicts, []string{"a.md"}) && r.Applied == 0
		}},
		"no write on a": {docA, func(p rag.Principal) rag.Principal {
			return rag.Principal{Subject: "r", TenantID: p.TenantID, Groups: []string{"r"}}
		}, func(r rag.ApplyReport) bool { return slices.Contains(r.Forbidden, "a.md") }},
	} {
		t.Run(name, func(t *testing.T) {
			dst, dp := linkPeer(t, map[rag.DocRef]string{linkA: tc.localA, linkB: docB, linkC: "# C\n"})
			mustLink(t, dst, dp, linkC)
			if rep := applyAs(t, dst, src, tc.as(dp), rag.ApplyOptions{}); !tc.check(rep) {
				t.Fatalf("report = %+v", rep)
			}
			if got := outLinks(t, dst, dp); !slices.Equal(got, []string{"relates_to docs/c.md manual"}) {
				t.Fatalf("links = %q; want only the local link", got)
			}
		})
	}
}

// TestSyncKeepsTheNewerUnlink: X unlinks a -> b after Y received it; Y still
// has the older live edge and pushes an unrelated edit of a.md; X keeps the
// edge unlinked.
func TestSyncKeepsTheNewerUnlink(t *testing.T) {
	ctx := context.Background()
	x, xp := linkPeer(t, map[rag.DocRef]string{linkA: docA, linkB: docB})
	mustLink(t, x, xp, linkB)
	y, yp := linkPeer(t, nil)
	push(t, x, y)
	if _, err := x.Unlink(ctx, xp, linkA, linkB, ""); err != nil {
		t.Fatal(err)
	}
	edit := []rag.IngestFile{{Path: linkA.Path, Content: []byte(docA + "\nmore\n")}}
	if _, err := y.Ingest(ctx, yp, rag.IngestRequest{Collection: "docs", Files: edit, Wait: true}); err != nil {
		t.Fatal(err)
	}
	push(t, y, x)
	if got := outLinks(t, x, xp); len(got) != 0 {
		t.Fatalf("links on x = %q; want the unlink kept", got)
	}
}

// TestSyncSendsNoEdgeToAnUnreadableEndpoint: the sender may read a.md but
// not other/x.md, so a -> x is not in the stream and the receiver, which has
// both documents, counts and links nothing for it.
func TestSyncSendsNoEdgeToAnUnreadableEndpoint(t *testing.T) {
	ctx := context.Background()
	hidden := config.AccessRule{Collection: "other", Path: "**", Read: []string{"s"}, Write: []string{"w"}}
	src, sp := linkPeer(t, map[rag.DocRef]string{linkA: docA, linkX: "# X\n"}, hidden)
	mustLink(t, src, sp, linkX)
	rc, err := src.Changes(ctx, rag.Principal{Subject: "r", TenantID: sp.TenantID, Groups: []string{"r"}}, rag.ChangesRequest{Collection: "docs"})
	if err != nil {
		t.Fatal(err)
	}
	dst, dp := linkPeer(t, map[rag.DocRef]string{linkA: docA, linkX: "# X\n"})
	rep, err := dst.Apply(ctx, dp, rc, rag.ApplyOptions{Collection: "docs"})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Applied != 0 || rep.Skipped != 1 {
		t.Fatalf("report = %+v; want only the unchanged a.md skipped", rep)
	}
	if got := outLinks(t, dst, dp); len(got) != 0 {
		t.Fatalf("links = %q; want none", got)
	}
}

// TestSyncSkipsLinkEntriesNotTouchingTheirRecord: a links record of c.md
// cannot carry a -> b.
func TestSyncSkipsLinkEntriesNotTouchingTheirRecord(t *testing.T) {
	src, _ := linkPeer(t, map[rag.DocRef]string{linkC: "# C\n"})
	feed := bytes.NewBuffer(exportAll(t, src))
	forged := sync.Record{Type: sync.TypeLinks, Path: linkC.Path, Links: []sync.LinkRef{
		{From: linkA, To: linkB, Relation: string(rag.RelationRelatesTo), Origin: store.OriginManual, UpdatedAt: time.Now()}}}
	if err := sync.Encode(feed, forged); err != nil {
		t.Fatal(err)
	}
	dst, dp := linkPeer(t, map[rag.DocRef]string{linkA: docA, linkB: docB})
	if _, err := dst.Apply(context.Background(), dp, io.NopCloser(feed), rag.ApplyOptions{Collection: "docs"}); err != nil {
		t.Fatal(err)
	}
	if got := outLinks(t, dst, dp); len(got) != 0 {
		t.Fatalf("links = %q; want none", got)
	}
}

func TestSyncLinksDryRunCountsLikeTheRealRun(t *testing.T) {
	src, sp := linkPeer(t, map[rag.DocRef]string{linkA: docA, linkB: docB})
	mustLink(t, src, sp, linkB)
	for name, local := range map[string]map[rag.DocRef]string{
		"new documents":    nil,
		"link-only change": {linkA: docA, linkB: docB, linkC: "# C\n"},
	} {
		t.Run(name, func(t *testing.T) {
			dst, dp := linkPeer(t, local)
			if local != nil {
				mustLink(t, dst, dp, linkC)
			}
			before := outLinks(t, dst, dp)
			dry := applyAs(t, dst, src, dp, rag.ApplyOptions{DryRun: true})
			if got := outLinks(t, dst, dp); !slices.Equal(got, before) {
				t.Fatalf("dry run changed links to %q", got)
			}
			if wet := applyAs(t, dst, src, dp, rag.ApplyOptions{}); !reflect.DeepEqual(dry, wet) || wet.Applied < 1 {
				t.Fatalf("dry run %+v; real run %+v", dry, wet)
			}
			want := []string{"relates_to docs/b.md manual"}
			if local != nil {
				want = append(want, "relates_to docs/c.md manual") // sync only changes the edges it carries
			}
			if got := outLinks(t, dst, dp); !slices.Equal(got, want) {
				t.Fatalf("links after the real run = %q; want %q", got, want)
			}
		})
	}
}

// TestSyncRelayKeepsTheSenderTime: A unlinks a -> b, C relinks it later and B
// receives A's state only after that; B must store A's time, not its own, so
// C's newer link wins everywhere once all have synced.
func TestSyncRelayKeepsTheSenderTime(t *testing.T) {
	ctx := context.Background()
	a, ap := linkPeer(t, map[rag.DocRef]string{linkA: docA, linkB: docB})
	mustLink(t, a, ap, linkB)
	b, bp := linkPeer(t, nil)
	c, cp := linkPeer(t, nil)
	applyAs(t, b, a, bp, rag.ApplyOptions{})
	applyAs(t, c, a, cp, rag.ApplyOptions{})
	tick := func() { time.Sleep(5 * time.Millisecond) }
	tick()
	if _, err := a.Unlink(ctx, ap, linkA, linkB, ""); err != nil {
		t.Fatal(err)
	}
	applyAs(t, c, a, cp, rag.ApplyOptions{})
	tick()
	mustLink(t, c, cp, linkB)
	tick()
	applyAs(t, b, a, bp, rag.ApplyOptions{}) // late delivery of A's unlink
	tick()
	for _, hop := range []struct {
		dst, src *engine.Engine
		p        rag.Principal
	}{{b, c, bp}, {c, b, cp}, {a, b, ap}, {a, c, ap}, {b, a, bp}, {c, a, cp}} {
		applyAs(t, hop.dst, hop.src, hop.p, rag.ApplyOptions{})
	}
	for name, peer := range map[string]struct {
		e *engine.Engine
		p rag.Principal
	}{"a": {a, ap}, "b": {b, bp}, "c": {c, cp}} {
		if got := outLinks(t, peer.e, peer.p); !slices.Equal(got, []string{"relates_to docs/b.md manual"}) {
			t.Errorf("links on %s = %q; want C's newer link", name, got)
		}
	}
}
