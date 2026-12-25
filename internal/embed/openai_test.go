package embed_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/embed"
)

// stub is an OpenAI-compatible /embeddings server. Each input text "t<N>" maps
// to the vector [N, 1].
type stub struct {
	srv      *httptest.Server
	mu       sync.Mutex
	bodies   []map[string]any
	auth     []string
	calls    atomic.Int32
	inflight atomic.Int32
	maxSeen  atomic.Int32
	// fail is consulted per call (1-based); a non-nil result is written as the response.
	fail func(call int, w http.ResponseWriter) bool
	// delay holds each successful request, to observe concurrency.
	delay time.Duration
}

func newStub(t *testing.T) *stub {
	t.Helper()
	s := &stub{}
	s.srv = httptest.NewServer(http.HandlerFunc(s.handle))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *stub) handle(w http.ResponseWriter, r *http.Request) {
	n := int(s.calls.Add(1))
	cur := s.inflight.Add(1)
	defer s.inflight.Add(-1)
	for {
		m := s.maxSeen.Load()
		if cur <= m || s.maxSeen.CompareAndSwap(m, cur) {
			break
		}
	}
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	s.mu.Lock()
	s.bodies = append(s.bodies, body)
	s.auth = append(s.auth, r.Header.Get("Authorization"))
	s.mu.Unlock()
	if s.fail != nil && s.fail(n, w) {
		return
	}
	time.Sleep(s.delay)
	inputs, _ := body["input"].([]any)
	type item struct {
		Index     int       `json:"index"`
		Embedding []float64 `json:"embedding"`
	}
	data := make([]item, 0, len(inputs))
	for i := len(inputs) - 1; i >= 0; i-- { // reversed: client must order by index
		txt, _ := inputs[i].(string)
		v, _ := strconv.Atoi(txt[strings.LastIndex(txt, "t")+1:])
		data = append(data, item{Index: i, Embedding: []float64{float64(v), 1}})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

func (s *stub) embedder(t *testing.T, mutate func(*config.Embedder)) embed.Embedder {
	t.Helper()
	cfg := config.Embedder{
		Kind: config.EmbedderKindOpenAI, BaseURL: s.srv.URL, Model: "m", Dimensions: 2, APIKey: "sekret", BatchSize: 3,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	e, err := embed.NewOpenAI(cfg, embed.WithSleep(func(context.Context, time.Duration) error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func texts(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = "t" + strconv.Itoa(i)
	}
	return out
}

func TestOpenAIBatchesAndKeepsInputOrder(t *testing.T) {
	s := newStub(t)
	e := s.embedder(t, nil)
	vecs, err := e.EmbedDocuments(context.Background(), texts(8))
	if err != nil {
		t.Fatal(err)
	}
	if len(vecs) != 8 || s.calls.Load() != 3 {
		t.Fatalf("got %d vectors in %d calls, want 8 in 3", len(vecs), s.calls.Load())
	}
	for i, v := range vecs {
		if v[0] != float32(i) {
			t.Fatalf("vector %d out of order: %v", i, v)
		}
	}
	if s.auth[0] != "Bearer sekret" {
		t.Fatalf("auth header = %q", s.auth[0])
	}
}

func TestOpenAIRunsBatchesConcurrentlyUpToTheLimit(t *testing.T) {
	s := newStub(t)
	s.delay = 40 * time.Millisecond
	e := s.embedder(t, func(c *config.Embedder) { c.BatchSize = 1; c.Concurrency = 3 })
	if _, err := e.EmbedDocuments(context.Background(), texts(9)); err != nil {
		t.Fatal(err)
	}
	if got := s.maxSeen.Load(); got != 3 {
		t.Fatalf("max in flight = %d, want 3", got)
	}
}

func TestOpenAIRetriesOn429HonouringRetryAfter(t *testing.T) {
	s := newStub(t)
	s.fail = func(call int, w http.ResponseWriter) bool {
		if call <= 2 {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
			return true
		}
		return false
	}
	var slept []time.Duration
	e, err := embed.NewOpenAI(config.Embedder{Kind: config.EmbedderKindOpenAI, BaseURL: s.srv.URL, Model: "m", Dimensions: 2},
		embed.WithSleep(func(_ context.Context, d time.Duration) error { slept = append(slept, d); return nil }))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.EmbedDocuments(context.Background(), texts(1)); err != nil {
		t.Fatal(err)
	}
	if s.calls.Load() != 3 {
		t.Fatalf("calls = %d, want 3", s.calls.Load())
	}
	if len(slept) != 2 || slept[0] != 7*time.Second || slept[1] != 7*time.Second {
		t.Fatalf("slept %v, want two waits of the Retry-After value", slept)
	}
}

func TestOpenAIBacksOffExponentiallyOn5xx(t *testing.T) {
	s := newStub(t)
	s.fail = func(call int, w http.ResponseWriter) bool {
		if call <= 3 {
			w.WriteHeader(http.StatusBadGateway)
			return true
		}
		return false
	}
	var slept []time.Duration
	e, _ := embed.NewOpenAI(config.Embedder{Kind: config.EmbedderKindOpenAI, BaseURL: s.srv.URL, Model: "m", Dimensions: 2},
		embed.WithSleep(func(_ context.Context, d time.Duration) error { slept = append(slept, d); return nil }))
	if _, err := e.EmbedDocuments(context.Background(), texts(1)); err != nil {
		t.Fatal(err)
	}
	if len(slept) != 3 {
		t.Fatalf("slept %v", slept)
	}
	for i := 1; i < len(slept); i++ {
		if slept[i] <= slept[i-1] || slept[i] < 2*slept[i-1]*8/10 {
			t.Fatalf("backoff not growing: %v", slept)
		}
	}
}

func TestOpenAIGivesUpAfterMaxAttempts(t *testing.T) {
	s := newStub(t)
	s.fail = func(_ int, w http.ResponseWriter) bool { w.WriteHeader(http.StatusServiceUnavailable); return true }
	e := s.embedder(t, nil)
	if _, err := e.EmbedDocuments(context.Background(), texts(1)); err == nil {
		t.Fatal("want error")
	}
	if s.calls.Load() != 5 {
		t.Fatalf("calls = %d, want 5 attempts", s.calls.Load())
	}
}

func TestOpenAIDoesNotRetryClientErrorsAndHidesKey(t *testing.T) {
	s := newStub(t)
	s.fail = func(_ int, w http.ResponseWriter) bool {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"bad key sekret"}}`))
		return true
	}
	e := s.embedder(t, nil)
	_, err := e.EmbedDocuments(context.Background(), texts(1))
	if err == nil || s.calls.Load() != 1 {
		t.Fatalf("err=%v calls=%d", err, s.calls.Load())
	}
	if strings.Contains(err.Error(), "sekret") || !strings.Contains(err.Error(), "401") {
		t.Fatalf("error must carry status and no secrets: %v", err)
	}
}

func TestOpenAIRejectsWrongDimensionCount(t *testing.T) {
	s := newStub(t)
	e := s.embedder(t, func(c *config.Embedder) { c.Dimensions = 5 })
	if _, err := e.EmbedDocuments(context.Background(), texts(1)); err == nil {
		t.Fatal("want dimension mismatch error")
	}
}

func TestOpenAISendsModelExtraBodyAndPrefixes(t *testing.T) {
	s := newStub(t)
	e := s.embedder(t, func(c *config.Embedder) {
		c.DocPrefix, c.QueryPrefix = "d: ", "q: "
		c.ExtraBody = map[string]any{"dimensions": 2, "model": "ignored"}
	})
	if _, err := e.EmbedDocuments(context.Background(), []string{"t1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.EmbedQuery(context.Background(), "t2"); err != nil {
		t.Fatal(err)
	}
	if s.bodies[0]["model"] != "m" || s.bodies[0]["dimensions"] != float64(2) {
		t.Fatalf("body = %v", s.bodies[0])
	}
	if in := s.bodies[0]["input"].([]any)[0]; in != "d: t1" {
		t.Fatalf("doc input = %v", in)
	}
	if in := s.bodies[1]["input"].([]any)[0]; in != "q: t2" {
		t.Fatalf("query input = %v", in)
	}
}

func TestOpenAINormalisesWhenConfigured(t *testing.T) {
	s := newStub(t)
	e := s.embedder(t, func(c *config.Embedder) { c.Normalise = true })
	v, err := e.EmbedQuery(context.Background(), "t3")
	if err != nil {
		t.Fatal(err)
	}
	if n := math.Hypot(float64(v[0]), float64(v[1])); math.Abs(n-1) > 1e-6 {
		t.Fatalf("norm = %v", n)
	}
	if !e.Space().Normalised {
		t.Fatal("space must record normalisation")
	}
}

func TestOpenAIStopsWhenContextCancelled(t *testing.T) {
	s := newStub(t)
	s.fail = func(_ int, w http.ResponseWriter) bool { w.WriteHeader(http.StatusTooManyRequests); return true }
	ctx, cancel := context.WithCancel(context.Background())
	e, _ := embed.NewOpenAI(config.Embedder{Kind: config.EmbedderKindOpenAI, BaseURL: s.srv.URL, Model: "m", Dimensions: 2},
		embed.WithSleep(func(context.Context, time.Duration) error { cancel(); return ctx.Err() }))
	if _, err := e.EmbedDocuments(ctx, texts(1)); err == nil {
		t.Fatal("want error")
	}
	if s.calls.Load() != 1 {
		t.Fatalf("calls = %d", s.calls.Load())
	}
}

func TestRegistryBuildsFromConfigAndRejectsLocalWithoutBackend(t *testing.T) {
	s := newStub(t)
	reg, err := embed.NewRegistry(map[string]config.Embedder{
		"default": {Kind: config.EmbedderKindOpenAI, BaseURL: s.srv.URL, Model: "m", Dimensions: 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	e, ok := reg.Get("default")
	if !ok || e.Space().Provider != config.EmbedderKindOpenAI || e.Space().Dims != 2 {
		t.Fatalf("lookup failed: %v %v", e, ok)
	}
	if _, ok := reg.Get("nope"); ok {
		t.Fatal("unknown name must not resolve")
	}
	if _, err := embed.NewRegistry(map[string]config.Embedder{"mini": {Kind: config.EmbedderKindLocal, Model: "x"}}); err == nil {
		t.Fatal("local without a backend must error")
	}
	local := func(config.Embedder) (embed.Embedder, error) { return e, nil }
	if _, err := embed.NewRegistry(map[string]config.Embedder{"mini": {Kind: config.EmbedderKindLocal, Model: "x"}}, embed.WithLocal(local)); err != nil {
		t.Fatal(err)
	}
}

func TestOpenAISpaceKeyIdentity(t *testing.T) {
	s := newStub(t)
	base := s.embedder(t, func(c *config.Embedder) { c.ExtraBody = map[string]any{"a": 1, "b": "x"} }).Space().Key()
	cases := []struct {
		name    string
		mutate  func(*config.Embedder)
		changes bool
	}{
		{"revision", func(c *config.Embedder) { c.Revision = "r2" }, true},
		{"extra_body value", func(c *config.Embedder) { c.ExtraBody = map[string]any{"a": 2, "b": "x"} }, true},
		{"extra_body added key", func(c *config.Embedder) { c.ExtraBody = map[string]any{"a": 1, "b": "x", "c": true} }, true},
		{"extra_body order", func(c *config.Embedder) { c.ExtraBody = map[string]any{"b": "x", "a": 1} }, false},
		{"base_url", func(c *config.Embedder) { c.BaseURL = "http://example.com" }, false},
		{"api_key", func(c *config.Embedder) { c.APIKey = "other" }, false},
		{"concurrency", func(c *config.Embedder) { c.Concurrency = 9 }, false},
		{"batch_size", func(c *config.Embedder) { c.BatchSize = 7 }, false},
		{"max_tokens", func(c *config.Embedder) { c.MaxTokens = 100 }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := s.embedder(t, func(c *config.Embedder) {
				c.ExtraBody = map[string]any{"a": 1, "b": "x"}
				tc.mutate(c)
			})
			if changed := e.Space().Key() != base; changed != tc.changes {
				t.Fatalf("key changed = %v, want %v", changed, tc.changes)
			}
		})
	}
}

func TestOpenAIDoesNotRetryNonTransientTransportErrors(t *testing.T) {
	cases := []struct {
		name string
		url  string
	}{
		{"invalid scheme", "bogus://example.com"},
		{"dns failure", "http://nonexistent.invalid"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var sleeps int
			e, err := embed.NewOpenAI(config.Embedder{Kind: config.EmbedderKindOpenAI, BaseURL: tc.url, Model: "m", Dimensions: 2},
				embed.WithSleep(func(context.Context, time.Duration) error { sleeps++; return nil }))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := e.EmbedDocuments(context.Background(), texts(1)); err == nil {
				t.Fatal("want error")
			}
			if sleeps != 0 {
				t.Fatalf("retried %d times, want 0", sleeps)
			}
		})
	}
}

func TestOpenAIRetriesConnectionRefused(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	var sleeps int
	e, err := embed.NewOpenAI(config.Embedder{Kind: config.EmbedderKindOpenAI, BaseURL: url, Model: "m", Dimensions: 2},
		embed.WithSleep(func(context.Context, time.Duration) error { sleeps++; return nil }))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.EmbedDocuments(context.Background(), texts(1)); err == nil {
		t.Fatal("want error")
	}
	if sleeps != 4 {
		t.Fatalf("sleeps = %d, want 4 (5 attempts)", sleeps)
	}
}

func TestOpenAIDispatchStopsWhenContextCancelledWhileWaitingForSlot(t *testing.T) {
	s := newStub(t)
	s.delay = 200 * time.Millisecond
	e := s.embedder(t, func(c *config.Embedder) { c.Concurrency = 1; c.BatchSize = 1 })
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := e.EmbedDocuments(ctx, texts(20))
	if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context deadline or cancellation", err)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("took %v, dispatch did not stop", time.Since(start))
	}
	if s.calls.Load() > 2 {
		t.Fatalf("calls = %d, want dispatch to stop", s.calls.Load())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

func TestOpenAITransportErrorClassification(t *testing.T) {
	cases := []struct {
		name  string
		err   error
		retry bool
	}{
		{"timeout", timeoutErr{}, true},
		{"reset", &net.OpError{Op: "read", Err: syscall.ECONNRESET}, true},
		{"epipe", &net.OpError{Op: "write", Err: syscall.EPIPE}, true},
		{"unexpected eof", io.ErrUnexpectedEOF, true},
		{"dial", &net.OpError{Op: "dial", Err: errors.New("connection refused")}, true},
		{"dns", &net.OpError{Op: "dial", Err: &net.DNSError{Err: "no such host", Name: "example.com", IsNotFound: true}}, false},
		{"dns timeout", &net.OpError{Op: "dial", Err: &net.DNSError{Err: "i/o timeout", Name: "example.com", IsTimeout: true}}, false},
		{"bad address", &net.OpError{Op: "dial", Err: &net.AddrError{Err: "missing port in address", Addr: "example.com"}}, false},
		{"unknown network", &net.OpError{Op: "dial", Err: net.UnknownNetworkError("bogus")}, false},
		{"cancelled in dial", &net.OpError{Op: "dial", Err: context.Canceled}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var sleeps int
			hc := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, tc.err })}
			e, err := embed.NewOpenAI(config.Embedder{Kind: config.EmbedderKindOpenAI, BaseURL: "http://example.com", Model: "m", Dimensions: 2},
				embed.WithHTTPClient(hc),
				embed.WithSleep(func(context.Context, time.Duration) error { sleeps++; return nil }))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := e.EmbedDocuments(context.Background(), texts(1)); err == nil {
				t.Fatal("want error")
			}
			if got := sleeps > 0; got != tc.retry {
				t.Fatalf("retried = %v (sleeps %d), want %v", got, sleeps, tc.retry)
			}
		})
	}
}

func TestOpenAIBatchesAreLimitedByCharacters(t *testing.T) {
	s := newStub(t)
	e := s.embedder(t, func(c *config.Embedder) { c.BatchSize, c.BatchChars, c.Concurrency = 10, 10, 1 })
	long := strings.Repeat("x", 20) + "t2" // over the limit on its own: sent alone
	if _, err := e.EmbedDocuments(context.Background(), []string{"aat0", "bbt1", long, "cct3"}); err != nil {
		t.Fatal(err)
	}
	var sizes []int
	for _, b := range s.bodies {
		in, _ := b["input"].([]any)
		sizes = append(sizes, len(in))
	}
	if !slices.Equal(sizes, []int{2, 1, 1}) {
		t.Fatalf("request sizes = %v, want [2 1 1]", sizes)
	}
}

func TestSplittableStatuses(t *testing.T) {
	for status, want := range map[int]bool{
		http.StatusRequestEntityTooLarge: true, http.StatusBadGateway: true,
		http.StatusBadRequest: true, http.StatusUnprocessableEntity: true,
		http.StatusUnauthorized: false, http.StatusTooManyRequests: false,
	} {
		s := newStub(t)
		s.fail = func(_ int, w http.ResponseWriter) bool { w.WriteHeader(status); return true }
		_, err := s.embedder(t, nil).EmbedDocuments(context.Background(), texts(1))
		if got := embed.Splittable(err); got != want {
			t.Errorf("status %d: splittable = %v, want %v", status, got, want)
		}
	}
}

func TestTooLong(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		want   bool
	}{
		"llama.cpp":    {400, `{"error":{"code":400,"type":"exceed_context_size_error","message":"m"}}`, true},
		"openai code":  {400, `{"error":{"code":"context_length_exceeded"}}`, true},
		"message":      {413, `{"error":{"message":"This model's Maximum Context Length is 8192 tokens"}}`, true},
		"another body": {400, `{"error":{"message":"bad model"}}`, false},
		"server error": {500, `{"error":{"type":"exceed_context_size_error"}}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			s := newStub(t)
			s.fail = func(_ int, w http.ResponseWriter) bool {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
				return true
			}
			e, err := embed.NewOpenAI(config.Embedder{BaseURL: s.srv.URL, Model: "m", Dimensions: 2},
				embed.WithSleep(func(context.Context, time.Duration) error { return nil }))
			if err != nil {
				t.Fatal(err)
			}
			_, err = e.EmbedDocuments(context.Background(), []string{"t1"})
			if err == nil || embed.TooLong(err) != tc.want || strings.Contains(err.Error(), "error\"") {
				t.Fatalf("err = %v, TooLong = %v, want %v", err, embed.TooLong(err), tc.want)
			}
			if tc.status == 400 && !embed.Splittable(err) {
				t.Fatal("a refused request stays splittable")
			}
		})
	}
}
