package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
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
	bw := backup.NewWriter(w, store.BackupTableNames())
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
	rd, err := backup.NewReader(r, backup.DefaultLimits)
	if err != nil {
		return rag.BackupReport{}, fmt.Errorf("%w: %w", rag.ErrInvalid, err)
	}
	defer func() { _ = rd.Close() }()
	m := rd.Manifest
	if err := checkSchema(m); err != nil {
		return rag.BackupReport{}, err
	}
	if !replace {
		empty, err := e.st.IsEmpty(ctx)
		if err != nil {
			return rag.BackupReport{}, err
		}
		if !empty {
			return rag.BackupReport{}, fmt.Errorf("the store holds collections or documents; replace wipes every tenant first: %w", rag.ErrExists)
		}
	}
	// A malformed or oversized archive is invalid input; store errors stay as they are.
	next := func() (string, map[string]any, error) {
		t, row, err := rd.Next()
		if err != nil && !errors.Is(err, io.EOF) {
			err = fmt.Errorf("%w: %w", rag.ErrInvalid, err)
		}
		return t, row, err
	}
	if err := e.st.ImportBackup(ctx, next); err != nil {
		return rag.BackupReport{}, err
	}
	return report(m, m.Tables), nil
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
