package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/szymonrychu/any-rag/internal/eval"
	"github.com/szymonrychu/any-rag/internal/rag"
)

// evalReport holds the per-query scores of each method set; it is what
// -o json prints and --compare reads.
type evalReport struct {
	Modes map[string][]eval.Score `json:"modes"`
}

func newEvalCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "eval -f cases.jsonl --collection <name>",
		Short: "Score search against labelled queries: Recall@5/10/20, MRR@10, latency",
		Long: `Run each query of a JSON-lines file ({"id","query","type","gold":[{"path","start_line","end_line"}]})
through the local engine in each method set and print Recall@5/10/20, MRR@10 and
p50/p95 latency per method set and query type. A hit is relevant when it has the
gold path and its line range overlaps a gold span; empty gold is a no-answer
query, only counted. --compare takes the "-o json" output of an earlier run
and adds the mean change and paired bootstrap 95% CI per metric: a gain counts
only if the CI excludes 0.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			file, _ := cmd.Flags().GetString("file")
			col, _ := cmd.Flags().GetString("collection")
			modes, _ := cmd.Flags().GetStringSlice("methods")
			basePath, _ := cmd.Flags().GetString("compare")
			if file == "" || col == "" {
				return usagef("--file and --collection are required")
			}
			sets := map[string][]rag.SearchMethod{}
			for _, m := range modes {
				for _, name := range strings.Split(m, "+") {
					if !rag.SearchMethod(name).Valid() {
						return usagef("--methods: %q is not vector, lexical or graph (join a set with +)", name)
					}
					sets[m] = append(sets[m], rag.SearchMethod(name))
				}
			}
			f, err := os.Open(file)
			if err != nil {
				return err
			}
			defer func() { _ = f.Close() }()
			cases, err := eval.Load(f)
			if err != nil {
				return fmt.Errorf("%s: %w", file, err)
			}
			var base *evalReport
			if basePath != "" {
				b, err := os.ReadFile(basePath)
				if err != nil {
					return err
				}
				if err := json.Unmarshal(b, &base); err != nil {
					return fmt.Errorf("%s: %w", basePath, err)
				}
			}
			return serve(cmd, func(ctx context.Context, svc rag.Service, p rag.Principal) (result, error) {
				rep := evalReport{Modes: map[string][]eval.Score{}}
				for _, m := range modes {
					for _, c := range cases {
						start := time.Now()
						var note string
						hits, err := svc.Search(ctx, p, rag.SearchRequest{Query: c.Query, Collections: []string{col}, Limit: 20, Methods: sets[m], Note: &note})
						if err == nil && note != "" {
							err = errors.New(note) // lexical results would be scored as this mode
						}
						if err != nil {
							return result{}, fmt.Errorf("%s (%s): %w", c.ID, m, err)
						}
						ranked := make([]eval.Span, len(hits))
						for i, h := range hits {
							ranked[i] = eval.Span{Path: h.Path, StartLine: h.Chunk.StartLine, EndLine: h.Chunk.EndLine}
						}
						ms := float64(time.Since(start).Microseconds()) / 1000
						rep.Modes[m] = append(rep.Modes[m], eval.ScoreQuery(c, ranked, ms))
					}
				}
				return result{rep, func(w io.Writer) error {
					printEval(w, rep)
					if base != nil {
						printEvalCompare(w, *base, rep)
					}
					return nil
				}}, nil
			})
		},
	}
	cmd.Flags().StringP("file", "f", "", "cases file, JSON lines (required)")
	cmd.Flags().String("collection", "", "collection to search (required)")
	cmd.Flags().StringSlice("methods", []string{"vector+lexical", "vector", "lexical"}, "method sets to run, each a +-joined set of vector, lexical, graph")
	cmd.Flags().String("compare", "", "the -o json output of an earlier run to compare against")
	return cmd
}

func printEval(w io.Writer, rep evalReport) {
	for _, mode := range slices.Sorted(maps.Keys(rep.Modes)) {
		scores := rep.Modes[mode]
		names := eval.MetricNames
		wf(w, "methods %s\n%-12s %4s %6s %6s %6s %6s %8s %8s\n", mode, "type", "n", names[0], names[1], names[2], names[3], "p50ms", "p95ms")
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
		for _, typ := range slices.Sorted(maps.Keys(byType)) {
			var lat []float64
			var cols [4][]float64
			for _, s := range byType[typ] {
				lat = append(lat, s.LatencyMS)
				if !s.NoAnswer {
					for i, v := range s.Metrics() {
						cols[i] = append(cols[i], v)
					}
				}
			}
			wf(w, "%-12s %4d", typ, len(cols[0]))
			for _, c := range cols {
				wf(w, " %6.3f", eval.Mean(c))
			}
			wf(w, " %8.1f %8.1f\n", eval.Percentile(lat, 50), eval.Percentile(lat, 95))
		}
		wf(w, "no-answer queries: %d (%d returned hits)\n\n", noAnswer, returned)
	}
}

func printEvalCompare(w io.Writer, base, cur evalReport) {
	missing := 0
	for _, mode := range slices.Sorted(maps.Keys(cur.Modes)) {
		old := map[string]eval.Score{}
		for _, s := range base.Modes[mode] {
			old[s.ID] = s
		}
		wf(w, "compare %s (change vs baseline, paired bootstrap 95%% CI)\n", mode)
		var diffs [4][]float64
		for _, s := range cur.Modes[mode] {
			o, ok := old[s.ID]
			if !ok {
				missing++
			}
			if !ok || s.NoAnswer {
				continue
			}
			om := o.Metrics()
			for i, v := range s.Metrics() {
				diffs[i] = append(diffs[i], v-om[i])
			}
		}
		for i, name := range eval.MetricNames {
			lo, hi := eval.BootstrapCI(diffs[i], 2000, 1)
			verdict := "no significant change"
			switch {
			case lo > 0:
				verdict = "gain"
			case hi < 0:
				verdict = "loss"
			}
			wf(w, "  %-7s %+.3f [%+.3f, %+.3f] n=%d %s\n", name, eval.Mean(diffs[i]), lo, hi, len(diffs[i]), verdict)
		}
	}
	if missing > 0 {
		wf(w, "baseline lacks %d query results (method set or id missing); they are not compared\n", missing)
	}
}

// wf writes a formatted report line; a failed write to the terminal has nowhere to go.
func wf(w io.Writer, format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }
