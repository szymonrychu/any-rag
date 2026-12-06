package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/szymonrychu/any-rag/internal/eval"
	"github.com/szymonrychu/any-rag/internal/rag"
)

// evalReport holds the per-query scores of each search mode.
type evalReport struct {
	Modes map[string][]eval.Score `json:"modes"`
}

type evalMetric struct {
	name string
	get  func(eval.Score) float64
}

var evalMetrics = []evalMetric{
	{"R@5", func(s eval.Score) float64 { return s.Recall5 }},
	{"R@10", func(s eval.Score) float64 { return s.Recall10 }},
	{"R@20", func(s eval.Score) float64 { return s.Recall20 }},
	{"MRR@10", func(s eval.Score) float64 { return s.MRR10 }},
}

func newEvalCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "eval -f cases.jsonl --collection <name>",
		Short: "Score search against labelled queries: Recall@5/10/20, MRR@10, latency",
		Long: `Run each query of a JSON-lines file ({"id","query","type","gold":[{"path","start_line","end_line"}]})
through the local engine in each mode and print Recall@5/10/20, MRR@10 and
p50/p95 latency per mode and query type. A hit is relevant when it has the
gold path and its line range overlaps a gold span; empty gold is a no-answer
query, only counted. --compare takes the --out file of an earlier run and
adds the mean change and paired bootstrap 95% CI per metric: a gain counts
only if the CI excludes 0.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			file, _ := cmd.Flags().GetString("file")
			col, _ := cmd.Flags().GetString("collection")
			modes, _ := cmd.Flags().GetStringSlice("mode")
			out, _ := cmd.Flags().GetString("out")
			base, _ := cmd.Flags().GetString("compare")
			if file == "" || col == "" {
				return usagef("--file and --collection are required")
			}
			for _, m := range modes {
				if !rag.SearchMode(m).Valid() {
					return usagef("--mode: %q is not hybrid, vector or lexical", m)
				}
			}
			raw, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			cases, err := eval.Load(bytes.NewReader(raw))
			if err != nil {
				return fmt.Errorf("%s: %w", file, err)
			}
			var prev *evalReport
			if base != "" {
				if prev, err = readEvalReport(base); err != nil {
					return err
				}
			}
			return serve(cmd, func(ctx context.Context, svc rag.Service, p rag.Principal) (result, error) {
				rep := evalReport{Modes: map[string][]eval.Score{}}
				for _, m := range modes {
					scores, err := runEval(ctx, svc, p, col, rag.SearchMode(m), cases)
					if err != nil {
						return result{}, err
					}
					rep.Modes[m] = scores
				}
				if out != "" {
					b, _ := json.MarshalIndent(rep, "", "  ")
					if err := os.WriteFile(out, append(b, '\n'), 0o644); err != nil {
						return result{}, err
					}
				}
				return result{rep, func(w io.Writer) error {
					var sb strings.Builder
					printEval(&sb, rep)
					if prev != nil {
						printEvalCompare(&sb, *prev, rep)
					}
					_, err := io.WriteString(w, sb.String())
					return err
				}}, nil
			})
		},
	}
	cmd.Flags().StringP("file", "f", "", "cases file, JSON lines (required)")
	cmd.Flags().String("collection", "", "collection to search (required)")
	cmd.Flags().StringSlice("mode", []string{"hybrid", "vector", "lexical"}, "search modes to run")
	cmd.Flags().String("out", "", "also write the per-query scores as JSON to this file")
	cmd.Flags().String("compare", "", "an earlier --out file to compare against")
	return cmd
}

func readEvalReport(path string) (*evalReport, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var r evalReport
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &r, nil
}

func runEval(ctx context.Context, svc rag.Service, p rag.Principal, col string, mode rag.SearchMode, cases []eval.Case) ([]eval.Score, error) {
	scores := make([]eval.Score, 0, len(cases))
	for _, c := range cases {
		start := time.Now()
		hits, err := svc.Search(ctx, p, rag.SearchRequest{Query: c.Query, Collections: []string{col}, Limit: 20, Mode: mode})
		if err != nil {
			return nil, fmt.Errorf("%s (%s): %w", c.ID, mode, err)
		}
		ms := float64(time.Since(start).Microseconds()) / 1000
		ranked := make([]eval.Hit, len(hits))
		for i, h := range hits {
			ranked[i] = eval.Hit{Path: h.Path, StartLine: h.Chunk.StartLine, EndLine: h.Chunk.EndLine}
		}
		scores = append(scores, eval.ScoreQuery(c, ranked, ms))
	}
	return scores, nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func printEval(w *strings.Builder, rep evalReport) {
	for _, mode := range sortedKeys(rep.Modes) {
		scores := rep.Modes[mode]
		fmt.Fprintf(w, "mode %s\n%-12s %4s %6s %6s %6s %7s %8s %8s\n", mode, "type", "n", "R@5", "R@10", "R@20", "MRR@10", "p50ms", "p95ms")
		byType := map[string][]eval.Score{"all": scores}
		noAnswer, returned := 0, 0
		for _, s := range scores {
			byType[s.Type] = append(byType[s.Type], s)
			if s.NoAnswer {
				noAnswer++
				if s.Returned > 0 {
					returned++
				}
			}
		}
		for _, typ := range sortedKeys(byType) {
			var ans []eval.Score
			var lat []float64
			for _, s := range byType[typ] {
				lat = append(lat, s.LatencyMS)
				if !s.NoAnswer {
					ans = append(ans, s)
				}
			}
			fmt.Fprintf(w, "%-12s %4d", typ, len(ans))
			for _, m := range evalMetrics {
				fmt.Fprintf(w, " %6.3f", eval.Mean(column(ans, m)))
			}
			fmt.Fprintf(w, " %8.1f %8.1f\n", eval.Percentile(lat, 50), eval.Percentile(lat, 95))
		}
		fmt.Fprintf(w, "no-answer queries: %d (%d returned hits)\n\n", noAnswer, returned)
	}
}

func column(scores []eval.Score, m evalMetric) []float64 {
	xs := make([]float64, len(scores))
	for i, s := range scores {
		xs[i] = m.get(s)
	}
	return xs
}

func printEvalCompare(w *strings.Builder, prev, cur evalReport) {
	for _, mode := range sortedKeys(cur.Modes) {
		old := map[string]eval.Score{}
		for _, s := range prev.Modes[mode] {
			old[s.ID] = s
		}
		fmt.Fprintf(w, "compare %s (change vs baseline, paired bootstrap 95%% CI)\n", mode)
		for _, m := range evalMetrics {
			var diffs []float64
			for _, s := range cur.Modes[mode] {
				if o, ok := old[s.ID]; ok && !s.NoAnswer {
					diffs = append(diffs, m.get(s)-m.get(o))
				}
			}
			lo, hi := eval.BootstrapCI(diffs, 2000, 1)
			verdict := "no significant change"
			switch {
			case lo > 0:
				verdict = "gain"
			case hi < 0:
				verdict = "loss"
			}
			fmt.Fprintf(w, "  %-7s %+.3f [%+.3f, %+.3f] n=%d %s\n", m.name, eval.Mean(diffs), lo, hi, len(diffs), verdict)
		}
	}
}
