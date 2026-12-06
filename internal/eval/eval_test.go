package eval

import (
	"math"
	"strings"
	"testing"
)

func TestScoreQuery(t *testing.T) {
	c := Case{ID: "q", Gold: []Gold{{"a.md", 10, 20}, {"b.md", 1, 5}}}
	hits := []Hit{{"a.md", 21, 30}, {"b.md", 5, 9}, {"a.md", 1, 10}, {"c.md", 1, 2}, {"x", 1, 1}, {"y", 1, 1}}
	got := ScoreQuery(c, hits, 3)
	// b.md overlaps at rank 2 (line 5 touches), a.md at rank 3 (line 10 touches); a.md 21-30 does not overlap.
	want := Score{ID: "q", Returned: 6, Recall5: 1, Recall10: 1, Recall20: 1, MRR10: 0.5, LatencyMS: 3}
	if got != want {
		t.Fatalf("got %+v want %+v", got, want)
	}
	if got := ScoreQuery(c, hits[:2], 0); got.Recall5 != 0.5 || got.MRR10 != 0.5 {
		t.Fatalf("top 2: %+v", got)
	}
	if got := ScoreQuery(Case{ID: "n"}, hits, 0); !got.NoAnswer || got.Returned != 6 || got.MRR10 != 0 {
		t.Fatalf("no-answer: %+v", got)
	}
}

func TestLoad(t *testing.T) {
	cs, err := Load(strings.NewReader(`{"id":"1","query":"q","type":"nl","gold":[{"path":"a.md","start_line":1,"end_line":2}]}` + "\n\n" + `{"id":"2","query":"z","type":"nl","gold":[]}` + "\n"))
	if err != nil || len(cs) != 2 || cs[0].Gold[0].EndLine != 2 || len(cs[1].Gold) != 0 {
		t.Fatalf("%+v %v", cs, err)
	}
}

func TestBootstrapCI(t *testing.T) {
	gain := []float64{0.5, 0.25, 0.5, 0.25, 0.5, 0.5, 0.25, 0.5}
	lo, hi := BootstrapCI(gain, 1000, 1)
	lo2, hi2 := BootstrapCI(gain, 1000, 1)
	if lo != lo2 || hi != hi2 {
		t.Fatal("not deterministic")
	}
	if lo <= 0 || hi > 0.5 || math.IsNaN(lo) {
		t.Fatalf("gain CI %v %v should exclude 0", lo, hi)
	}
	if lo, hi := BootstrapCI([]float64{1, -1, 1, -1, 0, 0}, 1000, 1); lo >= 0 || hi <= 0 {
		t.Fatalf("noise CI %v %v should include 0", lo, hi)
	}
}
