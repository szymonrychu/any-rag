package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/szymonrychu/any-rag/internal/engine"
	"github.com/szymonrychu/any-rag/internal/rag"
)

func newAdminCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "admin",
		Short: "Administer the local database (full backup export and import)",
		Long: `Commands for the operator of a local database. They open the database directly,
never a remote, and need a local principal in access.admins.`,
	}
	exp := newAdminExportCmd()
	imp := newAdminImportCmd()
	addOutputFlag(exp)
	addOutputFlag(imp)
	cmd.AddCommand(exp, imp)
	return cmd
}

// adminRun opens the local engine without reconciling (so a fresh store stays
// empty), refuses a remote, and runs f as the local principal, which must be
// an admin. Engine errors are mapped to operator messages.
func adminRun(cmd *cobra.Command, spoolDir string, f func(ctx context.Context, svc rag.Service, p rag.Principal) (rag.BackupReport, error)) (err error) {
	cfg, err := loadConfig(cmd)
	if err != nil {
		return err
	}
	if cfg.Remote.URL != "" {
		return &ConfigError{Err: errors.New("admin commands are local only: unset remote.url (they read and write the local database directly)")}
	}
	// The gate comes before the store is opened, so a refused run never
	// migrates, registers spaces or creates a database file.
	p, err := engine.ResolveLocalPrincipal(cfg)
	if err != nil {
		return err
	}
	if !p.Admin {
		return errNotAdmin(rag.ErrForbidden)
	}
	// The first SIGINT or SIGTERM cancels the context, so the engine and the
	// writers return and their deferred cleanup removes the temp and spool
	// files; stop then restores the default handling, so a second one kills us.
	ctx, stop := signalContext(cmd.Context())
	defer stop()
	opts := []engine.Option{engine.WithoutReconcile()}
	if deps, _ := cmd.Context().Value(depsKey{}).(*rootDeps); deps != nil {
		opts = append(opts, deps.engineOpts...)
	}
	if spoolDir != "" {
		opts = append(opts, engine.WithSpoolDir(spoolDir))
	}
	e, err := engine.New(ctx, cfg, opts...)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, e.Close()) }()
	rep, err := f(ctx, e, p)
	switch {
	case errors.Is(err, rag.ErrForbidden):
		return errNotAdmin(err)
	case errors.Is(err, rag.ErrExists):
		return fmt.Errorf("the database already holds collections or documents: import into an empty database, or pass --replace to wipe it and restore: %w", err)
	case err != nil:
		return err
	}
	return printResult(cmd, rep, func(w io.Writer) error {
		var total int64
		for _, t := range slices.Sorted(maps.Keys(rep.Rows)) {
			total += rep.Rows[t]
			if _, err := fmt.Fprintf(w, "%-24s %d\n", t, rep.Rows[t]); err != nil {
				return err
			}
		}
		_, err := fmt.Fprintf(w, "%d tables, %d rows (%s, schema %d, instance %s)\n", len(rep.Rows), total, rep.Dialect, rep.SchemaVersion, rep.InstanceID)
		return err
	})
}

// signalContext returns a context cancelled by the first SIGINT or SIGTERM.
// Cancellation also releases the signal handler, restoring the default
// handling so a second signal kills the process.
func signalContext(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-ctx.Done()
		stop()
	}()
	return ctx, stop
}

func errNotAdmin(err error) error {
	return fmt.Errorf("the local principal is not an admin: put one of its groups (local.principal.groups) in access.admins: %w", err)
}

func newAdminExportCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "export --out <backup.tar.gz>",
		Short: "Write a full backup of the local database (every tenant, every table) to a .tar.gz",
		Long: `Write a full, end-to-end copy of the local database: ids, history, tombstones,
embeddings, jobs and sync cursors of every tenant. Admin only. Stop the server
first; the archive is spooled in the directory of --out, so that needs room
for the uncompressed data. The file appears only when the export succeeded.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out, _ := cmd.Flags().GetString("out")
			if out == "" {
				return usagef("--out is required")
			}
			dir := filepath.Dir(out)
			return adminRun(cmd, dir, func(ctx context.Context, svc rag.Service, p rag.Principal) (rep rag.BackupReport, err error) {
				// Write beside --out and rename on success, so a failed export
				// never touches an existing --out file.
				f, err := os.CreateTemp(dir, ".any-rag-export-*")
				if err != nil {
					return rep, err
				}
				rep, err = svc.AdminExport(ctx, p, f)
				if err == nil {
					err = f.Sync() // a crash after the rename must not leave an empty --out
				}
				if err = errors.Join(err, f.Close()); err == nil {
					err = os.Rename(f.Name(), out)
				}
				if err != nil {
					_ = os.Remove(f.Name())
				}
				return rep, err
			})
		},
	}
	cmd.Flags().String("out", "", "archive file to write (required)")
	return cmd
}

func newAdminImportCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "import <backup.tar.gz> [--replace]",
		Short: "Restore a full backup into the local database",
		Long: `Restore an archive written by admin export. The database must be empty unless
--replace is given, which wipes every tenant's data first. The archive must
carry the schema version of this binary: restore an older archive with the
binary that wrote it, then export again. Admin only. Stop the server first.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			replace, _ := cmd.Flags().GetBool("replace")
			return adminRun(cmd, "", func(ctx context.Context, svc rag.Service, p rag.Principal) (rag.BackupReport, error) {
				f, err := os.Open(args[0])
				if err != nil {
					return rag.BackupReport{}, err
				}
				defer func() { _ = f.Close() }()
				return svc.AdminImport(ctx, p, f, replace)
			})
		},
	}
	cmd.Flags().Bool("replace", false, "wipe the database (every tenant) before restoring")
	return cmd
}
