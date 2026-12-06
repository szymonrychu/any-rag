// Package backup is the full-backup archive format: a .tar.gz holding
// manifest.json first, then one NDJSON file of raw rows per table, in the
// manifest's table order. It knows nothing of stores or engines; rows are
// column name to JSON value maps the store writes and reads.
package backup

import (
	"archive/tar"
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/szymonrychu/any-rag/internal/sync"
)

// Format is the archive format version this binary writes and reads.
const Format = 1

// ManifestName is the first entry of every archive; table files end in Ext.
const (
	ManifestName = "manifest.json"
	Ext          = ".ndjson"
)

// ErrFormat marks an archive that is malformed or over its limits. Read
// errors of the source and context cancellation never carry it.
var ErrFormat = errors.New("invalid backup archive")

// Row is one table row: column name to its portable JSON value (numbers
// decode as json.Number).
type Row = map[string]any

// Manifest describes an archive.
type Manifest struct {
	Format int `json:"format"`
	// Dialect and SchemaVersion name the source database and its migration.
	Dialect       string    `json:"dialect"`
	SchemaVersion int64     `json:"schema_version"`
	InstanceID    string    `json:"instance_id"`
	CreatedAt     time.Time `json:"created_at"`
	// Tables lists every table in restore order with its row count.
	Tables []Table `json:"tables"`
}

// Table is one table of the manifest.
type Table struct {
	Name string `json:"name"`
	Rows int64  `json:"rows"`
}

// Limits bound what a Reader accepts: an archive is untrusted input. Rows are
// streamed, so memory is bounded by one line; the totals bound disk and time.
type Limits struct {
	LineBytes     int
	ManifestBytes int64
	// Files caps every tar entry, whatever its type or name.
	Files int
	// TotalBytes caps the decompressed bytes of the whole archive.
	TotalBytes int64
}

// DefaultLimits allow realistic full backups: a line carries one document's
// whole Markdown (ingest accepts files up to 32 MiB) or one vector.
var DefaultLimits = Limits{LineBytes: 64 << 20, ManifestBytes: 1 << 20, Files: 64, TotalBytes: 1 << 40}

// Writer spools rows to one temp file per table (tar needs each entry's size
// up front) and writes the archive on Close.
type Writer struct {
	out     io.Writer
	tables  []Table
	spools  map[string]*spool
	dir     string
	lineMax int
	ctx     context.Context
}

// WriterOption customises NewWriter.
type WriterOption func(*Writer)

// WithSpoolDir spools table data in dir instead of os.TempDir.
func WithSpoolDir(dir string) WriterOption { return func(w *Writer) { w.dir = dir } }

// WithLineLimit fails Row on a line longer than n bytes (default
// DefaultLimits.LineBytes, what import accepts), so a written archive is
// always importable.
func WithLineLimit(n int) WriterOption { return func(w *Writer) { w.lineMax = n } }

// WithContext makes Row and Close stop with ctx's error once it is done.
func WithContext(ctx context.Context) WriterOption { return func(w *Writer) { w.ctx = ctx } }

type spool struct {
	f   *os.File
	buf *bufio.Writer
}

// NewWriter starts an archive of the named tables, in restore order.
func NewWriter(out io.Writer, tables []string, opts ...WriterOption) *Writer {
	w := &Writer{out: out, spools: map[string]*spool{}, lineMax: DefaultLimits.LineBytes, ctx: context.Background()}
	for _, o := range opts {
		o(w)
	}
	for _, t := range tables {
		w.tables = append(w.tables, Table{Name: t})
	}
	return w
}

// Row appends a row to its table.
func (w *Writer) Row(table string, row Row) error {
	if err := w.ctx.Err(); err != nil {
		return err
	}
	i := w.index(table)
	if i < 0 {
		return fmt.Errorf("backup: table %q is not in the archive", table)
	}
	sp := w.spools[table]
	if sp == nil {
		f, err := os.CreateTemp(w.dir, "any-rag-backup-*"+Ext)
		if err != nil {
			return err
		}
		sp = &spool{f: f, buf: bufio.NewWriter(f)}
		w.spools[table] = sp
	}
	// Without HTML escaping a line is as small as JSON allows; the check
	// keeps an archive from being written that import would refuse.
	var line bytes.Buffer
	enc := json.NewEncoder(&line)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(row); err != nil {
		return err
	}
	if line.Len() > w.lineMax {
		return fmt.Errorf("backup: row %s of table %s is %d bytes, over the %d byte import limit", rowKey(row), table, line.Len(), w.lineMax)
	}
	w.tables[i].Rows++
	_, err := sp.buf.Write(line.Bytes())
	return err
}

// keyColumns are the columns that identify a row across the backup tables.
var keyColumns = []string{"id", "seq", "singleton", "tenant_id", "collection_id", "document_id", "ordinal", "group_name", "mode", "from_doc", "to_doc", "relation", "space_id", "chunk_hash", "window", "remote_url", "collection"}

// rowKey names a row by its identifying columns, for error messages.
func rowKey(row Row) string {
	var parts []string
	for _, c := range keyColumns {
		if v, ok := row[c]; ok {
			parts = append(parts, fmt.Sprintf("%s=%v", c, v))
		}
	}
	if len(parts) == 0 {
		return "(no key)"
	}
	return strings.Join(parts, " ")
}

func (w *Writer) index(table string) int {
	for i, t := range w.tables {
		if t.Name == table {
			return i
		}
	}
	return -1
}

// Tables returns the tables with the rows written so far.
func (w *Writer) Tables() []Table { return append([]Table(nil), w.tables...) }

// Close writes manifest.json (m with the table counts) and every table file,
// then removes the spool files. It does not close the underlying writer.
func (w *Writer) Close(m Manifest) (err error) {
	defer func() { err = errors.Join(err, w.Abort()) }()
	m.Format, m.Tables = Format, w.tables
	head, err := json.Marshal(m)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(w.out)
	tw := tar.NewWriter(gz)
	if err := add(tw, ManifestName, int64(len(head)), bytes.NewReader(head)); err != nil {
		return err
	}
	for _, t := range w.tables {
		if err := w.ctx.Err(); err != nil {
			return err
		}
		if err := w.addTable(tw, t.Name); err != nil {
			return err
		}
	}
	return errors.Join(tw.Close(), gz.Close())
}

func (w *Writer) addTable(tw *tar.Writer, name string) error {
	sp := w.spools[name]
	if sp == nil {
		return add(tw, name+Ext, 0, strings.NewReader(""))
	}
	if err := sp.buf.Flush(); err != nil {
		return err
	}
	size, err := sp.f.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	if _, err := sp.f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return add(tw, name+Ext, size, &ctxReader{ctx: w.ctx, r: sp.f})
}

// Abort removes the spool files without writing an archive.
func (w *Writer) Abort() error {
	var errs []error
	for _, sp := range w.spools {
		errs = append(errs, sp.f.Close(), os.Remove(sp.f.Name()))
	}
	w.spools = map[string]*spool{}
	return errors.Join(errs...)
}

// ctxReader fails a read once ctx is done, so a long copy stops.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

func add(tw *tar.Writer, name string, size int64, r io.Reader) error {
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: size, Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	_, err := io.Copy(tw, r)
	return err
}

// Reader streams the rows of an archive, table by table in manifest order.
type Reader struct {
	Manifest Manifest
	lim      Limits
	ctx      context.Context
	src      *source
	tr       *tar.Reader
	gz       *gzip.Reader
	files    int
	next     int // index of the next manifest table to open
	table    string
	want     int64
	got      int64
	rows     *bufio.Scanner
}

// source remembers the first error the underlying reader or ctx produced, so
// a failed read is told apart from a malformed archive.
type source struct {
	ctx context.Context
	r   io.Reader
	err error
}

func (s *source) Read(p []byte) (int, error) {
	if err := s.ctx.Err(); err != nil {
		s.err = cmp.Or(s.err, err)
		return 0, err
	}
	n, err := s.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		s.err = cmp.Or(s.err, err)
	}
	return n, err
}

// fail marks err as an archive format error unless the source or ctx caused it.
func (rd *Reader) fail(err error) error {
	switch {
	case err == nil || errors.Is(err, io.EOF):
		return err
	case rd.src.err != nil:
		return fmt.Errorf("backup: %w", rd.src.err)
	case rd.ctx.Err() != nil:
		return rd.ctx.Err()
	case errors.Is(err, ErrFormat):
		return err
	}
	return fmt.Errorf("%w: %v", ErrFormat, err)
}

// NewReader reads the manifest, which must be the first entry, within lim.
// Reads stop with ctx's error once it is done.
func NewReader(ctx context.Context, r io.Reader, lim Limits) (*Reader, error) {
	rd := &Reader{lim: lim, ctx: ctx, src: &source{ctx: ctx, r: r}}
	gz, err := gzip.NewReader(rd.src)
	if err != nil {
		return nil, rd.fail(err)
	}
	rd.gz, rd.tr = gz, tar.NewReader(sync.Capped(gz, lim.TotalBytes))
	if err := rd.manifest(); err != nil {
		_ = gz.Close()
		return nil, rd.fail(err)
	}
	return rd, nil
}

func (rd *Reader) manifest() error {
	lim := rd.lim
	h, err := rd.header()
	if err != nil {
		return err
	}
	if h.Name != ManifestName {
		return fmt.Errorf("backup: first entry is %q, want %s", h.Name, ManifestName)
	}
	if h.Size > lim.ManifestBytes {
		return fmt.Errorf("backup: manifest exceeds %d bytes", lim.ManifestBytes)
	}
	if err := json.NewDecoder(rd.tr).Decode(&rd.Manifest); err != nil {
		return fmt.Errorf("backup: manifest: %w", err)
	}
	if rd.Manifest.Format != Format {
		return fmt.Errorf("backup: format %d is not supported (want %d)", rd.Manifest.Format, Format)
	}
	return nil
}

// Close releases the decompressor.
func (rd *Reader) Close() error { return rd.gz.Close() }

func (rd *Reader) header() (*tar.Header, error) {
	h, err := rd.tr.Next()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, err
		}
		return nil, fmt.Errorf("backup: %w", err)
	}
	if rd.files++; rd.files > rd.lim.Files {
		return nil, fmt.Errorf("backup: more than %d entries", rd.lim.Files)
	}
	if h.Typeflag != tar.TypeReg {
		return nil, fmt.Errorf("backup: entry %q is not a regular file", h.Name)
	}
	return h, nil
}

// Next returns the next row and its table, io.EOF after the last table. Each
// table file must follow the manifest order and hold its manifest row count.
func (rd *Reader) Next() (string, Row, error) {
	table, row, err := rd.advance()
	return table, row, rd.fail(err)
}

func (rd *Reader) advance() (string, Row, error) {
	if err := rd.ctx.Err(); err != nil {
		return "", nil, err
	}
	for {
		if rd.rows != nil {
			if row, ok, err := rd.line(); err != nil || ok {
				return rd.table, row, err
			}
			if rd.got != rd.want {
				return "", nil, fmt.Errorf("backup: table %s holds %d rows, manifest says %d", rd.table, rd.got, rd.want)
			}
			rd.rows = nil
		}
		if rd.next == len(rd.Manifest.Tables) {
			if _, err := rd.header(); !errors.Is(err, io.EOF) {
				return "", nil, errors.Join(errors.New("backup: entries after the last table"), err)
			}
			return "", nil, io.EOF
		}
		h, err := rd.header()
		if errors.Is(err, io.EOF) {
			return "", nil, fmt.Errorf("backup: archive ends before table %s", rd.Manifest.Tables[rd.next].Name)
		}
		if err != nil {
			return "", nil, err
		}
		t := rd.Manifest.Tables[rd.next]
		if h.Name != t.Name+Ext {
			return "", nil, fmt.Errorf("backup: entry %q, want %s%s", h.Name, t.Name, Ext)
		}
		rd.next++
		rd.table, rd.want, rd.got = t.Name, t.Rows, 0
		rd.rows = bufio.NewScanner(rd.tr)
		rd.rows.Buffer(make([]byte, 0, min(rd.lim.LineBytes, 64<<10)), rd.lim.LineBytes)
	}
}

// line decodes the next non-empty line of the current table.
func (rd *Reader) line() (Row, bool, error) {
	for rd.rows.Scan() {
		b := rd.rows.Bytes()
		if len(bytes.TrimSpace(b)) == 0 {
			continue
		}
		d := json.NewDecoder(bytes.NewReader(b))
		d.UseNumber()
		var row Row
		if err := d.Decode(&row); err != nil || row == nil {
			return nil, false, fmt.Errorf("backup: table %s row %d is not a JSON object", rd.table, rd.got+1)
		}
		if _, err := d.Token(); !errors.Is(err, io.EOF) {
			return nil, false, fmt.Errorf("backup: table %s row %d holds more than one JSON value", rd.table, rd.got+1)
		}
		rd.got++
		return row, true, nil
	}
	if err := rd.rows.Err(); errors.Is(err, bufio.ErrTooLong) {
		return nil, false, fmt.Errorf("backup: table %s has a line over %d bytes", rd.table, rd.lim.LineBytes)
	} else if err != nil {
		return nil, false, fmt.Errorf("backup: %w", err)
	}
	return nil, false, nil
}
