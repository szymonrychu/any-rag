// Package sync is the wire format of sync records (NDJSON, plan 2.9) and the
// .tar.gz bundle that carries one file of records per collection. It knows
// nothing of stores or engines.
package sync

import (
	"archive/tar"
	"compress/gzip"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/szymonrychu/any-rag/internal/rag"
)

// Format is the record format version carried by every manifest.
const Format = 1

// Record types.
const (
	TypeManifest  = "manifest"
	TypeDocument  = "document"
	TypeTombstone = "tombstone"
	TypeEmbedding = "embedding"
)

// Record is one NDJSON line. The type selects which fields are set.
type Record struct {
	Type string `json:"type"`

	// manifest
	Format     int            `json:"format,omitempty"`
	Source     rag.InstanceID `json:"source,omitempty"`
	Tenant     rag.TenantID   `json:"tenant,omitempty"`
	Collection string         `json:"collection,omitempty"`
	Counts     map[string]int `json:"counts,omitempty"`
	Cursor     int64          `json:"cursor,omitempty"`

	// manifest and embedding
	SpaceKey string `json:"space_key,omitempty"`

	// document and tombstone
	Path       string     `json:"path,omitempty"`
	DocumentID string     `json:"document_id,omitempty"`
	Version    int64      `json:"version,omitempty"`
	DeletedAt  *time.Time `json:"deleted_at,omitempty"`

	// document
	ContentHash string         `json:"content_hash,omitempty"`
	ParentHash  string         `json:"parent_hash,omitempty"`
	Origin      rag.InstanceID `json:"origin,omitempty"`
	UpdatedAt   *time.Time     `json:"updated_at,omitempty"`
	FrontMatter map[string]any `json:"front_matter,omitempty"`
	Content     string         `json:"content,omitempty"`
	// Groups are informative: the receiver stamps its own from its rules.
	ReadGroups  []string `json:"read_groups,omitempty"`
	WriteGroups []string `json:"write_groups,omitempty"`

	// embedding
	ChunkHash string `json:"chunk_hash,omitempty"`
	Window    int    `json:"window,omitempty"`
	Vector    string `json:"vector,omitempty"`
}

// Encode appends the record as one line.
func Encode(w io.Writer, r Record) error { return json.NewEncoder(w).Encode(r) }

// Decoder reads records; an unknown record type or manifest format is an error.
type Decoder struct{ d *json.Decoder }

// NewDecoder reads NDJSON records from r.
func NewDecoder(r io.Reader) *Decoder { return &Decoder{json.NewDecoder(r)} }

// Next returns the next record, io.EOF at the end.
func (d *Decoder) Next() (Record, error) {
	var r Record
	if err := d.d.Decode(&r); err != nil {
		return Record{}, err
	}
	switch r.Type {
	case TypeManifest:
		if r.Format != Format {
			return Record{}, fmt.Errorf("sync format %d is not supported (want %d)", r.Format, Format)
		}
	case TypeDocument, TypeTombstone, TypeEmbedding:
	default:
		return Record{}, fmt.Errorf("unknown sync record type %q", r.Type)
	}
	return r, nil
}

// EncodeVector is the embedding record encoding: base64 of little-endian float32.
func EncodeVector(v []float32) string {
	b := make([]byte, 4*len(v))
	for i, f := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(f))
	}
	return base64.StdEncoding.EncodeToString(b)
}

// DecodeVector reverses EncodeVector.
func DecodeVector(s string) ([]float32, error) {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(b)%4 != 0 {
		return nil, errors.New("embedding vector is not base64 float32")
	}
	v := make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return v, nil
}

// BundleExt is the suffix of a bundle's record files.
const BundleExt = ".ndjson"

// WriteBundle writes a .tar.gz with one NDJSON file per collection.
func WriteBundle(w io.Writer, files map[string][]byte) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		data := files[name]
		if err := tw.WriteHeader(&tar.Header{Name: name + BundleExt, Mode: 0o600, Size: int64(len(data))}); err != nil {
			return err
		}
		if _, err := tw.Write(data); err != nil {
			return err
		}
	}
	return errors.Join(tw.Close(), gz.Close())
}

// ReadBundle calls f with the records of each file of a bundle, in archive order.
func ReadBundle(r io.Reader, f func(name string, records io.Reader) error) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("bundle: %w", err)
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("bundle: %w", err)
		}
		if h.Typeflag != tar.TypeReg || !strings.HasSuffix(h.Name, BundleExt) {
			continue
		}
		if err := f(strings.TrimSuffix(path.Base(h.Name), BundleExt), tr); err != nil {
			return err
		}
	}
}
