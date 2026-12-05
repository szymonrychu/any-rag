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
	cursor, from, to, fromP, toP := &pull, rag.Service(remote), rag.Service(e), rag.Principal{}, p
	opt := rag.ApplyOptions{Collection: req.Collection, DryRun: req.DryRun, Force: true, Wait: true}
	if push {
		cursor, from, to, fromP, toP = &pushed, e, remote, p, rag.Principal{}
		opt.Force, opt.Wait = req.Force, false
	}
	after := *cursor
	if req.Full {
		after = 0
	}
	for {
		rc, err := from.Changes(ctx, fromP, rag.ChangesRequest{Collection: req.Collection, After: after, Limit: syncPage})
		if errors.Is(err, rag.ErrCursorExpired) {
			return total, fmt.Errorf("%w: deletes may have been missed, run again with --full", err)
		}
		if err != nil {
			return total, err
		}
		capped := struct {
			io.Reader
			io.Closer
		}{sync.Capped(rc, sync.MaxTotalBytes), rc}
		rep, err := to.Apply(ctx, toP, capped, opt)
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
			return total, nil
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

// gcEvery is how often service mode queues the tombstone GC.
const gcEvery = time.Hour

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
