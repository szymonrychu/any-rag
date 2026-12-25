package embed

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/szymonrychu/any-rag/internal/config"
)

const (
	defaultBatchSize = 64
	defaultMaxTokens = 8000 // per-text input limit when the config sets none
	// defaultBatchChars bounds the text of one request: one text of the
	// default max_tokens at the estimate of three bytes a token.
	defaultBatchChars  = 3 * defaultMaxTokens
	defaultConcurrency = 4
	maxAttempts        = 5
	baseBackoff        = 500 * time.Millisecond
	maxBackoff         = 30 * time.Second
	maxRetryAfter      = 2 * time.Minute

	defaultQueryTimeout = 15 * time.Second
	// maxResponseBytes bounds how much of a response body is read.
	maxResponseBytes = 256 << 20
)

// OpenAIOption customises the OpenAI-compatible client.
type OpenAIOption func(*openAI)

// WithQueryTimeout bounds EmbedQuery (tests; default 15s).
func WithQueryTimeout(d time.Duration) OpenAIOption {
	return func(o *openAI) { o.queryTimeout = d }
}

// WithSleep replaces the backoff wait (tests); it must return ctx.Err() when cancelled.
func WithSleep(f func(context.Context, time.Duration) error) OpenAIOption {
	return func(o *openAI) { o.sleep = f }
}

// WithHTTPClient replaces the HTTP client.
func WithHTTPClient(c *http.Client) OpenAIOption {
	return func(o *openAI) { o.client = c }
}

type openAI struct {
	url         string
	model       string
	apiKey      string
	extra       map[string]any
	batch       int
	batchChars  int
	concurrency int
	maxTokens   int
	space       Space
	client      *http.Client
	sleep       func(context.Context, time.Duration) error

	queryTimeout time.Duration
}

// NewOpenAI builds an embedder for any OpenAI-compatible /embeddings endpoint
// (OpenAI, Ollama, vLLM, LM Studio, Voyage).
func NewOpenAI(c config.Embedder, opts ...OpenAIOption) (Embedder, error) {
	if c.BaseURL == "" || c.Model == "" {
		return nil, errors.New("openai embedder needs base_url and model")
	}
	if c.Dimensions <= 0 {
		return nil, errors.New("openai embedder needs dimensions > 0 (it is part of the space identity)")
	}
	extraHash, err := hashExtra(c.ExtraBody)
	if err != nil {
		return nil, fmt.Errorf("extra_body: %w", err)
	}
	o := &openAI{
		url:         strings.TrimRight(c.BaseURL, "/") + "/embeddings",
		model:       c.Model,
		apiKey:      c.APIKey,
		extra:       c.ExtraBody,
		batch:       orDefault(c.BatchSize, defaultBatchSize),
		batchChars:  orDefault(c.BatchChars, defaultBatchChars),
		concurrency: orDefault(c.Concurrency, defaultConcurrency),
		maxTokens:   orDefault(c.MaxTokens, defaultMaxTokens),
		client:      &http.Client{Timeout: 2 * time.Minute},
		sleep:       sleepCtx,

		queryTimeout: defaultQueryTimeout,
		space: Space{
			Provider: config.EmbedderKindOpenAI, Model: c.Model, Revision: c.Revision, ExtraHash: extraHash, Dims: c.Dimensions, Normalised: c.Normalise,
			DocPrefix: c.DocPrefix, QueryPrefix: c.QueryPrefix,
		},
	}
	for _, f := range opts {
		f(o)
	}
	return o, nil
}

// hashExtra is the sha256 hex of extra_body as canonical JSON (encoding/json
// sorts map keys); empty for no extra body.
func hashExtra(m map[string]any) (string, error) {
	if len(m) == 0 {
		return "", nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func orDefault(v, d int) int {
	if v > 0 {
		return v
	}
	return d
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (o *openAI) Space() Space   { return o.space }
func (o *openAI) MaxTokens() int { return o.maxTokens }

// A query is embedded while a caller waits, so it gives up, retries included,
// long before the request timeout that documents get.
func (o *openAI) EmbedQuery(ctx context.Context, text string) ([]float32, error) {
	ctx, cancel := context.WithTimeout(ctx, o.queryTimeout)
	defer cancel()
	v, err := o.embed(ctx, []string{text}, o.space.QueryPrefix)
	if err != nil {
		return nil, err
	}
	return v[0], nil
}

func (o *openAI) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	return o.embed(ctx, texts, o.space.DocPrefix)
}

// embed splits texts into batches, runs up to o.concurrency of them at once
// and returns the vectors in input order. The first error cancels the rest.
func (o *openAI) embed(ctx context.Context, texts []string, prefix string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		firstErr error
		sem      = make(chan struct{}, o.concurrency)
	)
	for start, end := 0, 0; start < len(texts); start = end {
		end = o.batchEnd(texts, start)
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			mu.Lock()
			if firstErr == nil {
				firstErr = fmt.Errorf("embeddings: %w", ctx.Err())
			}
			mu.Unlock()
		}
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		go func(start, end int) {
			defer wg.Done()
			defer func() { <-sem }()
			vecs, err := o.embedBatch(ctx, texts[start:end], prefix)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if firstErr == nil {
					firstErr = err
					cancel()
				}
				return
			}
			copy(out[start:end], vecs)
		}(start, end)
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

// batchEnd returns the end of the batch beginning at start: at most o.batch
// texts and o.batchChars characters, and always at least one text.
func (o *openAI) batchEnd(texts []string, start int) int {
	end, chars := start+1, utf8.RuneCountInString(texts[start])
	for ; end < len(texts) && end-start < o.batch; end++ {
		if chars += utf8.RuneCountInString(texts[end]); chars > o.batchChars {
			break
		}
	}
	return end
}

func (o *openAI) embedBatch(ctx context.Context, texts []string, prefix string) ([][]float32, error) {
	input := make([]string, len(texts))
	for i, t := range texts {
		input[i] = prefix + t
	}
	body := make(map[string]any, len(o.extra)+2)
	for k, v := range o.extra {
		body[k] = v
	}
	body["model"] = o.model
	body["input"] = input
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("encode embeddings request: %w", err)
	}
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		vecs, wait, retry, err := o.post(ctx, payload, len(texts))
		if err == nil {
			return vecs, nil
		}
		lastErr = err
		if !retry || attempt == maxAttempts {
			break
		}
		if wait <= 0 {
			wait = backoff(attempt)
		}
		if serr := o.sleep(ctx, wait); serr != nil {
			return nil, fmt.Errorf("embeddings: %w", serr)
		}
	}
	return nil, lastErr
}

// backoff is exponential (500ms, 1s, 2s, ...) capped, with up to 20% jitter added.
func backoff(attempt int) time.Duration {
	d := min(baseBackoff<<(attempt-1), maxBackoff)
	return d + time.Duration(rand.Int64N(int64(d)/5+1))
}

// post makes one request. retry reports whether the failure is transient; wait
// is the server's Retry-After when it sent one.
func (o *openAI) post(ctx context.Context, payload []byte, n int) (vecs [][]float32, wait time.Duration, retry bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.url, bytes.NewReader(payload))
	if err != nil {
		return nil, 0, false, fmt.Errorf("embeddings request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if o.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+o.apiKey)
	}
	resp, err := o.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, 0, false, fmt.Errorf("embeddings: %w", ctx.Err())
		}
		// url.Error text carries the URL only, never headers or the key.
		cause := "connection failed"
		if ne := net.Error(nil); errors.As(err, &ne) && ne.Timeout() {
			cause = "timeout"
		}
		return nil, 0, transientTransport(err), &unavailableError{cause, fmt.Errorf("embeddings: %w", err)}
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, 0, true, &unavailableError{"connection failed", fmt.Errorf("embeddings: read response: %w", err)}
	}
	if resp.StatusCode != http.StatusOK {
		// The status is reported; the body is never echoed (it may repeat credentials).
		transient := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
		err := error(statusError(resp.StatusCode))
		if refusedForLength(resp.StatusCode, raw) {
			err = tooLongError{err}
		}
		if transient {
			cause := "server error " + strconv.Itoa(resp.StatusCode)
			if resp.StatusCode == http.StatusTooManyRequests {
				cause = "rate limited"
			}
			err = &unavailableError{cause, err}
		}
		return nil, parseRetryAfter(resp.Header.Get("Retry-After")), transient, err
	}
	var parsed struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, 0, false, fmt.Errorf("embeddings: decode response: %w", err)
	}
	if len(parsed.Data) != n {
		return nil, 0, false, fmt.Errorf("embeddings: got %d vectors for %d inputs", len(parsed.Data), n)
	}
	sort.Slice(parsed.Data, func(i, j int) bool { return parsed.Data[i].Index < parsed.Data[j].Index })
	vecs = make([][]float32, n)
	for i, d := range parsed.Data {
		if len(d.Embedding) != o.space.Dims {
			return nil, 0, false, fmt.Errorf("embeddings: got %d dimensions, config says %d", len(d.Embedding), o.space.Dims)
		}
		if o.space.Normalised {
			normalise(d.Embedding)
		}
		vecs[i] = d.Embedding
	}
	return vecs, 0, false, nil
}

type statusError int

func (e statusError) Error() string {
	return fmt.Sprintf("embeddings: server returned status %d", int(e))
}

// Splittable reports whether a failed request may have failed because of what
// it held, so sending fewer texts can help: the connection dropped, was refused
// or timed out, or the server answered 400, 413,
// 422 or 5xx.
func Splittable(err error) bool {
	var status statusError
	if errors.As(err, &status) {
		switch int(status) {
		case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
			return true
		}
		return status >= http.StatusInternalServerError
	}
	return transientTransport(err)
}

// tooLongError is a refusal of the request for its length.
type tooLongError struct{ error }

func (e tooLongError) Unwrap() error { return e.error }

// TooLong reports whether the server refused a request because a text is over
// its context, so sending less of it can help.
func TooLong(err error) bool {
	var t tooLongError
	return errors.As(err, &t)
}

// refusedForLength reads the refusal of llama.cpp (error.type), OpenAI
// (error.code) and vLLM (error.message).
func refusedForLength(status int, body []byte) bool {
	switch status {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
	default:
		return false
	}
	var parsed struct {
		Error struct {
			Type    string `json:"type"`
			Code    any    `json:"code"` // a string or a number
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &parsed) != nil {
		return false
	}
	e := parsed.Error
	return e.Type == "exceed_context_size_error" || e.Code == "context_length_exceeded" ||
		strings.Contains(strings.ToLower(e.Message), "maximum context length")
}

// transientTransport reports whether a client.Do error is worth retrying:
// timeouts, failed dials (refused, unreachable), reset connections and
// truncated responses are; DNS failures, bad schemes and other configuration
// errors are not. Dial failures are matched by shape, not errno, because a
// refused dial is WSAECONNREFUSED on Windows. A DNS timeout is a *net.DNSError
// and so fails fast too: it is not retried even though it is a timeout.
func transientTransport(err error) bool {
	var dns *net.DNSError
	var addr *net.AddrError
	var unknown net.UnknownNetworkError
	if errors.As(err, &dns) || errors.As(err, &addr) || errors.As(err, &unknown) || errors.Is(err, context.Canceled) {
		return false
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return true
	}
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.EPIPE) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

// parseRetryAfter reads delta-seconds or an HTTP date; unparsable or negative
// values give 0 (use backoff). The wait is capped so a hostile server cannot stall us.
func parseRetryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	var d time.Duration
	if secs, err := strconv.Atoi(v); err == nil {
		d = time.Duration(secs) * time.Second
	} else if t, err := http.ParseTime(v); err == nil {
		d = time.Until(t)
	}
	return max(0, min(d, maxRetryAfter))
}

func normalise(v []float32) {
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	if sum == 0 {
		return
	}
	inv := float32(1 / math.Sqrt(sum))
	for i := range v {
		v[i] *= inv
	}
}
