package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/szymonrychu/any-rag/internal/rag"
)

// Kind is the portable type of a backed-up column.
type Kind int

// Column kinds. In a row, Text is a string, Int a number, Bool a bool, Time
// a UTC string in BackupTimeLayout (null allowed), JSON a canonical JSON
// string and Vector base64 little-endian float32.
const (
	Text Kind = iota
	Int
	Bool
	Time
	JSON
	Vector
)

// BackupTimeLayout is the portable timestamp: microseconds (Postgres
// precision); SQLite keeps milliseconds of it.
const BackupTimeLayout = "2006-01-02T15:04:05.000000Z"

// Column is one backed-up column.
type Column struct {
	Name string
	Kind Kind
}

// BackupTable is one persistent table: its portable columns, the order rows
// are read in, and the identity column Postgres must override on insert.
type BackupTable struct {
	Name     string
	OrderBy  string
	Identity string
	Columns  []Column
}

func cols(kind Kind, names ...string) []Column {
	out := make([]Column, len(names))
	for i, n := range names {
		out[i] = Column{n, kind}
	}
	return out
}

func join(parts ...[]Column) []Column {
	var out []Column
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// BackupTables are every persistent table, in restore (foreign key) order.
// Dialect-local columns are left out and rebuilt: SQLite chunks.seq (the FTS
// rowid) and embeddings.id (the vec0 rowid), Postgres chunks.tsv (written by a trigger).
var BackupTables = []BackupTable{
	{Name: "instance", OrderBy: "singleton", Columns: join(cols(Int, "singleton"), cols(Text, "id"), cols(Time, "created_at"))},
	{Name: "tenants", OrderBy: "id", Columns: join(cols(Text, "id", "name"), cols(Time, "created_at"))},
	{Name: "embedding_spaces", OrderBy: "id", Identity: "id", Columns: join(cols(Int, "id"),
		cols(Text, "space_key", "provider", "model", "revision"), cols(Int, "dims"), cols(Bool, "normalised"),
		cols(Text, "doc_prefix", "query_prefix"), cols(Int, "max_tokens"))},
	{Name: "collections", OrderBy: "id", Columns: join(cols(Text, "id", "tenant_id", "name"), cols(Int, "space_id"),
		cols(Text, "fts_language"), cols(Time, "created_at"), cols(Int, "gc_seq"))},
	{Name: "documents", OrderBy: "id", Columns: join(cols(Text, "id", "tenant_id", "collection_id", "path", "content_hash", "parent_hash"),
		cols(Int, "version"), cols(Text, "origin_instance_id"), cols(Int, "size_bytes"), cols(JSON, "front_matter", "meta", "internal_meta"),
		cols(Text, "acl_rule_id", "acl_config_hash", "status"), cols(Time, "deleted_at", "created_at", "updated_at", "meta_updated_at"),
		cols(Text, "content", "sync_source"))},
	{Name: "document_groups", OrderBy: "document_id, group_name, mode", Columns: cols(Text, "tenant_id", "document_id", "group_name", "mode")},
	{Name: "edges", OrderBy: "from_doc, to_doc, relation", Columns: join(cols(Text, "tenant_id", "from_doc", "to_doc", "relation", "origin", "created_by"),
		cols(Time, "created_at", "updated_at", "deleted_at"))},
	{Name: "chunks", OrderBy: "tenant_id, document_id, ordinal", Columns: join(cols(Text, "id", "tenant_id", "document_id"),
		cols(Int, "ordinal"), cols(Text, "kind", "chunk_hash", "heading_path", "text"),
		cols(Int, "start_line", "end_line", "start_byte", "end_byte"), cols(Text, "lang"))},
	{Name: "embeddings", OrderBy: `tenant_id, space_id, chunk_hash, "window"`, Columns: join(cols(Text, "tenant_id"),
		cols(Int, "space_id"), cols(Text, "chunk_hash"), cols(Int, "window"), cols(Vector, "vector"),
		cols(Int, "start_byte", "end_byte"))},
	{Name: "jobs", OrderBy: "id", Columns: join(cols(Text, "id", "tenant_id", "kind"), cols(JSON, "payload"),
		cols(Text, "dedup_key", "status"), cols(Int, "attempts", "max_attempts"), cols(Time, "run_after"),
		cols(Text, "lease_owner"), cols(Time, "lease_until"), cols(Text, "last_error"), cols(Time, "created_at", "updated_at"),
		cols(Text, "collection", "submitter"))},
	{Name: "changes", OrderBy: "seq", Identity: "seq", Columns: join(cols(Int, "seq"),
		cols(Text, "tenant_id", "collection_id", "document_id"), cols(Int, "version"), cols(Text, "op"), cols(Time, "at"),
		cols(Text, "content_hash", "parent_hash"))},
	{Name: "sync_peers", OrderBy: "tenant_id, remote_url, collection", Columns: join(cols(Text, "tenant_id", "remote_url", "collection"),
		cols(Int, "pull_cursor", "push_cursor"), cols(Time, "updated_at"))},
}

// BackupTableNames lists BackupTables in restore order.
func BackupTableNames() []string {
	out := make([]string, len(BackupTables))
	for i, t := range BackupTables {
		out[i] = t.Name
	}
	return out
}

// BackupMeta describes the database an export read.
type BackupMeta struct {
	Dialect       string
	SchemaVersion int64
	InstanceID    rag.InstanceID
}

// Backup is the full-copy seam: every row of every tenant, raw ids kept.
type Backup interface {
	// ExportBackup calls emit with every row of BackupTables, table by table
	// in restore order, from one consistent snapshot.
	ExportBackup(ctx context.Context, emit func(table string, row map[string]any) error) (BackupMeta, error)
	// ImportBackup wipes every tenant's data and inserts the rows next yields
	// (io.EOF ends them; tables in restore order) in one transaction, then
	// restores the counters and rebuilds the derived indexes. Unless replace,
	// it first checks inside that transaction that the store is empty and
	// returns rag.ErrExists otherwise, so check and wipe are atomic.
	ImportBackup(ctx context.Context, replace bool, next func() (string, map[string]any, error)) error
}

// BackupDialect is what differs between the stores.
type BackupDialect struct {
	Name string
	// Param is the placeholder of the i-th (1-based) insert argument.
	Param func(i int, k Kind) string
	// Select is the select expression of a quoted column.
	Select func(quoted string, k Kind) string
	// Time and Vector convert an imported value into an insert argument.
	Time       func(time.Time) any
	Vector     func([]float32) any
	Overriding string
}

func quote(name string) string { return `"` + name + `"` }

// SchemaVersion reads the applied goose migration version.
func SchemaVersion(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}) (int64, error) {
	var v int64
	err := q.QueryRowContext(ctx, "SELECT MAX(version_id) FROM goose_db_version").Scan(&v)
	return v, err
}

// IsEmpty reports whether no tenant holds a collection or a document.
func IsEmpty(ctx context.Context, db interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}) (bool, error) {
	var n int64
	err := db.QueryRowContext(ctx, "SELECT (SELECT COUNT(*) FROM (SELECT 1 FROM collections LIMIT 1) c) + (SELECT COUNT(*) FROM (SELECT 1 FROM documents LIMIT 1) d)").Scan(&n)
	return n == 0, err
}

// SpaceDims maps every registered space to its dimensions.
func SpaceDims(ctx context.Context, tx *sql.Tx) (map[rag.SpaceID]int, error) {
	rows, err := tx.QueryContext(ctx, "SELECT id, dims FROM embedding_spaces")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[rag.SpaceID]int{}
	for rows.Next() {
		var id rag.SpaceID
		var dims int
		if err := rows.Scan(&id, &dims); err != nil {
			return nil, err
		}
		out[id] = dims
	}
	return out, rows.Err()
}

// ExportTables streams every row of BackupTables through emit.
func ExportTables(ctx context.Context, tx *sql.Tx, d BackupDialect, emit func(string, map[string]any) error) error {
	for _, t := range BackupTables {
		exprs := make([]string, len(t.Columns))
		for i, c := range t.Columns {
			exprs[i] = d.Select(quote(c.Name), c.Kind)
		}
		// Names come from BackupTables, never from input.
		rows, err := tx.QueryContext(ctx, "SELECT "+strings.Join(exprs, ", ")+" FROM "+t.Name+" ORDER BY "+t.OrderBy)
		if err != nil {
			return fmt.Errorf("export %s: %w", t.Name, err)
		}
		if err := exportRows(ctx, rows, t, emit); err != nil {
			return fmt.Errorf("export %s: %w", t.Name, err)
		}
	}
	return nil
}

func exportRows(ctx context.Context, rows *sql.Rows, t BackupTable, emit func(string, map[string]any) error) (err error) {
	defer func() { err = errors.Join(err, rows.Close()) }()
	vals := make([]any, len(t.Columns))
	ptrs := make([]any, len(t.Columns))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		row := make(map[string]any, len(t.Columns))
		for i, c := range t.Columns {
			if row[c.Name], err = portable(c.Kind, vals[i]); err != nil {
				return fmt.Errorf("column %s: %w", c.Name, err)
			}
		}
		if err := emit(t.Name, row); err != nil {
			return err
		}
	}
	return rows.Err()
}

// portable turns a scanned value into its row form.
func portable(k Kind, v any) (any, error) {
	if b, ok := v.([]byte); ok && k != Vector {
		v = string(b)
	}
	if v == nil {
		return nil, nil
	}
	switch k {
	case Bool:
		switch b := v.(type) {
		case bool:
			return b, nil
		case int64:
			return b != 0, nil
		}
	case Int:
		if n, ok := v.(int64); ok {
			return n, nil
		}
	case Time:
		switch at := v.(type) {
		case time.Time:
			return at.UTC().Format(BackupTimeLayout), nil
		case string:
			parsed, err := time.Parse(time.RFC3339Nano, at)
			return parsed.UTC().Format(BackupTimeLayout), err
		}
	case JSON:
		if s, ok := v.(string); ok {
			return canonicalJSON(s)
		}
	case Vector:
		switch vec := v.(type) {
		case []byte: // SQLite: little-endian float32 already
			return base64.StdEncoding.EncodeToString(vec), nil
		case string: // Postgres halfvec text: [1,2,3]
			f, err := parseVectorText(vec)
			return base64.StdEncoding.EncodeToString(encodeFloats(f)), err
		}
	case Text:
		if s, ok := v.(string); ok {
			return s, nil
		}
	}
	return nil, fmt.Errorf("unexpected %T", v)
}

func canonicalJSON(s string) (string, error) {
	d := json.NewDecoder(strings.NewReader(s))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return "", err
	}
	b, err := json.Marshal(v)
	return string(b), err
}

func parseVectorText(s string) ([]float32, error) {
	s = strings.Trim(s, "[]")
	if s == "" {
		return nil, nil
	}
	parts := strings.Split(s, ",")
	out := make([]float32, len(parts))
	for i, p := range parts {
		f, err := strconv.ParseFloat(strings.TrimSpace(p), 32)
		if err != nil {
			return nil, err
		}
		out[i] = float32(f)
	}
	return out, nil
}

func encodeFloats(v []float32) []byte {
	b := make([]byte, 4*len(v))
	for i, f := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(f))
	}
	return b
}

// ImportRows inserts the rows next yields. Every row must carry exactly the
// table's columns and the tables must come in restore order.
func ImportRows(ctx context.Context, tx *sql.Tx, d BackupDialect, next func() (string, map[string]any, error)) error {
	pos := 0
	var cur *BackupTable
	var stmt *sql.Stmt
	defer func() {
		if stmt != nil {
			_ = stmt.Close()
		}
	}()
	for {
		name, row, err := next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if cur == nil || cur.Name != name {
			for pos < len(BackupTables) && BackupTables[pos].Name != name {
				pos++
			}
			if pos == len(BackupTables) {
				return fmt.Errorf("import: table %q is unknown or out of order: %w", name, rag.ErrInvalid)
			}
			cur = &BackupTables[pos]
			if stmt != nil {
				_ = stmt.Close()
			}
			if stmt, err = tx.PrepareContext(ctx, insertSQL(*cur, d)); err != nil {
				return fmt.Errorf("import %s: %w", name, err)
			}
		}
		args, err := insertArgs(*cur, d, row)
		if err != nil {
			return fmt.Errorf("import %s: %w: %w", name, rag.ErrInvalid, err)
		}
		if _, err := stmt.ExecContext(ctx, args...); err != nil {
			return fmt.Errorf("import %s: %w", name, err)
		}
	}
}

func insertSQL(t BackupTable, d BackupDialect) string {
	names := make([]string, len(t.Columns))
	params := make([]string, len(t.Columns))
	for i, c := range t.Columns {
		names[i], params[i] = quote(c.Name), d.Param(i+1, c.Kind)
	}
	over := ""
	if t.Identity != "" {
		over = d.Overriding + " "
	}
	return "INSERT INTO " + t.Name + " (" + strings.Join(names, ", ") + ") " + over + "VALUES (" + strings.Join(params, ", ") + ")"
}

func insertArgs(t BackupTable, d BackupDialect, row map[string]any) ([]any, error) {
	if len(row) != len(t.Columns) {
		return nil, fmt.Errorf("row has %d columns, want %d", len(row), len(t.Columns))
	}
	args := make([]any, len(t.Columns))
	for i, c := range t.Columns {
		v, ok := row[c.Name]
		if !ok {
			return nil, fmt.Errorf("row lacks column %s", c.Name)
		}
		var err error
		if args[i], err = native(c.Kind, d, v); err != nil {
			return nil, fmt.Errorf("column %s: %w", c.Name, err)
		}
	}
	return args, nil
}

// native turns a row value into an insert argument.
func native(k Kind, d BackupDialect, v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	switch k {
	case Int:
		if n, ok := v.(json.Number); ok {
			return n.Int64()
		}
		if n, ok := v.(int64); ok {
			return n, nil
		}
	case Bool:
		if b, ok := v.(bool); ok {
			return b, nil
		}
	case Time:
		if s, ok := v.(string); ok {
			at, err := time.Parse(time.RFC3339Nano, s)
			return d.Time(at.UTC()), err
		}
	case Vector:
		if s, ok := v.(string); ok {
			b, err := base64.StdEncoding.DecodeString(s)
			if err != nil || len(b)%4 != 0 {
				return nil, errors.New("vector is not base64 float32")
			}
			f := make([]float32, len(b)/4)
			for i := range f {
				f[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
			}
			return d.Vector(f), nil
		}
	case JSON:
		if s, ok := v.(string); ok {
			return canonicalJSON(s)
		}
	case Text:
		if s, ok := v.(string); ok {
			return s, nil
		}
	}
	return nil, fmt.Errorf("unexpected %T", v)
}

// RequireEmpty is the in-transaction guard of a non-replacing import.
func RequireEmpty(ctx context.Context, tx *sql.Tx) error {
	empty, err := IsEmpty(ctx, tx)
	if err != nil {
		return err
	}
	if !empty {
		return fmt.Errorf("the store holds collections or documents; replace wipes every tenant first: %w", rag.ErrExists)
	}
	return nil
}
