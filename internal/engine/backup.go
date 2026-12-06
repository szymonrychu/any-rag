package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/szymonrychu/any-rag/internal/backup"
	"github.com/szymonrychu/any-rag/internal/migrations"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
)

// requireAdmin admits only an Admin principal (access.admins): a full backup
// spans every tenant, so AllGroups (the trusted local default) is not enough.
func requireAdmin(p rag.Principal) error {
	if !p.Admin {
		return fmt.Errorf("full backup needs an admin principal (access.admins): %w", rag.ErrForbidden)
	}
	return nil
}

// AdminExport writes every row of every table as a backup archive.
func (e *Engine) AdminExport(ctx context.Context, p rag.Principal, w io.Writer) (rag.BackupReport, error) {
	if err := requireAdmin(p); err != nil {
		return rag.BackupReport{}, err
	}
	bw := backup.NewWriter(w, store.BackupTableNames(), backup.WithSpoolDir(e.spoolDir), backup.WithContext(ctx))
	meta, err := e.st.ExportBackup(ctx, bw.Row)
	if err != nil {
		return rag.BackupReport{}, errors.Join(err, bw.Abort())
	}
	m := backup.Manifest{Dialect: meta.Dialect, SchemaVersion: meta.SchemaVersion, InstanceID: string(meta.InstanceID), CreatedAt: time.Now().UTC()}
	if err := bw.Close(m); err != nil {
		return rag.BackupReport{}, err
	}
	return report(m, bw.Tables()), nil
}

// AdminImport restores an archive written by a binary of the same schema
// version (see MEMORY.md); the engine's space cache predates the import, so
// the caller closes the engine afterwards.
func (e *Engine) AdminImport(ctx context.Context, p rag.Principal, r io.Reader, replace bool) (rag.BackupReport, error) {
	if err := requireAdmin(p); err != nil {
		return rag.BackupReport{}, err
	}
	rd, err := backup.NewReader(ctx, r, backup.DefaultLimits)
	if err != nil {
		return rag.BackupReport{}, invalidFormat(err)
	}
	defer func() { _ = rd.Close() }()
	m := rd.Manifest
	if err := checkSchema(m); err != nil {
		return rag.BackupReport{}, err
	}
	if err := checkTables(m); err != nil {
		return rag.BackupReport{}, err
	}
	// A malformed or oversized archive is invalid input; read errors, cancellation and store errors stay as they are.
	next := func() (string, map[string]any, error) {
		t, row, err := rd.Next()
		return t, row, invalidFormat(err)
	}
	if err := e.st.ImportBackup(ctx, replace, next); err != nil {
		return rag.BackupReport{}, err
	}
	return report(m, m.Tables), nil
}

// invalidFormat maps an archive format error to rag.ErrInvalid and leaves any other error alone.
func invalidFormat(err error) error {
	if errors.Is(err, backup.ErrFormat) {
		return fmt.Errorf("%w: %w", rag.ErrInvalid, err)
	}
	return err
}

// checkTables requires the manifest to list exactly the store's backup tables,
// before anything is wiped: a missing table would restore a store without its
// chunks or embeddings.
func checkTables(m backup.Manifest) error {
	want := store.BackupTableNames()
	got := make([]string, len(m.Tables))
	for i, t := range m.Tables {
		got[i] = t.Name
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		return fmt.Errorf("backup tables %v differ from this binary's %v: %w", got, want, rag.ErrInvalid)
	}
	return nil
}

// checkSchema accepts only the schema version this binary migrates the
// archive's dialect to: newer means a newer binary, older could miss a
// migration's data backfill.
func checkSchema(m backup.Manifest) error {
	latest, err := migrations.Latest(migrations.Driver(m.Dialect))
	if err != nil {
		return fmt.Errorf("backup dialect %q: %w", m.Dialect, rag.ErrInvalid)
	}
	switch {
	case m.SchemaVersion > latest:
		return fmt.Errorf("backup schema %s %d is newer than this binary's %d; restore with a newer any-rag: %w", m.Dialect, m.SchemaVersion, latest, rag.ErrInvalid)
	case m.SchemaVersion < latest:
		return fmt.Errorf("backup schema %s %d is older than this binary's %d; restore with the any-rag that wrote it, then upgrade: %w", m.Dialect, m.SchemaVersion, latest, rag.ErrInvalid)
	}
	return nil
}

func report(m backup.Manifest, tables []backup.Table) rag.BackupReport {
	rep := rag.BackupReport{Dialect: m.Dialect, SchemaVersion: m.SchemaVersion, InstanceID: rag.InstanceID(m.InstanceID), Rows: map[string]int64{}}
	for _, t := range tables {
		rep.Rows[t.Name] = t.Rows
	}
	return rep
}
