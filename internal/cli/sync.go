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

	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/engine"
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
				// A bundle restores state: last writer wins, no conflict check.
				reports, err := svc.ImportBundle(ctx, p, in, rag.ApplyOptions{Collection: col, Wait: wait, Force: true})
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

// newSyncCmd builds push (push true) or pull: the local database on one side,
// the remote (--remote, default remote.url) on the other, through the same
// client and credentials as remote commands.
func newSyncCmd(push bool) *cobra.Command {
	verb, short := "pull", "Apply a remote's changes of a collection to the local database (the remote wins)"
	if push {
		verb, short = "push", "Send the local changes of a collection to a remote"
	}
	cmd := &cobra.Command{
		Use:   verb + " --collection <name> [--remote <url>]",
		Short: short,
		Long: short + `.

Only the changes since the last sync with that remote (and the tenant its
credentials map to) are sent; the cursor is kept in the local database and
moves only past applied and skipped documents. A push reports a conflict for
a document changed on the remote since this instance last had it: --force
overwrites it, --skip leaves it and moves on. A pull receives only the
documents the remote lets the credentials read. --dry-run reports what would
change. After a 410 (tombstones newer than the cursor were collected), run
again with --full: a full pull re-reads the remote's feed and deletes the local
copies of documents earlier pulls from that remote (and remote subject) wrote
that the feed no longer carries; local writes and other remotes' documents
stay. --full therefore mirrors the remote: it also removes local copies the
remote principal lost read access to, so run it with --dry-run first. It
fails when a copy cannot be removed. A full push re-sends every document but
cannot send deletes collected here. The token is remote.token (ANY_RAG_REMOTE__TOKEN) or the cached
login; remote.token is sent only to remote.url when that is set.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) (err error) {
			req := engine.SyncRequest{}
			req.Collection, _ = cmd.Flags().GetString("collection")
			req.Peer, _ = cmd.Flags().GetString("remote")
			req.Skip, _ = cmd.Flags().GetBool("skip")
			req.DryRun, _ = cmd.Flags().GetBool("dry-run")
			req.Full, _ = cmd.Flags().GetBool("full")
			if push {
				req.Force, _ = cmd.Flags().GetBool("force")
			}
			if req.Collection == "" {
				return usagef("--collection is required")
			}
			cfg, err := loadConfig(cmd)
			if err != nil {
				return err
			}
			rcfg := *cfg
			if req.Peer == "" {
				req.Peer = cfg.Remote.URL
			}
			if req.Peer == "" {
				return usagef("--remote (or remote.url) is required")
			}
			if cfg.Remote.URL != "" && cfg.Remote.URL != req.Peer {
				rcfg.Remote.Token = "" // bound to remote.url: never sent elsewhere
			}
			rcfg.Remote.URL = req.Peer
			deps, _ := cmd.Context().Value(depsKey{}).(*rootDeps)
			remote, _, err := deps.remote(&rcfg)
			if errors.Is(err, config.ErrInvalid) {
				return &ConfigError{Err: err}
			}
			if err != nil {
				return err
			}
			e, err := engine.New(cmd.Context(), cfg, deps.engineOpts...)
			if err != nil {
				return err
			}
			defer func() { err = errors.Join(err, e.Close()) }()
			run := e.Pull
			if push {
				run = e.Push
			}
			rep, err := run(cmd.Context(), e.LocalPrincipal(), remote, req)
			prefix := verb + "ed"
			if req.DryRun {
				prefix = verb + " dry run"
			}
			// The report is printed on failure only when it says something
			// (what was applied or what conflicted), never as a bare success line.
			if err != nil && !reportHasWork(rep) {
				return err
			}
			return errors.Join(err, printResult(cmd, rep, func(w io.Writer) error {
				if _, err := fmt.Fprintf(w, "%s %s: applied %d, skipped %d, conflicts %d, forbidden %d, reembed %d, removed %d\n", prefix, req.Collection,
					rep.Applied, rep.Skipped, len(rep.Conflicts), len(rep.Forbidden), rep.Reembed, len(rep.Removed)); err != nil {
					return err
				}
				for _, path := range rep.Removed {
					if _, err := fmt.Fprintf(w, "removed %s\n", path); err != nil {
						return err
					}
				}
				for _, path := range rep.Conflicts {
					if _, err := fmt.Fprintf(w, "conflict %s\n", path); err != nil {
						return err
					}
				}
				for _, path := range rep.Forbidden {
					if _, err := fmt.Fprintf(w, "forbidden %s\n", path); err != nil {
						return err
					}
				}
				return nil
			}))
		},
	}
	cmd.Flags().String("collection", "", "collection to sync (required)")
	cmd.Flags().String("remote", "", "remote any-rag URL (default remote.url)")
	cmd.Flags().Bool("skip", false, "leave conflicting and forbidden documents and move the cursor past them")
	cmd.Flags().Bool("dry-run", false, "report what would change, write nothing, keep the cursor")
	cmd.Flags().Bool("full", false, "read the feed from its start (after a 410); a pull mirrors the remote and removes local copies it no longer returns (try --dry-run first)")
	if push {
		cmd.Flags().Bool("force", false, "overwrite documents that changed on the remote")
	}
	return cmd
}

// reportHasWork reports whether a sync report carries anything worth printing.
func reportHasWork(r rag.ApplyReport) bool {
	return r.Applied+r.Skipped+r.Reembed > 0 || len(r.Conflicts)+len(r.Forbidden)+len(r.Removed) > 0
}
