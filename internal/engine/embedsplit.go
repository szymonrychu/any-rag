package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/queue"
	"github.com/szymonrychu/any-rag/internal/rag"
)

const (
	// maxProbes bounds how long a job waits for a failing embedder before it
	// retries later: with queue.Backoff about two minutes of waiting.
	maxProbes    = 8
	probeTimeout = 30 * time.Second
)

// suspectError is an embedder failure that what was sent may have caused.
type suspectError struct{ error }

func (e suspectError) Unwrap() error { return e.error }

// embedSplit embeds chunks, and halves them down to one when the request may
// have broken the embedder. Before each split it waits for the embedder to
// answer a small probe, so an outage fails the job (to be retried) and no
// chunk. A chunk failing twice with an answering embedder marks its documents
// failed; bad is the permanent error of the last such chunk.
func (e *Engine) embedSplit(ctx context.Context, p rag.Principal, emb embed.Embedder, col rag.Collection, chunks []rag.Chunk) (bad, err error) {
	err = e.embed(ctx, p, emb, col.SpaceID, chunks)
	if !suspect(ctx, err) {
		return nil, err
	}
	if e.awaitEmbedder(ctx, emb) != nil {
		return nil, err
	}
	if len(chunks) == 1 {
		// Once more: the first failure may have been a passing one.
		if err = e.embed(ctx, p, emb, col.SpaceID, chunks); !suspect(ctx, err) || e.awaitEmbedder(ctx, emb) != nil {
			return nil, err
		}
		slog.Warn("chunk failed to embed", "tenant", p.TenantID, "collection", col.Name, "chunk_hash", chunks[0].ChunkHash, "error", err)
		bad = queue.Permanent(fmt.Errorf("chunk %s failed to embed: %w", chunks[0].ChunkHash, err))
		return bad, e.st.FailChunk(ctx, p, col.Name, chunks[0].ChunkHash)
	}
	half := len(chunks) / 2
	for _, part := range [][]rag.Chunk{chunks[:half], chunks[half:]} {
		partBad, err := e.embedSplit(ctx, p, emb, col, part)
		if partBad != nil {
			bad = partBad
		}
		if err != nil {
			return bad, err
		}
	}
	return bad, nil
}

func suspect(ctx context.Context, err error) bool {
	return ctx.Err() == nil && errors.As(err, &suspectError{})
}

// awaitEmbedder probes emb with a tiny request, backing off while it fails in
// a way an outage would.
func (e *Engine) awaitEmbedder(ctx context.Context, emb embed.Embedder) error {
	for attempt := 1; ; attempt++ {
		pctx, cancel := context.WithTimeout(ctx, probeTimeout)
		_, err := emb.EmbedDocuments(pctx, []string{"ping"})
		cancel()
		if err == nil || !embed.Splittable(err) || attempt == maxProbes {
			return err
		}
		if err := e.sleep(ctx, queue.Backoff(attempt)); err != nil {
			return err
		}
	}
}
