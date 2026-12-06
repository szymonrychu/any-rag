// Package eval scores a search ranking against gold line spans.
package eval

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"slices"
)

// Gold is a relevant line span of one document.
type Gold struct {
	Path      string `json:"path"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
}

// Case is one labelled query; an empty Gold marks a no-answer query.
type Case struct {
	ID    string `json:"id"`
	Query string `json:"query"`
	Type  string `json:"type"`
	Gold  []Gold `json:"gold"`
}

// Hit is one ranked result span.
type Hit struct {
	Path      string
	StartLine int
	EndLine   int
}

// Score is the metrics of one query in one mode. Metrics are omitted for
// no-answer queries; Returned counts what they got anyway.
type Score struct {
	ID        string  `json:"id"`
	Type      string  `json:"type"`
	NoAnswer  bool    `json:"no_answer,omitempty"`
	Returned  int     `json:"returned"`
	Recall5   float64 `json:"recall5"`
	Recall10  float64 `json:"recall10"`
	Recall20  float64 `json:"recall20"`
	MRR10     float64 `json:"mrr10"`
	LatencyMS float64 `json:"latency_ms"`
}

// Load reads cases from JSON lines, skipping blank lines.
func Load(r io.Reader) ([]Case, error) {
	var cases []Case
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 1<<20)
	for n := 1; sc.Scan(); n++ {
		if len(sc.Bytes()) == 0 {
			continue
		}
		var c Case
		if err := json.Unmarshal(sc.Bytes(), &c); err != nil {
			return nil, fmt.Errorf("line %d: %w", n, err)
		}
		cases = append(cases, c)
	}
	return cases, sc.Err()
}

func overlaps(h Hit, g Gold) bool {
	return h.Path == g.Path && h.StartLine <= g.EndLine && g.StartLine <= h.EndLine
}

// ScoreQuery scores a ranking. Recall@k is the share of gold spans overlapped
// by a hit in the top k; MRR@10 is 1/rank of the first relevant hit.
func ScoreQuery(c Case, hits []Hit, latencyMS float64) Score {
	s := Score{ID: c.ID, Type: c.Type, NoAnswer: len(c.Gold) == 0, Returned: len(hits), LatencyMS: latencyMS}
	if s.NoAnswer {
		return s
	}
	recall := func(k int) float64 {
		found := 0
		for _, g := range c.Gold {
			if slices.ContainsFunc(hits[:min(k, len(hits))], func(h Hit) bool { return overlaps(h, g) }) {
				found++
			}
		}
		return float64(found) / float64(len(c.Gold))
	}
	s.Recall5, s.Recall10, s.Recall20 = recall(5), recall(10), recall(20)
	for i, h := range hits[:min(10, len(hits))] {
		if slices.ContainsFunc(c.Gold, func(g Gold) bool { return overlaps(h, g) }) {
			s.MRR10 = 1 / float64(i+1)
			break
		}
	}
	return s
}

// Mean averages xs; it is 0 for none.
func Mean(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	t := 0.0
	for _, x := range xs {
		t += x
	}
	return t / float64(len(xs))
}

// Percentile returns the nearest-rank p-th percentile (0..100) of xs.
func Percentile(xs []float64, p float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := slices.Sorted(slices.Values(xs))
	return s[max(0, int(float64(len(s))*p/100+0.5)-1)]
}

// BootstrapCI returns the paired bootstrap 95% confidence interval of the
// mean of per-query differences. A gain counts only if the interval excludes 0.
// The seed makes it deterministic.
func BootstrapCI(diffs []float64, iters int, seed uint64) (lo, hi float64) {
	if len(diffs) == 0 {
		return 0, 0
	}
	rng := rand.New(rand.NewPCG(seed, seed))
	means := make([]float64, iters)
	for i := range means {
		t := 0.0
		for range diffs {
			t += diffs[rng.IntN(len(diffs))]
		}
		means[i] = t / float64(len(diffs))
	}
	return Percentile(means, 2.5), Percentile(means, 97.5)
}
