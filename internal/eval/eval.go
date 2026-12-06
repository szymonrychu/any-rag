// Package eval scores a search ranking against gold line spans.
package eval

import (
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"slices"
)

// Span is a line range of one document: a gold label or a ranked hit.
type Span struct {
	Path      string `json:"path"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
}

// Case is one labelled query; an empty Gold marks a no-answer query.
type Case struct {
	ID    string `json:"id"`
	Query string `json:"query"`
	Type  string `json:"type"`
	Gold  []Span `json:"gold"`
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

// MetricNames labels Score.Metrics.
var MetricNames = [4]string{"R@5", "R@10", "R@20", "MRR@10"}

// Metrics returns the scored metrics, in MetricNames order.
func (s Score) Metrics() [4]float64 { return [4]float64{s.Recall5, s.Recall10, s.Recall20, s.MRR10} }

// Load reads cases from a stream of JSON values (one per line).
func Load(r io.Reader) ([]Case, error) {
	var cases []Case
	dec := json.NewDecoder(r)
	for {
		var c Case
		if err := dec.Decode(&c); errors.Is(err, io.EOF) {
			return cases, nil
		} else if err != nil {
			return nil, err
		}
		cases = append(cases, c)
	}
}

func overlaps(h Span, g Span) bool {
	return h.Path == g.Path && h.StartLine <= g.EndLine && g.StartLine <= h.EndLine
}

// ScoreQuery scores a ranking. Recall@k is the share of gold spans overlapped
// by a hit in the top k; MRR@10 is 1/rank of the first relevant hit.
func ScoreQuery(c Case, hits []Span, latencyMS float64) Score {
	s := Score{ID: c.ID, Type: c.Type, NoAnswer: len(c.Gold) == 0, Returned: len(hits), LatencyMS: latencyMS}
	if s.NoAnswer {
		return s
	}
	recall := func(k int) float64 {
		found := 0
		for _, g := range c.Gold {
			if slices.ContainsFunc(hits[:min(k, len(hits))], func(h Span) bool { return overlaps(h, g) }) {
				found++
			}
		}
		return float64(found) / float64(len(c.Gold))
	}
	s.Recall5, s.Recall10, s.Recall20 = recall(5), recall(10), recall(20)
	for i, h := range hits[:min(10, len(hits))] {
		if slices.ContainsFunc(c.Gold, func(g Span) bool { return overlaps(h, g) }) {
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
