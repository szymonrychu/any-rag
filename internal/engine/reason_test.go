package engine

import (
	"context"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/embed"
)

type refused struct{}

func (refused) RoundTrip(*http.Request) (*http.Response, error) { return nil, syscall.ECONNREFUSED }

func TestReasonNamesNoEndpoint(t *testing.T) {
	e, err := embed.NewOpenAI(config.Embedder{BaseURL: "http://llm.example.com/v1", Model: "m", Dimensions: 2},
		embed.WithHTTPClient(&http.Client{Transport: refused{}}),
		embed.WithSleep(func(context.Context, time.Duration) error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.EmbedDocuments(context.Background(), []string{"x"})
	if got := reason(err); got == "" || strings.Contains(got, "example.com") {
		t.Fatalf("reason = %q, want a cause without the endpoint", got)
	}
}
