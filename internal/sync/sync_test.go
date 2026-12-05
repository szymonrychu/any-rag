package sync_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"maps"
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
	if err := writeBundle(&bundle, map[string][]byte{"notes": feed.Bytes(), "other": nil}); err != nil {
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
	small := sync.Limits{LineBytes: 64, EntryBytes: 1 << 10, Files: 2, TotalBytes: 1 << 20}
	bundle := func(files map[string][]byte) *bytes.Buffer {
		var b bytes.Buffer
		if err := writeBundle(&b, files); err != nil {
			t.Fatal(err)
		}
		return &b
	}
	noop := func(string, io.Reader) error { return nil }
	for name, tc := range map[string]struct {
		files map[string][]byte
		want  string
	}{
		"oversized entry": {map[string][]byte{"a": bytes.Repeat([]byte{0}, 1<<19)}, "size limit"},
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

// rawBundle builds a .tar.gz with arbitrary entry names, as an attacker would.
func rawBundle(t *testing.T, entries map[string]int) *bytes.Buffer {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(entries[name])}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(make([]byte, entries[name])); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(tw.Close(), gz.Close()); err != nil {
		t.Fatal(err)
	}
	return &b
}

func TestBundleBoundsSkippedEntries(t *testing.T) {
	lim := sync.Limits{LineBytes: 64, EntryBytes: 1 << 10, Files: 3, TotalBytes: 1 << 12}
	noop := func(string, io.Reader) error { return nil }
	for name, tc := range map[string]struct {
		entries map[string]int
		want    string
	}{
		"large non-ndjson entry":  {map[string]int{"big.bin": 1 << 20}, "total size limit"},
		"many non-ndjson headers": {map[string]int{"a": 0, "b": 0, "c": 0, "d": 0}, "more than 3 files"},
	} {
		err := sync.ReadBundleLimit(rawBundle(t, tc.entries), lim, noop)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}

// writeBundle builds a bundle through the production BundleWriter.
func writeBundle(w io.Writer, files map[string][]byte) error {
	bw := sync.NewBundleWriter(w)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := bw.Add(name, int64(len(files[name])), bytes.NewReader(files[name])); err != nil {
			return err
		}
	}
	return bw.Close()
}
