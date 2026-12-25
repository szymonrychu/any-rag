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
	"math"
	"path"
	"strings"
	"time"

	"github.com/szymonrychu/any-rag/internal/rag"
)

// Format is the record format version carried by every manifest.
const Format = 2

// Record types.
const (
	TypeManifest  = "manifest"
	TypeDocument  = "document"
	TypeTombstone = "tombstone"
	TypeEmbedding = "embedding"
	// TypeLinks carries the edges touching the document at Path, unlinked ones included.
	TypeLinks = "links"
)

// LinkRef is one edge of a links record, which carries every readable edge
// touching its document in both directions; Deleted marks an unlinked edge.
type LinkRef struct {
	From     rag.DocRef `json:"from"`
	To       rag.DocRef `json:"to"`
	Relation string     `json:"relation"`
	Origin   string     `json:"origin,omitempty"`
	Deleted  bool       `json:"deleted,omitempty"`
	// UpdatedAt is the edge's last state change; apply takes an entry only
	// when it is newer than the local edge (last writer wins).
	UpdatedAt time.Time `json:"updated_at"`
}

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
	ContentHash string `json:"content_hash,omitempty"`
	ParentHash  string `json:"parent_hash,omitempty"`
	// Ancestors (documents and tombstones) are the sender's earlier content
	// hashes of the document since the cursor: a receiver holding any of them
	// (or ParentHash) is behind the sender, not diverged from it.
	Ancestors   []string       `json:"ancestors,omitempty"`
	Origin      rag.InstanceID `json:"origin,omitempty"`
	UpdatedAt   *time.Time     `json:"updated_at,omitempty"`
	FrontMatter map[string]any `json:"front_matter,omitempty"`
	Content     string         `json:"content,omitempty"`
	// Meta, InternalMeta and MetaUpdatedAt are the sender's out-of-band maps
	// and the time of its last change of either; apply replaces both maps
	// only when MetaUpdatedAt is newer than the local one (last writer wins).
	Meta          map[string]string `json:"meta,omitempty"`
	InternalMeta  map[string]string `json:"internal_meta,omitempty"`
	MetaUpdatedAt *time.Time        `json:"meta_updated_at,omitempty"`
	// Groups are informative: the receiver stamps its own from its rules.
	ReadGroups  []string `json:"read_groups,omitempty"`
	WriteGroups []string `json:"write_groups,omitempty"`

	// links (with Path): every edge touching the document, empty when none
	Links []LinkRef `json:"links,omitempty"`

	// embedding
	ChunkHash string `json:"chunk_hash,omitempty"`
	Window    int    `json:"window,omitempty"`
	Vector    string `json:"vector,omitempty"`
	// StartByte and EndByte are the bytes of the chunk text the vector stands
	// for; both absent means the whole chunk.
	StartByte int `json:"start_byte,omitempty"`
	EndByte   int `json:"end_byte,omitempty"`
}

// Encode appends the record as one line.
func Encode(w io.Writer, r Record) error { return json.NewEncoder(w).Encode(r) }

// Parsing limits: a bundle or record stream is untrusted input. They sit
// above the 64 MiB compressed upload cap of the HTTP API.
const (
	// MaxLineBytes caps one NDJSON record line (a document record carries its
	// whole content).
	MaxLineBytes = 16 << 20
	// MaxEntryBytes caps the decompressed size of one bundle file.
	MaxEntryBytes = 512 << 20
	// MaxBundleFiles caps the number of tar entries (headers) in one bundle.
	MaxBundleFiles = 256
	// MaxTotalBytes caps the decompressed size of a whole bundle.
	MaxTotalBytes = 1 << 30
)

// Limits bounds what ReadBundle and the Decoder accept.
type Limits struct {
	LineBytes  int
	EntryBytes int64
	// Files caps every tar entry, whatever its type or name.
	Files int
	// TotalBytes caps the decompressed bytes of the whole archive.
	TotalBytes int64
}

// DefaultLimits is what NewDecoder and ReadBundle apply.
var DefaultLimits = Limits{LineBytes: MaxLineBytes, EntryBytes: MaxEntryBytes, Files: MaxBundleFiles, TotalBytes: MaxTotalBytes}

// Decoder reads records; an unknown record type or manifest format is an error.
type Decoder struct {
	s       *bufio.Scanner
	maxLine int
}

// NewDecoder reads NDJSON records from r, lines up to DefaultLimits.LineBytes.
func NewDecoder(r io.Reader) *Decoder { return NewDecoderLimit(r, DefaultLimits.LineBytes) }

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
	case TypeDocument, TypeTombstone, TypeEmbedding, TypeLinks:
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

// BundleWriter streams a .tar.gz bundle, one NDJSON file per collection.
type BundleWriter struct {
	gz *gzip.Writer
	tw *tar.Writer
}

// NewBundleWriter starts a bundle on w.
func NewBundleWriter(w io.Writer) *BundleWriter {
	gz := gzip.NewWriter(w)
	return &BundleWriter{gz: gz, tw: tar.NewWriter(gz)}
}

// Add writes the file for a collection; the tar format needs its size up front.
func (b *BundleWriter) Add(name string, size int64, r io.Reader) error {
	if err := b.tw.WriteHeader(&tar.Header{Name: name + BundleExt, Mode: 0o600, Size: size}); err != nil {
		return err
	}
	_, err := io.Copy(b.tw, r)
	return err
}

// Close finishes the archive; it does not close the underlying writer.
func (b *BundleWriter) Close() error { return errors.Join(b.tw.Close(), b.gz.Close()) }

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
	tr := tar.NewReader(&capReader{r: gz, left: lim.TotalBytes})
	files := 0
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("bundle: %w", err)
		}
		if files++; files > lim.Files {
			return fmt.Errorf("bundle: more than %d files", lim.Files)
		}
		if h.Typeflag != tar.TypeReg || !strings.HasSuffix(h.Name, BundleExt) {
			continue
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

// Capped fails a read once more than n bytes have come from r (an untrusted
// record stream, such as a remote change feed).
func Capped(r io.Reader, n int64) io.Reader { return &capReader{r: r, left: n} }

// capReader fails once more than left bytes have been read, so entries the
// bundle reader skips cannot decompress without bound.
type capReader struct {
	r    io.Reader
	left int64
}

func (c *capReader) Read(p []byte) (int, error) {
	if int64(len(p)) > c.left+1 {
		p = p[:c.left+1]
	}
	n, err := c.r.Read(p)
	if int64(n) > c.left {
		return int(c.left), errTotal
	}
	c.left -= int64(n)
	return n, err
}

var errTotal = errors.New("exceeds the total size limit")
