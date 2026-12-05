package engine

import (
	"bytes"
	"context"
	"errors"
	"io"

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
	files := map[string][]byte{}
	for _, name := range names {
		rc, err := e.Changes(ctx, p, rag.ChangesRequest{Collection: name})
		if err != nil {
			return nil, err
		}
		files[name], err = io.ReadAll(rc)
		if err := errors.Join(err, rc.Close()); err != nil {
			return nil, err
		}
	}
	var buf bytes.Buffer
	if err := sync.WriteBundle(&buf, files); err != nil {
		return nil, err
	}
	_, err := w.Write(buf.Bytes())
	return names, err
}

// ImportBundle applies each file of a bundle through Apply.
func (e *Engine) ImportBundle(ctx context.Context, p rag.Principal, r io.Reader, opt rag.ApplyOptions) (map[string]rag.ApplyReport, error) {
	reports := map[string]rag.ApplyReport{}
	err := sync.ReadBundle(r, func(name string, recs io.Reader) error {
		rep, err := e.Apply(ctx, p, io.NopCloser(recs), opt)
		reports[name] = rep
		return err
	})
	if err != nil {
		return nil, err
	}
	return reports, nil
}
