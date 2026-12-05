package sync_test

import (
	"bytes"
	"errors"
	"io"
	"slices"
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
