package backup_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/szymonrychu/any-rag/internal/backup"
)

type entry struct{ name, body string }

func archive(t *testing.T, es ...entry) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range es {
		if err := tw.WriteHeader(&tar.Header{Name: e.name, Mode: 0o600, Size: int64(len(e.body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(tw.Close(), gz.Close()); err != nil {
		t.Fatal(err)
	}
	return &buf
}

func manifest(tables ...backup.Table) entry {
	b, _ := json.Marshal(backup.Manifest{Format: backup.Format, Dialect: "sqlite", SchemaVersion: 7, Tables: tables})
	return entry{backup.ManifestName, string(b)}
}

func readAll(rd *backup.Reader) ([]string, error) {
	var got []string
	for {
		table, row, err := rd.Next()
		if errors.Is(err, io.EOF) {
			return got, nil
		}
		if err != nil {
			return got, err
		}
		b, _ := json.Marshal(row)
		got = append(got, table+" "+string(b))
	}
}

func TestArchiveRoundTripStreamsRowsInTableOrder(t *testing.T) {
	var buf bytes.Buffer
	w := backup.NewWriter(&buf, []string{"a", "empty", "c"})
	for _, r := range []struct {
		table string
		row   backup.Row
	}{{"a", backup.Row{"id": 1, "s": "x"}}, {"c", backup.Row{"n": nil}}, {"a", backup.Row{"id": 9007199254740993}}} {
		if err := w.Row(r.table, r.row); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Row("nope", backup.Row{}); err == nil {
		t.Error("row of an undeclared table accepted")
	}
	if err := w.Close(backup.Manifest{Dialect: "postgres", SchemaVersion: 6, InstanceID: "i1"}); err != nil {
		t.Fatal(err)
	}
	rd, err := backup.NewReader(context.Background(), &buf, backup.DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	m := rd.Manifest
	if m.Format != backup.Format || m.Dialect != "postgres" || m.SchemaVersion != 6 || m.InstanceID != "i1" ||
		len(m.Tables) != 3 || m.Tables[0] != (backup.Table{Name: "a", Rows: 2}) || m.Tables[1].Rows != 0 || m.Tables[2].Rows != 1 {
		t.Errorf("manifest = %+v", m)
	}
	got, err := readAll(rd)
	want := []string{`a {"id":1,"s":"x"}`, `a {"id":9007199254740993}`, `c {"n":null}`}
	if err != nil || strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("rows = %q, %v; want %q", got, err, want)
	}
}

func TestMalformedOrOversizedArchivesAreRejected(t *testing.T) {
	one := []backup.Table{{Name: "a", Rows: 1}}
	small := backup.Limits{LineBytes: 64, ManifestBytes: 512, Files: 3, TotalBytes: 4096}
	for name, tc := range map[string]struct {
		archive io.Reader
		lim     backup.Limits
	}{
		"not gzip":             {strings.NewReader("plain"), backup.DefaultLimits},
		"manifest not first":   {archive(t, entry{"a.ndjson", "{}\n"}, manifest(one...)), backup.DefaultLimits},
		"unknown format":       {archive(t, entry{backup.ManifestName, `{"format":99}`}), backup.DefaultLimits},
		"manifest too big":     {archive(t, entry{backup.ManifestName, `{"format":1,"dialect":"` + strings.Repeat("x", 600) + `"}`}), small},
		"wrong table entry":    {archive(t, manifest(one...), entry{"b.ndjson", "{}\n"}), backup.DefaultLimits},
		"row count mismatch":   {archive(t, manifest(one...), entry{"a.ndjson", "{}\n{}\n"}), backup.DefaultLimits},
		"missing table":        {archive(t, manifest(one...)), backup.DefaultLimits},
		"trailing entry":       {archive(t, manifest(one...), entry{"a.ndjson", "{}\n"}, entry{"x.ndjson", ""}), backup.DefaultLimits},
		"row not an object":    {archive(t, manifest(one...), entry{"a.ndjson", "[1]\n"}), backup.DefaultLimits},
		"line too long":        {archive(t, manifest(one...), entry{"a.ndjson", `{"s":"` + strings.Repeat("x", 100) + "\"}\n"}), small},
		"too many entries":     {archive(t, manifest(backup.Table{Name: "a"}, backup.Table{Name: "b"}, backup.Table{Name: "c"}), entry{"a.ndjson", ""}, entry{"b.ndjson", ""}, entry{"c.ndjson", ""}), small},
		"two values on a line": {archive(t, manifest(one...), entry{"a.ndjson", `{"a":1}{"b":2}` + "\n"}), backup.DefaultLimits},
		"trailing garbage":     {archive(t, manifest(one...), entry{"a.ndjson", `{"a":1} x` + "\n"}), backup.DefaultLimits},
		"decompression bomb":   {archive(t, manifest(one...), entry{"a.ndjson", strings.Repeat("\n", 8192) + "{}\n"}), small},
	} {
		t.Run(name, func(t *testing.T) {
			rd, err := backup.NewReader(context.Background(), tc.archive, tc.lim)
			if err == nil {
				_, err = readAll(rd)
			}
			if err == nil {
				t.Fatal("archive accepted")
			}
		})
	}
}

func TestExportRefusesALineTheImportLimitWouldReject(t *testing.T) {
	var buf bytes.Buffer
	w := backup.NewWriter(&buf, []string{"a"}, backup.WithLineLimit(100))
	defer func() { _ = w.Abort() }()
	if err := w.Row("a", backup.Row{"s": "small"}); err != nil {
		t.Fatal(err)
	}
	err := w.Row("a", backup.Row{"id": "chunk-7", "s": strings.Repeat("x", 200)})
	if err == nil || !strings.Contains(err.Error(), "import limit") || !strings.Contains(err.Error(), "table a") || !strings.Contains(err.Error(), "id=chunk-7") {
		t.Fatalf("oversized row error = %v", err)
	}
}

// HTML characters stay single bytes, so escaping cannot push a row that fits
// the import limit over it.
func TestRowsAreNotHTMLEscaped(t *testing.T) {
	var buf bytes.Buffer
	w := backup.NewWriter(&buf, []string{"a"}, backup.WithLineLimit(30))
	defer func() { _ = w.Abort() }()
	if err := w.Row("a", backup.Row{"s": "<<<<&&&&>>>>"}); err != nil {
		t.Fatalf("row of 12 html characters under a 30 byte limit: %v", err)
	}
}

func TestSpoolsLandInTheChosenDirectory(t *testing.T) {
	dir := t.TempDir()
	w := backup.NewWriter(&bytes.Buffer{}, []string{"a"}, backup.WithSpoolDir(dir))
	if err := w.Row("a", backup.Row{"id": 1}); err != nil {
		t.Fatal(err)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 1 {
		t.Errorf("spool files in dir = %d, want 1", len(ents))
	}
	if err := w.Abort(); err != nil {
		t.Fatal(err)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Errorf("spool files left after Abort = %d", len(ents))
	}
}

func TestRowWithTrailingWhitespaceIsAccepted(t *testing.T) {
	rd, err := backup.NewReader(context.Background(), archive(t, manifest(backup.Table{Name: "a", Rows: 1}), entry{"a.ndjson", "{\"a\":1}  \t\r\n"}), backup.DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := readAll(rd); err != nil || len(got) != 1 {
		t.Fatalf("rows = %v, %v", got, err)
	}
}

type failAfter struct {
	r   io.Reader
	err error
}

func (f *failAfter) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if errors.Is(err, io.EOF) {
		return n, f.err
	}
	return n, err
}

func TestFormatErrorsAreMarkedAndReadErrorsAreNot(t *testing.T) {
	one := []backup.Table{{Name: "a", Rows: 1}}
	for name, a := range map[string]io.Reader{
		"not gzip":    strings.NewReader("plain"),
		"bad row":     archive(t, manifest(one...), entry{"a.ndjson", "[1]\n"}),
		"bad content": archive(t, entry{backup.ManifestName, "{"}),
	} {
		rd, err := backup.NewReader(context.Background(), a, backup.DefaultLimits)
		if err == nil {
			_, err = readAll(rd)
		}
		if !errors.Is(err, backup.ErrFormat) {
			t.Errorf("%s: error = %v, want ErrFormat", name, err)
		}
	}
	// a truncated archive whose source then fails with an I/O error
	full := archive(t, manifest(one...), entry{"a.ndjson", "{}\n"}).Bytes()
	eio := errors.New("input/output error")
	rd, err := backup.NewReader(context.Background(), &failAfter{r: bytes.NewReader(full[:len(full)/2]), err: eio}, backup.DefaultLimits)
	if err == nil {
		_, err = readAll(rd)
	}
	if !errors.Is(err, eio) || errors.Is(err, backup.ErrFormat) {
		t.Errorf("source error = %v, want the I/O error and not ErrFormat", err)
	}
}

func TestReaderStopsWhenContextIsCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var rows strings.Builder
	for range 100 {
		rows.WriteString("{}\n")
	}
	rd, err := backup.NewReader(ctx, archive(t, manifest(backup.Table{Name: "a", Rows: 100}), entry{"a.ndjson", rows.String()}), backup.DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := rd.Next(); err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, _, err := rd.Next(); !errors.Is(err, context.Canceled) || errors.Is(err, backup.ErrFormat) {
		t.Fatalf("Next after cancel = %v, want context.Canceled", err)
	}
}

func TestWriterStopsAndRemovesSpoolsWhenContextIsCancelled(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	w := backup.NewWriter(&bytes.Buffer{}, []string{"a", "b"}, backup.WithSpoolDir(dir), backup.WithContext(ctx))
	if err := w.Row("a", backup.Row{"id": 1}); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := w.Row("a", backup.Row{"id": 2}); !errors.Is(err, context.Canceled) {
		t.Errorf("Row after cancel = %v, want context.Canceled", err)
	}
	if err := w.Close(backup.Manifest{}); !errors.Is(err, context.Canceled) {
		t.Errorf("Close after cancel = %v, want context.Canceled", err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("spool files left behind: %v", left)
	}
}

// cancelAfter cancels once more than n bytes were written.
type cancelAfter struct {
	n      int
	cancel context.CancelFunc
	got    int
}

func (c *cancelAfter) Write(p []byte) (int, error) {
	c.got += len(p)
	if c.got > c.n {
		c.cancel()
	}
	return len(p), nil
}

func TestCloseStopsACopyInProgressWhenContextIsCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	out := &cancelAfter{n: 1024, cancel: cancel}
	w := backup.NewWriter(out, []string{"a"}, backup.WithSpoolDir(t.TempDir()), backup.WithContext(ctx))
	blob := make([]byte, 1<<20)
	if _, err := rand.Read(blob); err != nil {
		t.Fatal(err)
	}
	if err := w.Row("a", backup.Row{"id": 1, "blob": hex.EncodeToString(blob)}); err != nil {
		t.Fatal(err)
	}
	// One table, so the per-table check is passed before the copy starts:
	// only the reader wrapped around the spool can stop it.
	if err := w.Close(backup.Manifest{}); !errors.Is(err, context.Canceled) {
		t.Errorf("Close with a context cancelled mid-copy = %v, want context.Canceled", err)
	}
}
