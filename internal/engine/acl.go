// Package engine is the local rag.Service implementation: it wires the store,
// embedders, access rules and the queue. It is the only importer of store.
package engine

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/szymonrychu/any-rag/internal/access"
	"github.com/szymonrychu/any-rag/internal/queue"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
)

type restampPayload struct {
	Hash string `json:"hash"`
}

// EnqueueRestamp is the startup check of plan 2.6: when a document of p's
// tenant carries a rules hash other than rules.Hash(), it enqueues one
// restamp_acl job (dedup key: the hash, so restarts coalesce) and reports
// true. Until the job runs, the old stamps apply.
func EnqueueRestamp(ctx context.Context, st store.Store, rules *access.Rules, p rag.Principal) (rag.JobID, bool, error) {
	stale, err := st.StaleACL(ctx, p, rules.Hash())
	if err != nil || !stale {
		return "", false, err
	}
	payload, err := json.Marshal(restampPayload{Hash: rules.Hash()})
	if err != nil {
		return "", false, err
	}
	id, err := st.EnqueueJob(ctx, p, queue.Enqueue{Kind: rag.JobRestampACL, Payload: payload, DedupKey: rules.Hash()})
	return id, err == nil, err
}

// RestampHandler runs restamp_acl jobs: it rewrites the groups of the tenant's
// stale documents from rules. A job queued for another rules hash (an older
// config) completes as a no-op: the current config enqueues its own.
func RestampHandler(st store.Store, rules *access.Rules) queue.Handler {
	return func(ctx context.Context, j queue.Claimed) error {
		var pl restampPayload
		if err := json.Unmarshal(j.Payload, &pl); err != nil {
			return queue.Permanent(fmt.Errorf("restamp_acl payload: %w", err))
		}
		if pl.Hash != rules.Hash() {
			return nil
		}
		system := rag.Principal{Subject: "system", TenantID: j.TenantID, Admin: true}
		_, err := st.RestampACL(ctx, system, pl.Hash, func(ref rag.DocRef) access.Stamp {
			s, _ := rules.Match(ref)
			return s
		})
		return err
	}
}
