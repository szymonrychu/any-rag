package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"

	"github.com/spf13/cobra"

	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/sync"
)

func newExportCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "export --out <bundle.tar.gz>",
		Short: "Write collections (documents, tombstones, embeddings) to a .tar.gz bundle",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out, _ := cmd.Flags().GetString("out")
			names, _ := cmd.Flags().GetStringSlice("collection")
			if out == "" {
				return usagef("--out is required")
			}
			return serve(cmd, func(ctx context.Context, svc rag.Service, p rag.Principal) (result, error) {
				if len(names) == 0 {
					cols, err := svc.ListCollections(ctx, p)
					if err != nil {
						return result{}, err
					}
					for _, c := range cols {
						names = append(names, c.Name)
					}
				}
				files := map[string][]byte{}
				for _, name := range names {
					rc, err := svc.Changes(ctx, p, rag.ChangesRequest{Collection: name})
					if err != nil {
						return result{}, err
					}
					files[name], err = io.ReadAll(rc)
					if err := errors.Join(err, rc.Close()); err != nil {
						return result{}, err
					}
				}
				var buf bytes.Buffer
				if err := sync.WriteBundle(&buf, files); err != nil {
					return result{}, err
				}
				if err := os.WriteFile(out, buf.Bytes(), 0o600); err != nil {
					return result{}, err
				}
				return line(map[string]any{"out": out, "collections": names}, "exported %d collections to %s\n", len(names), out)
			})
		},
	}
	cmd.Flags().String("out", "", "bundle file to write (required)")
	cmd.Flags().StringSlice("collection", nil, "collection to export (repeatable; default all readable)")
	return cmd
}

func newImportCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "import <bundle.tar.gz|->",
		Short: "Apply a bundle through the ingest path; \"-\" reads it from stdin",
		Long: `Apply an export bundle. Documents go through the normal ingest path (chunking,
groups stamped from this instance's access rules); embeddings are taken only
when the bundle's embedding space is the collection's, else documents are
embedded here. Each file of the bundle is applied to the collection it names,
or to --collection.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			col, _ := cmd.Flags().GetString("collection")
			wait, _ := cmd.Flags().GetBool("wait")
			in := cmd.InOrStdin()
			if args[0] != "-" {
				f, err := os.Open(args[0])
				if err != nil {
					return err
				}
				defer func() { _ = f.Close() }()
				in = f
			}
			return serve(cmd, func(ctx context.Context, svc rag.Service, p rag.Principal) (result, error) {
				reports := map[string]rag.ApplyReport{}
				err := sync.ReadBundle(in, func(name string, recs io.Reader) error {
					rep, err := svc.Apply(ctx, p, io.NopCloser(recs), rag.ApplyOptions{Collection: col, Wait: wait})
					reports[name] = rep
					return err
				})
				if err != nil {
					return result{}, err
				}
				return result{reports, func(w io.Writer) error {
					for _, name := range slices.Sorted(maps.Keys(reports)) {
						r := reports[name]
						if _, err := fmt.Fprintf(w, "%s: applied %d, skipped %d, forbidden %d\n", name, r.Applied, r.Skipped, len(r.Forbidden)); err != nil {
							return err
						}
					}
					return nil
				}}, nil
			})
		},
	}
	cmd.Flags().String("collection", "", "apply every file to this collection (default: the one each file names)")
	cmd.Flags().Bool("wait", true, "wait until the imported documents are embedded")
	return cmd
}
