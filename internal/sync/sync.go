// Package sync is the wire format of sync records (NDJSON, plan 2.9) and the
// .tar.gz bundle that carries one file of records per collection. It knows
// nothing of stores or engines.
package sync

import (
	"archive/tar"
	"bufio"
	"bytes"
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

// Parsing limits: a bundle or record stream is untrusted input.
const (
	// MaxLineBytes caps one NDJSON record line (a document record carries its
	// whole content).
	MaxLineBytes = 64 << 20
	// MaxEntryBytes caps the decompressed size of one bundle file.
	MaxEntryBytes = 1 << 30
	// MaxBundleFiles caps the number of record files in one bundle.
	MaxBundleFiles = 1024
)

// Limits bounds what ReadBundle and the Decoder accept.
type Limits struct {
	LineBytes  int
	EntryBytes int64
	Files      int
}

// DefaultLimits is what NewDecoder and ReadBundle apply.
var DefaultLimits = Limits{LineBytes: MaxLineBytes, EntryBytes: MaxEntryBytes, Files: MaxBundleFiles}

// Decoder reads records; an unknown record type or manifest format is an error.
type Decoder struct {
	s       *bufio.Scanner
	maxLine int
}

// NewDecoder reads NDJSON records from r, lines up to MaxLineBytes.
func NewDecoder(r io.Reader) *Decoder { return NewDecoderLimit(r, MaxLineBytes) }

// NewDecoderLimit is NewDecoder with a custom line length cap.
func NewDecoderLimit(r io.Reader, maxLine int) *Decoder {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 0, min(maxLine, 64<<10)), maxLine)
	return &Decoder{s: s, maxLine: maxLine}
}

// Next returns the next record, io.EOF at the end.
func (d *Decoder) Next() (Record, error) {
	var r Record
	for {
		if !d.s.Scan() {
			if err := d.s.Err(); errors.Is(err, bufio.ErrTooLong) {
				return Record{}, fmt.Errorf("sync record line exceeds %d bytes", d.maxLine)
			} else if err != nil {
				return Record{}, err
			}
			return Record{}, io.EOF
		}
		if len(bytes.TrimSpace(d.s.Bytes())) > 0 {
			break
		}
	}
	if err := json.Unmarshal(d.s.Bytes(), &r); err != nil {
		return Record{}, fmt.Errorf("sync record: %w", err)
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

// ReadBundle calls f with the records of each file of a bundle, in archive
// order, within DefaultLimits.
func ReadBundle(r io.Reader, f func(name string, records io.Reader) error) error {
	return ReadBundleLimit(r, DefaultLimits, f)
}

// ReadBundleLimit is ReadBundle with explicit limits.
func ReadBundleLimit(r io.Reader, lim Limits, f func(name string, records io.Reader) error) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("bundle: %w", err)
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	files := 0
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
		if files++; files > lim.Files {
			return fmt.Errorf("bundle: more than %d files", lim.Files)
		}
		// The tar reader yields at most h.Size bytes, so the header size is the cap.
		if h.Size > lim.EntryBytes {
			return fmt.Errorf("bundle: file %q exceeds the decompressed size limit", h.Name)
		}
		name := strings.TrimSuffix(path.Base(h.Name), BundleExt)
		if err := f(name, tr); err != nil {
			return err
		}
	}
}
