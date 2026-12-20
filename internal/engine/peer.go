package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/szymonrychu/any-rag/internal/queue"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/sync"
)

// SyncRequest is one push or pull of a collection with a remote instance.
type SyncRequest struct {
	// Peer is the remote's URL; with the tenant the remote maps the
	// credentials to, it keys the cursors kept in sync_peers.
	Peer       string
	Collection string
	// Force (push) overwrites documents that diverged on the remote; Skip
	// moves the cursor past conflicting and forbidden documents instead of
	// stopping before them; DryRun reports without writing or moving the
	// cursor; Full reads the feed from its start (after a 410).
	Force, Skip, DryRun, Full bool
}

// syncPage is how many feed entries one apply carries, so a request stays
// well under the server's upload limit for ordinary documents.
const syncPage = 100

// Push sends the collection's local changes since the push cursor to remote.
func (e *Engine) Push(ctx context.Context, p rag.Principal, remote rag.Service, req SyncRequest) (rag.ApplyReport, error) {
	return e.syncPeer(ctx, p, remote, req, true)
}

// Pull applies the remote's changes since the pull cursor here; the remote
// wins (last writer), and only what its credentials may read arrives.
func (e *Engine) Pull(ctx context.Context, p rag.Principal, remote rag.Service, req SyncRequest) (rag.ApplyReport, error) {
	return e.syncPeer(ctx, p, remote, req, false)
}

func (e *Engine) syncPeer(ctx context.Context, p rag.Principal, remote rag.Service, req SyncRequest, push bool) (total rag.ApplyReport, err error) {
	if _, ok, err := e.collection(ctx, p, req.Collection); err != nil {
		return total, err
	} else if !ok {
		return total, fmt.Errorf("collection %q: %w", req.Collection, rag.ErrNotFound)
	}
	// The remote derives the tenant from the credentials, so two tenants of
	// one remote are two peers with their own cursors.
	who, err := remote.Whoami(ctx, rag.Principal{})
	if err != nil {
		return total, err
	}
	peer := strings.TrimRight(req.Peer, "/") + "#" + string(who.TenantID)
	pull, pushed, err := e.st.SyncCursors(ctx, p, peer, req.Collection)
	if err != nil {
		return total, err
	}
	// Pulled documents record their source: the peer and the remote subject,
	// whose read access decided what the feed carried.
	source, seen := peer+"#"+who.Subject, map[string]bool{}
	cursor, from, fromP := &pull, rag.Service(remote), rag.Principal{}
	opt := rag.ApplyOptions{Collection: req.Collection, DryRun: req.DryRun, Force: true, Wait: true}
	apply := func(rc io.ReadCloser) (rag.ApplyReport, error) { return e.apply(ctx, p, rc, opt, source, seen) }
	if push {
		cursor, from, fromP = &pushed, e, p
		opt.Force, opt.Wait = req.Force, false
		apply = func(rc io.ReadCloser) (rag.ApplyReport, error) { return remote.Apply(ctx, rag.Principal{}, rc, opt) }
	}
	after := *cursor
	if req.Full {
		after = 0
	}
	for {
		rc, err := from.Changes(ctx, fromP, rag.ChangesRequest{Collection: req.Collection, After: after, Limit: syncPage, Full: req.Full})
		if errors.Is(err, rag.ErrCursorExpired) {
			if push {
				return total, fmt.Errorf("%w: deletes collected here cannot be sent; push --full re-sends every document, delete the removed ones on the remote by hand", err)
			}
			return total, fmt.Errorf("%w: deletes may have been missed; pull --full re-reads the feed and removes the local copies of documents pulled from this remote that it no longer sends", err)
		}
		if err != nil {
			return total, err
		}
		capped := struct {
			io.Reader
			io.Closer
		}{sync.Capped(rc, sync.MaxTotalBytes), rc}
		rep, err := apply(capped)
		total.Applied, total.Skipped, total.Reembed = total.Applied+rep.Applied, total.Skipped+rep.Skipped, total.Reembed+rep.Reembed
		total.Conflicts, total.Forbidden = append(total.Conflicts, rep.Conflicts...), append(total.Forbidden, rep.Forbidden...)
		if err != nil {
			return total, err
		}
		if n := len(rep.Conflicts) + len(rep.Forbidden); n > 0 && !req.Skip && !req.DryRun {
			return total, fmt.Errorf("%d documents conflict or may not be written: --force overwrites conflicts, --skip leaves them; the cursor stays before them", n)
		}
		if rep.Cursor <= after {
			total.Cursor = after
			if req.Full && !push {
				err = e.removeUnsent(ctx, p, req, source, seen, &total)
			}
			return total, err
		}
		after = rep.Cursor
		if !req.DryRun {
			*cursor = after
			if err := e.st.SetSyncCursors(ctx, p, peer, req.Collection, pull, pushed); err != nil {
				return total, err
			}
		}
	}
}

// removeUnsent deletes, after a full pull, the live documents an earlier pull
// from source wrote that the full feed no longer carries: their tombstones
// were collected on the remote. Local writes and other peers' documents have
// another source and stay.
func (e *Engine) removeUnsent(ctx context.Context, p rag.Principal, req SyncRequest, source string, seen map[string]bool, total *rag.ApplyReport) error {
	paths, err := e.st.SyncedPaths(ctx, p, req.Collection, source)
	if err != nil {
		return err
	}
	kept := 0
	for _, path := range paths {
		if seen[path] {
			continue
		}
		if !req.DryRun {
			err := e.DeleteDocument(ctx, p, rag.DocRef{Collection: req.Collection, Path: path})
			if errors.Is(err, rag.ErrForbidden) {
				total.Forbidden = append(total.Forbidden, path)
				kept++
				continue
			}
			// Not found: already removed.
			if err != nil && !isNotFound(err) {
				return err
			}
		}
		total.Removed = append(total.Removed, path)
	}
	if kept > 0 {
		return fmt.Errorf("%d documents the remote no longer carries could not be removed (forbidden): the local copies stay", kept)
	}
	return nil
}

// gcEvery is how often service mode queues the tombstone GC.
const gcEvery = time.Hour

// restampEvery is how often service mode re-checks for stale ACL stamps.
const restampEvery = time.Minute

// enqueueGC queues one gc_tombstones job (deduplicated).
func (e *Engine) enqueueGC(ctx context.Context) error {
	_, err := e.st.EnqueueJob(ctx, system(e.principal.TenantID), queue.Enqueue{Kind: rag.JobGCTombstones, Payload: json.RawMessage(`{}`), DedupKey: "gc"})
	return err
}

// gcHandler removes, in every tenant, tombstones older than sync.tombstone_retention.
func (e *Engine) gcHandler(ctx context.Context, _ queue.Claimed) error {
	_, err := e.st.GCTombstones(ctx, time.Now().Add(-e.retention))
	return err
}
