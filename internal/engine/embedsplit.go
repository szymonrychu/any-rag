package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/markdown"
	"github.com/szymonrychu/any-rag/internal/queue"
	"github.com/szymonrychu/any-rag/internal/rag"
)

const (
	// A job waits about maxProbeWait for a failing embedder, probing at most
	// probeStep apart, before it retries later.
	maxProbeWait = 5 * time.Minute
	probeStep    = 30 * time.Second
	probeTimeout = 30 * time.Second
	// After maxBadInARow chunks failing with no success between, the embedder
	// has to take an ordinary text before they are marked.
	maxBadInARow = 5
)

// gated shares mu between everything that sends documents to one embedder:
// requests hold it for reading, the retry of a suspect chunk holds it for
// writing, so nothing else can be what breaks it. Queries do not take it and
// so never wait.
type gated struct {
	embed.Embedder
	mu *sync.RWMutex
}

func (g gated) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.Embedder.EmbedDocuments(ctx, texts)
}

// suspectError is an embedder failure that what was sent may have caused.
type suspectError struct{ error }

func (e suspectError) Unwrap() error { return e.error }

// isolation is the state of one job looking for the chunks that break emb.
type isolation struct {
	p   rag.Principal
	emb gated
	col rag.Collection
	// bad are the chunks that failed alone since the last success.
	bad []badChunk
	// failed is the permanent error of the last chunk marked failed.
	failed error
}

type badChunk struct {
	hash string
	err  error
}

func (i *isolation) key() string { return string(i.p.TenantID) + "/" + i.col.Name }

// embedMissing embeds one page of missing chunks, isolating the ones that
// break the embedder. What the last attempt found to fail is embedded after the
// rest and halved without being sent whole again.
func (e *Engine) embedMissing(ctx context.Context, iso *isolation, chunks []rag.Chunk) error {
	e.mu.Lock()
	learned := e.suspects[iso.key()]
	e.mu.Unlock()
	var known, rest []rag.Chunk
	for _, c := range chunks {
		if learned[c.ChunkHash] {
			known = append(known, c)
		} else {
			rest = append(rest, c)
		}
	}
	var err error
	if len(rest) > 0 {
		err = e.embedSplit(ctx, iso, rest, false)
	}
	if err == nil && len(known) > 0 {
		err = e.embedSplit(ctx, iso, known, true)
	}
	if err != nil || len(iso.bad) == 0 {
		return err
	}
	// Nothing has succeeded since these failed.
	iso.emb.mu.Lock()
	defer iso.emb.mu.Unlock()
	return e.vouchAndMark(ctx, iso, iso.emb.Embedder)
}

// embedSplit embeds chunks, and halves them down to one when the request may
// have broken the embedder. Before each split it waits for the embedder to
// answer a small probe, so an outage fails the job (to be retried) and no
// chunk. A refusal for length is the text's fault: no probe, and nothing is
// remembered. knownBad halves at once.
func (e *Engine) embedSplit(ctx context.Context, iso *isolation, chunks []rag.Chunk, knownBad bool) error {
	if !knownBad || len(chunks) == 1 {
		err := e.embed(ctx, iso.p, iso.emb, iso.col.SpaceID, chunks)
		if err == nil {
			return e.markBad(ctx, iso)
		}
		if !suspect(ctx, err) {
			return err
		}
		if !embed.TooLong(err) {
			e.remember(iso.key(), chunks)
			if e.awaitEmbedder(ctx, iso.emb) != nil {
				return err
			}
		}
		if len(chunks) == 1 {
			return e.retryAlone(ctx, iso, chunks[0])
		}
	}
	half := len(chunks) / 2
	if err := e.embedSplit(ctx, iso, chunks[:half], false); err != nil {
		return err
	}
	return e.embedSplit(ctx, iso, chunks[half:], false)
}

// retryAlone sends a suspect chunk once more with nothing beside it. It is bad
// when it fails again and the embedder answers afterwards.
func (e *Engine) retryAlone(ctx context.Context, iso *isolation, c rag.Chunk) error {
	iso.emb.mu.Lock()
	defer iso.emb.mu.Unlock()
	alone := iso.emb.Embedder
	if err := e.awaitEmbedder(ctx, alone); err != nil {
		return err
	}
	err := e.embed(ctx, iso.p, alone, iso.col.SpaceID, []rag.Chunk{c})
	if err == nil {
		return e.markBad(ctx, iso)
	}
	if !suspect(ctx, err) || e.awaitEmbedder(ctx, alone) != nil {
		return err
	}
	iso.bad = append(iso.bad, badChunk{c.ChunkHash, err})
	if len(iso.bad) >= maxBadInARow {
		return e.vouchAndMark(ctx, iso, alone)
	}
	return nil
}

// vouchAndMark marks the chunks that failed alone once emb takes an ordinary
// text the size of a full chunk; when it does not, it is out and nothing is
// marked. Refusing that text for its length vouches too: the embedder is up. The caller holds the write lock of emb.
func (e *Engine) vouchAndMark(ctx context.Context, iso *isolation, emb embed.Embedder) error {
	if err := e.awaitEmbedder(ctx, emb); err != nil {
		return err
	}
	tokens := markdown.DefaultMaxTokens
	if limit := emb.MaxTokens(); limit > 0 {
		tokens = min(tokens, limit)
	}
	// Twelve bytes are four estimated tokens.
	if _, err := emb.EmbedDocuments(ctx, []string{strings.Repeat("plain words ", tokens/4)}); err != nil && !embed.TooLong(err) {
		return fmt.Errorf("%d chunks failed to embed and so does an ordinary text: %w", len(iso.bad), unnamed(err))
	}
	return e.markBad(ctx, iso)
}

// markBad marks failed the documents of the chunks that failed alone.
func (e *Engine) markBad(ctx context.Context, iso *isolation) error {
	for _, b := range iso.bad {
		cause := reason(b.err)
		slog.Warn("chunk failed to embed", "tenant", iso.p.TenantID, "collection", iso.col.Name, "chunk_hash", b.hash, "cause", cause)
		if err := e.st.FailChunk(ctx, iso.p, iso.col.Name, b.hash); err != nil {
			return err
		}
		iso.failed = queue.Permanent(fmt.Errorf("chunk %s failed to embed: %s", b.hash, cause))
	}
	iso.bad = nil
	return nil
}

// remember keeps the hashes of the last failed request of a collection, so a
// later attempt of its job starts from there.
func (e *Engine) remember(key string, chunks []rag.Chunk) {
	hashes := make(map[string]bool, len(chunks))
	for _, c := range chunks {
		hashes[c.ChunkHash] = true
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.suspects[key] = hashes
}

// causeError reads as the cause of an unreachable provider alone: the full
// text names the endpoint, and job errors are shown to readers.
type causeError struct{ error }

func (e causeError) Error() string { return reason(e.error) }
func (e causeError) Unwrap() error { return e.error }

func unnamed(err error) error {
	if _, ok := embed.Unavailable(err); ok {
		return causeError{err}
	}
	return err
}

// reason says why a request failed without naming the endpoint.
func reason(err error) string {
	if cause, ok := embed.Unavailable(err); ok {
		return cause
	}
	return err.Error()
}

func suspect(ctx context.Context, err error) bool {
	return ctx.Err() == nil && errors.As(err, &suspectError{})
}

// awaitEmbedder probes emb with a tiny request, backing off while it fails in
// a way an outage would.
func (e *Engine) awaitEmbedder(ctx context.Context, emb embed.Embedder) error {
	var waited time.Duration
	for attempt := 1; ; attempt++ {
		pctx, cancel := context.WithTimeout(ctx, probeTimeout)
		_, err := emb.EmbedDocuments(pctx, []string{"ping"})
		cancel()
		if err == nil || !embed.Splittable(err) || waited >= maxProbeWait {
			return unnamed(err)
		}
		d := min(queue.Backoff(attempt), probeStep)
		waited += d
		if err := e.sleep(ctx, d); err != nil {
			return err
		}
	}
}
