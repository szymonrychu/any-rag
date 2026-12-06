package rerank_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/rerank"
)

func TestScoresPerKind(t *testing.T) {
	for kind, reply := range map[string]string{
		config.RerankKindTEI:    `[{"index":1,"score":0.9},{"index":0,"score":0.1}]`,
		config.RerankKindJina:   `{"results":[{"index":1,"relevance_score":0.9},{"index":0,"relevance_score":0.1}]}`,
		config.RerankKindCohere: `{"results":[{"index":1,"relevance_score":0.9},{"index":0,"relevance_score":0.1}]}`,
	} {
		t.Run(kind, func(t *testing.T) {
			t.Setenv("RERANK_KEY", "s3cret")
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				field := "documents"
				if kind == config.RerankKindTEI {
					field = "texts"
				}
				if r.Header.Get("Authorization") != "Bearer s3cret" || body["query"] != "q" || len(body[field].([]any)) != 2 {
					http.Error(w, "bad request", http.StatusBadRequest)
					return
				}
				_, _ = w.Write([]byte(reply))
			}))
			defer srv.Close()
			c := rerank.New(config.Rerank{URL: srv.URL, Kind: kind, TopN: 50, APIKeyEnv: "RERANK_KEY"})
			got, err := c.Scores(context.Background(), "q", []string{"a", "b"})
			if err != nil || !slices.Equal(got, []float64{0.1, 0.9}) {
				t.Fatalf("scores = %v, %v; want [0.1 0.9]", got, err)
			}
		})
	}
}

func TestNewIsNilWhenOff(t *testing.T) {
	if rerank.New(config.Rerank{}) != nil {
		t.Fatal("want nil without a url")
	}
}
