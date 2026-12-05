package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/spf13/cobra"

	"github.com/szymonrychu/any-rag/internal/rag"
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
				// Write beside --out and rename on success, so a failed export
				// never touches an existing --out file.
				f, err := os.CreateTemp(filepath.Dir(out), ".any-rag-export-*")
				if err != nil {
					return result{}, err
				}
				written, err := svc.ExportBundle(ctx, p, f, names)
				if err = errors.Join(err, f.Close()); err == nil {
					err = os.Rename(f.Name(), out)
				}
				if err != nil {
					_ = os.Remove(f.Name())
					return result{}, err
				}
				names = written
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
			if wait && cmd.Flags().Changed("wait") {
				if cfg, err := loadConfig(cmd); err == nil && cfg.Remote.URL != "" {
					_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "warning: --wait has no effect against a remote: the apply endpoint returns no job ids, so import returns once the bundle is applied, not once it is embedded")
				}
			}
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
				reports, err := svc.ImportBundle(ctx, p, in, rag.ApplyOptions{Collection: col, Wait: wait})
				res := result{reports, func(w io.Writer) error {
					for _, name := range slices.Sorted(maps.Keys(reports)) {
						r := reports[name]
						if _, err := fmt.Fprintf(w, "%s: applied %d, skipped %d, forbidden %d\n", name, r.Applied, r.Skipped, len(r.Forbidden)); err != nil {
							return err
						}
					}
					return nil
				}}
				if err != nil {
					// Show what was applied before the failure, then fail.
					return result{}, errors.Join(err, printResult(cmd, res.v, res.text))
				}
				return res, nil
			})
		},
	}
	cmd.Flags().String("collection", "", "apply every file to this collection (default: the one each file names)")
	cmd.Flags().Bool("wait", true, "wait until the imported documents are embedded")
	return cmd
}
