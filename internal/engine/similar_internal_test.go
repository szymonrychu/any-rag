package engine

import (
	"math"
	"testing"
)

func TestFoldedVectorsStayUnderTheCap(t *testing.T) {
	vectors := make([][]float32, 10)
	for i := range vectors {
		vectors[i] = []float32{1, float32(i) / 10}
	}
	for most, want := range map[int]int{4: 4, 10: 10} {
		got := fold(vectors, most)
		if len(got) != want {
			t.Fatalf("most %d: %d vectors, want %d", most, len(got), want)
		}
		for i, v := range got {
			if n := math.Hypot(float64(v[0]), float64(v[1])); most == 4 && math.Abs(n-1) > 1e-6 {
				t.Errorf("vector %d has length %v, want 1", i, n)
			}
			if most == 10 && &v[0] != &vectors[i][0] {
				t.Errorf("vector %d changed although under the cap", i)
			}
		}
	}
}
