// Package rerank scores candidate texts against a query with an HTTP reranker
// (TEI, Jina or Cohere wire format).
package rerank

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/szymonrychu/any-rag/internal/config"
)

// maxResponseBytes caps the reply read; the HTTP code mirrors embed/openai.go.
const maxResponseBytes = 16 << 20

type item struct {
	Index          int      `json:"index"`
	Score          *float64 `json:"score"`
	RelevanceScore *float64 `json:"relevance_score"`
}

// Client calls one reranker endpoint.
type Client struct {
	TopN   int // candidates to send; the engine widens its cut to this many
	cfg    config.Rerank
	key    string
	client *http.Client
}

// New returns nil when the reranker is off (empty url).
func New(c config.Rerank) *Client {
	if c.URL == "" {
		return nil
	}
	return &Client{TopN: c.TopN, cfg: c, key: c.APIKey, client: &http.Client{Timeout: 30 * time.Second}}
}

// Scores returns one relevance score per text, in input order. Errors never
// carry the response body or the key.
func (c *Client) Scores(ctx context.Context, query string, texts []string) ([]float64, error) {
	req := map[string]any{"query": query}
	if c.cfg.Kind == config.RerankKindTEI {
		req["texts"] = texts
	} else {
		req["model"], req["documents"], req["top_n"] = c.cfg.Model, texts, len(texts)
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.URL, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("rerank request: %w", err)
	}
	hreq.Header.Set("Content-Type", "application/json")
	if c.key != "" {
		hreq.Header.Set("Authorization", "Bearer "+c.key)
	}
	resp, err := c.client.Do(hreq)
	if err != nil {
		// A *url.Error carries the full URL, which may hold credentials: report only the op.
		var ue *url.Error
		if errors.As(err, &ue) {
			return nil, fmt.Errorf("rerank: %s request failed", strings.ToLower(ue.Op))
		}
		return nil, errors.New("rerank: request failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("rerank: server returned status %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("rerank: read response: %w", err)
	}
	// TEI answers a bare array; Jina and Cohere wrap it in "results".
	var items []item
	if c.cfg.Kind == config.RerankKindTEI {
		err = json.Unmarshal(raw, &items)
	} else {
		var w struct {
			Results []item `json:"results"`
		}
		err = json.Unmarshal(raw, &w)
		items = w.Results
	}
	if err != nil {
		return nil, fmt.Errorf("rerank: decode response: %w", err)
	}
	scores := make([]float64, len(texts))
	got := make([]bool, len(texts))
	seen := 0
	for _, it := range items {
		s := it.Score
		if s == nil {
			s = it.RelevanceScore
		}
		if s == nil || it.Index < 0 || it.Index >= len(texts) || got[it.Index] {
			return nil, fmt.Errorf("rerank: malformed or duplicate item (index %d)", it.Index)
		}
		got[it.Index] = true
		scores[it.Index] = *s
		seen++
	}
	if seen != len(texts) {
		return nil, fmt.Errorf("rerank: got %d scores for %d texts", seen, len(texts))
	}
	return scores, nil
}
