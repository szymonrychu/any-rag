package oidcsession_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/oidcsession"
)

func TestRefreshExpiresInMayBeANumberAStringOrJSONNumber(t *testing.T) {
	for name, c := range map[string]struct {
		in   any
		want time.Duration
	}{
		"float":  {float64(1800), 30 * time.Minute},
		"number": {json.Number("1800"), 30 * time.Minute},
		"string": {"1800", 30 * time.Minute},
		"zero":   {float64(0), 0},
		"absent": {nil, 0},
		"junk":   {"soon", 0},
	} {
		if got := oidcsession.ExtraSeconds(c.in); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
}
