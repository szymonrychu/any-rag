package embed_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/embed"
)

func TestEmbedQueryGivesUpOnASilentProvider(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) }) // runs before srv.Close
	e, err := embed.NewOpenAI(config.Embedder{BaseURL: srv.URL, Model: "m", Dimensions: 2}, embed.WithQueryTimeout(100*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.EmbedQuery(context.Background(), "q"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the deadline", err)
	}
}

// Only a failure that may pass counts as the provider being unavailable.
func TestUnavailableByStatus(t *testing.T) {
	for status, want := range map[int]string{429: "rate limited", 503: "server error 503", 401: "", 403: "", 404: ""} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(status)
		}))
		e, err := embed.NewOpenAI(config.Embedder{BaseURL: srv.URL, Model: "m", Dimensions: 2},
			embed.WithSleep(func(context.Context, time.Duration) error { return nil }))
		if err != nil {
			t.Fatal(err)
		}
		_, err = e.EmbedQuery(context.Background(), "q")
		if cause, ok := embed.Unavailable(err); cause != want || ok != (want != "") {
			t.Errorf("status %d: cause %q, %v; want %q", status, cause, ok, want)
		}
		srv.Close()
	}
}
