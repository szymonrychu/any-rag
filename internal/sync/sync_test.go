package sync_test

import (
	"bytes"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/szymonrychu/any-rag/internal/sync"
)

func TestBundleCarriesRecordsAndVectorsLosslessly(t *testing.T) {
	var feed bytes.Buffer
	vec := []float32{0.5, -1.25, 3e-8}
	for _, r := range []sync.Record{
		{Type: sync.TypeManifest, Format: sync.Format, Collection: "notes", Cursor: 7},
		{Type: sync.TypeDocument, Path: "a.md", Content: "# A\n"},
		{Type: sync.TypeEmbedding, ChunkHash: "h", Vector: sync.EncodeVector(vec)},
	} {
		if err := sync.Encode(&feed, r); err != nil {
			t.Fatal(err)
		}
	}
	var bundle bytes.Buffer
	if err := sync.WriteBundle(&bundle, map[string][]byte{"notes": feed.Bytes(), "other": nil}); err != nil {
		t.Fatal(err)
	}
	var names []string
	err := sync.ReadBundle(&bundle, func(name string, recs io.Reader) error {
		names = append(names, name)
		if name != "notes" {
			return nil
		}
		d := sync.NewDecoder(recs)
		var got []sync.Record
		for {
			r, err := d.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return err
			}
			got = append(got, r)
		}
		if len(got) != 3 || got[0].Cursor != 7 || got[1].Content != "# A\n" {
			t.Fatalf("records = %+v", got)
		}
		back, err := sync.DecodeVector(got[2].Vector)
		if err != nil || !slices.Equal(back, vec) {
			t.Fatalf("vector = %v, %v; want %v", back, err, vec)
		}
		return nil
	})
	if err != nil || !slices.Equal(names, []string{"notes", "other"}) {
		t.Fatalf("ReadBundle = %v, files %v", err, names)
	}
}

func TestDecoderRejectsUnknownFormatAndType(t *testing.T) {
	for name, line := range map[string]string{
		"future format": `{"type":"manifest","format":2}`,
		"unknown type":  `{"type":"mystery"}`,
	} {
		if _, err := sync.NewDecoder(bytes.NewBufferString(line)).Next(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestBundleLimitsFailClearly(t *testing.T) {
	small := sync.Limits{LineBytes: 64, EntryBytes: 1 << 10, Files: 2}
	bundle := func(files map[string][]byte) *bytes.Buffer {
		var b bytes.Buffer
		if err := sync.WriteBundle(&b, files); err != nil {
			t.Fatal(err)
		}
		return &b
	}
	noop := func(string, io.Reader) error { return nil }
	for name, tc := range map[string]struct {
		files map[string][]byte
		want  string
	}{
		"oversized entry": {map[string][]byte{"a": bytes.Repeat([]byte{0}, 1<<20)}, "size limit"},
		"too many files":  {map[string][]byte{"a": nil, "b": nil, "c": nil}, "more than 2 files"},
	} {
		err := sync.ReadBundleLimit(bundle(tc.files), small, noop)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
	long := `{"type":"document","path":"` + strings.Repeat("x", 200) + `"}` + "\n"
	_, err := sync.NewDecoderLimit(strings.NewReader(long), 64).Next()
	if err == nil || !strings.Contains(err.Error(), "exceeds 64 bytes") {
		t.Errorf("over-long line: err = %v", err)
	}
}
