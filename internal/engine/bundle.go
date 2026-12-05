package engine

import (
	"context"
	"errors"
	"io"
	"os"

	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/sync"
)

// ExportBundle writes the change feeds of the named collections (all the
// principal can read when none is named) as one .tar.gz bundle.
func (e *Engine) ExportBundle(ctx context.Context, p rag.Principal, w io.Writer, names []string) ([]string, error) {
	if len(names) == 0 {
		cols, err := e.ListCollections(ctx, p)
		if err != nil {
			return nil, err
		}
		for _, c := range cols {
			names = append(names, c.Name)
		}
	}
	bw := sync.NewBundleWriter(w)
	for _, name := range names {
		if err := addCollection(ctx, e, p, bw, name); err != nil {
			return nil, err
		}
	}
	if err := bw.Close(); err != nil {
		return nil, err
	}
	return names, nil
}

// addCollection spools one collection's feed to a temp file (tar needs the
// entry size first) and copies it into the bundle, so memory stays bounded by
// one collection at a time on disk, not in RAM.
func addCollection(ctx context.Context, e *Engine, p rag.Principal, bw *sync.BundleWriter, name string) (err error) {
	rc, err := e.Changes(ctx, p, rag.ChangesRequest{Collection: name})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, rc.Close()) }()
	tmp, err := os.CreateTemp("", "any-rag-export-*.ndjson")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, tmp.Close(), os.Remove(tmp.Name())) }()
	size, err := io.Copy(tmp, rc)
	if err != nil {
		return err
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return bw.Add(name, size, tmp)
}

// ImportBundle applies each file of a bundle through Apply.
func (e *Engine) ImportBundle(ctx context.Context, p rag.Principal, r io.Reader, opt rag.ApplyOptions) (map[string]rag.ApplyReport, error) {
	reports := map[string]rag.ApplyReport{}
	err := sync.ReadBundle(r, func(name string, recs io.Reader) error {
		rep, err := e.Apply(ctx, p, io.NopCloser(recs), opt)
		reports[name] = rep
		return err
	})
	return reports, err
}
