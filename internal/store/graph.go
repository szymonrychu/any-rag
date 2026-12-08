package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/szymonrychu/any-rag/internal/rag"
)

// Edge origins: a link made by a caller or one declared while ingesting.
const (
	OriginManual = "manual"
	OriginIngest = "ingest"
)

// Edge is a directed, typed link between two documents of one tenant. The
// store fills the ids, CreatedBy (the principal's subject) and CreatedAt on
// Link; reads return all fields. Deleted marks an unlinked edge (only
// SyncEdges returns those); UpdatedAt is its last link, revive or unlink.
type Edge struct {
	From, To     rag.DocRef
	FromID, ToID rag.DocumentID
	Relation     rag.Relation
	Origin       string
	CreatedBy    string
	CreatedAt    time.Time
	UpdatedAt    time.Time
	Deleted      bool
}

// GraphNode is a document of a graph map with its degree (readable edges).
type GraphNode struct {
	ID     rag.DocumentID
	Ref    rag.DocRef
	Degree int
}

// Graph stores the links between documents. Reads return an edge only while
// both endpoints are live and readable by the principal, the join being inside
// the SQL; tombstoning an endpoint hides the edge and reviving it brings it back.
// Unlink tombstones the edge (so sync can carry the removal) and every read
// but SyncEdges skips tombstoned edges.
type Graph interface {
	// Link adds the edge, or revives an unlinked one with e's origin and p as
	// creator (idempotent), and reports whether a row changed. It needs a
	// write group on From (rag.ErrForbidden when From is readable but not
	// writable) and read access to To; rag.ErrNotFound when either is missing,
	// tombstoned or unreadable, rag.ErrInvalid for a bad relation or origin or
	// a self link. A change appends one changes row for each endpoint.
	Link(ctx context.Context, p rag.Principal, e Edge) (bool, error)
	// Unlink tombstones the live edges from -> to of the relation ("" for
	// every relation) with the same access rules and returns how many; a
	// change appends one changes row for each endpoint.
	Unlink(ctx context.Context, p rag.Principal, from, to rag.DocRef, relation rag.Relation) (int, error)
	// ApplyEdge writes an edge received in sync with the sender's state and
	// time (e.Deleted, e.UpdatedAt at millisecond precision), keeping e's
	// origin, only when that time is newer than the edge here or equal with
	// e deleted and the edge here live (deleted wins a tie); an absent edge is
	// added, also as a tombstone. Access rules and the feed rows are Link's;
	// a dry run reports the change without writing it.
	ApplyEdge(ctx context.Context, p rag.Principal, e Edge, dryRun bool) (bool, error)
	// Edges returns the live readable edges touching any of ids, both directions.
	Edges(ctx context.Context, p rag.Principal, ids []rag.DocumentID) ([]Edge, error)
	// SyncEdges is Edges of one document including unlinked edges (Deleted).
	SyncEdges(ctx context.Context, p rag.Principal, id rag.DocumentID) ([]Edge, error)
	// GraphMap returns the limit documents (below 1: all) with the most live
	// readable edges, ties by collection then path, and the edges among them.
	// Only documents of the named collections (none: all) count, and only
	// documents with at least one edge appear.
	GraphMap(ctx context.Context, p rag.Principal, collections []string, limit int) ([]GraphNode, []Edge, error)
}

// GraphDialect holds what differs between the dialects for Graph. Statements
// use "?" placeholders and the {groups} and {now} tokens (see JobsDialect),
// {ts} for a TimeLayout text argument stored as a timestamp, and {edge_ms}
// for edges.updated_at at millisecond precision.
type GraphDialect struct {
	Rewrite func(string) string
	// AddChange appends a row to the changes feed inside tx.
	AddChange func(ctx context.Context, tx *sql.Tx, c ChangeRow) error
}

// GraphSQL implements Graph over database/sql for both stores.
type GraphSQL struct {
	rw, ro *sql.DB
	d      GraphDialect
}

var _ Graph = (*GraphSQL)(nil)

// NewGraph builds the Graph over rw (writes) and ro (reads; may be rw).
func NewGraph(rw, ro *sql.DB, d GraphDialect) *GraphSQL { return &GraphSQL{rw: rw, ro: ro, d: d} }

// acl is the group join of one mode on the documents row aliased a; its
// arguments are the bypass flag and the groups JSON.
func acl(a, mode string) string {
	return `(? OR EXISTS (SELECT 1 FROM document_groups g WHERE g.tenant_id = ` + a + `.tenant_id AND g.document_id = ` + a + `.id
		AND g.mode = '` + mode + `' AND g.group_name IN ({groups})))`
}

// graphDoc finds a live document by reference with the principal's write
// and read flags; arguments: bypass, groups, bypass, groups, tenant, collection, path.
var graphDoc = `SELECT d.id, d.collection_id, d.version, d.content_hash, ` + acl("d", "write") + `, ` + acl("d", "read") + `
	FROM documents d JOIN collections c ON c.tenant_id = d.tenant_id AND c.id = d.collection_id
	WHERE d.tenant_id = ? AND c.name = ? AND d.path = ? AND d.deleted_at IS NULL`

const (
	// edgeUpsert inserts the edge or revives its tombstone; a live edge is left alone.
	edgeUpsert = `INSERT INTO edges (tenant_id, from_doc, to_doc, relation, origin, created_by, updated_at) VALUES (?, ?, ?, ?, ?, ?, {now})
		ON CONFLICT (tenant_id, from_doc, to_doc, relation) DO UPDATE SET deleted_at = NULL, origin = excluded.origin,
		created_by = excluded.created_by, created_at = excluded.created_at, updated_at = excluded.updated_at WHERE edges.deleted_at IS NOT NULL`
	// edgeApply writes a synced edge with its sender's time when it wins (see
	// Graph.ApplyEdge); arguments: tenant, from, to, relation, origin,
	// creator, time, time, time when deleted (else nil).
	edgeApply = `INSERT INTO edges (tenant_id, from_doc, to_doc, relation, origin, created_by, created_at, updated_at, deleted_at)
		VALUES (?, ?, ?, ?, ?, ?, {ts}, {ts}, {ts})
		ON CONFLICT (tenant_id, from_doc, to_doc, relation) DO UPDATE SET origin = excluded.origin,
		created_by = CASE WHEN edges.deleted_at IS NOT NULL THEN excluded.created_by ELSE edges.created_by END,
		created_at = CASE WHEN edges.deleted_at IS NOT NULL THEN excluded.created_at ELSE edges.created_at END,
		deleted_at = excluded.deleted_at, updated_at = excluded.updated_at
		WHERE {edge_ms} < excluded.updated_at
		OR {edge_ms} = excluded.updated_at AND excluded.deleted_at IS NOT NULL AND edges.deleted_at IS NULL`
	edgeSelect = `SELECT e.from_doc, e.to_doc, fc.name, f.path, tc.name, t.path, e.relation, e.origin, e.created_by, e.created_at, e.updated_at, e.deleted_at IS NOT NULL
		FROM edges e
		JOIN documents f ON f.tenant_id = e.tenant_id AND f.id = e.from_doc
		JOIN collections fc ON fc.tenant_id = f.tenant_id AND fc.id = f.collection_id
		JOIN documents t ON t.tenant_id = e.tenant_id AND t.id = e.to_doc
		JOIN collections tc ON tc.tenant_id = t.tenant_id AND tc.id = t.collection_id
		WHERE e.tenant_id = ? AND f.deleted_at IS NULL AND t.deleted_at IS NULL AND ` + `{aclf} AND {aclt}`
	edgeOrder = ` ORDER BY fc.name, f.path, tc.name, t.path, e.relation`
)

type graphDocRow struct {
	id          rag.DocumentID
	collection  rag.CollectionID
	version     int64
	hash        string
	write, read bool
}

// find returns the live document ref when p may read it (rag.ErrNotFound
// otherwise); the caller checks row.write.
func (g *GraphSQL) find(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, p rag.Principal, ref rag.DocRef) (graphDocRow, error) {
	groups, err := GroupsJSON(p)
	if err != nil {
		return graphDocRow{}, err
	}
	var r graphDocRow
	err = q.QueryRowContext(ctx, g.d.Rewrite(graphDoc), p.BypassACL(), groups, p.BypassACL(), groups, p.TenantID, ref.Collection, ref.Path).
		Scan(&r.id, &r.collection, &r.version, &r.hash, &r.write, &r.read)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !r.read {
		return graphDocRow{}, fmt.Errorf("document %s/%s: %w", ref.Collection, ref.Path, rag.ErrNotFound)
	}
	return r, err
}

// findWritable is find plus the write check on the document.
func (g *GraphSQL) findWritable(ctx context.Context, tx *sql.Tx, p rag.Principal, ref rag.DocRef) (graphDocRow, error) {
	r, err := g.find(ctx, tx, p, ref)
	if err == nil && !r.write {
		return graphDocRow{}, fmt.Errorf("document %s/%s: %w", ref.Collection, ref.Path, rag.ErrForbidden)
	}
	return r, err
}

// errDryRun makes tx roll back a dry run's writes and succeed.
var errDryRun = errors.New("dry run")

func (g *GraphSQL) tx(ctx context.Context, fn func(*sql.Tx) error) error {
	return withTx(ctx, g.rw, fn)
}

// withTx runs fn in a transaction on db: commit on success, rollback on error
// (errDryRun rolls back and succeeds).
func withTx(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		if errors.Is(err, errDryRun) {
			return nil
		}
		return err
	}
	return tx.Commit()
}

// touch appends the changes rows that make both endpoints of a changed edge
// travel again in sync.
func (g *GraphSQL) touch(ctx context.Context, tx *sql.Tx, p rag.Principal, docs ...graphDocRow) error {
	for _, d := range docs {
		if err := g.d.AddChange(ctx, tx, ChangeRow{Tenant: p.TenantID, Collection: d.collection, Document: d.id, Version: d.version,
			Op: rag.ChangeUpsert, ContentHash: d.hash, ParentHash: d.hash}); err != nil {
			return err
		}
	}
	return nil
}

// Link implements Graph.
func (g *GraphSQL) Link(ctx context.Context, p rag.Principal, e Edge) (bool, error) {
	return g.write(ctx, p, e, false, func(tx *sql.Tx, e Edge, from, to graphDocRow) (sql.Result, error) {
		return tx.ExecContext(ctx, g.d.Rewrite(edgeUpsert), p.TenantID, from.id, to.id, e.Relation, e.Origin, p.Subject)
	})
}

// ApplyEdge implements Graph.
func (g *GraphSQL) ApplyEdge(ctx context.Context, p rag.Principal, e Edge, dryRun bool) (bool, error) {
	at := e.UpdatedAt.UTC().Truncate(time.Millisecond).Format(TimeLayout)
	var deleted any
	if e.Deleted {
		deleted = at
	}
	return g.write(ctx, p, e, dryRun, func(tx *sql.Tx, e Edge, from, to graphDocRow) (sql.Result, error) {
		return tx.ExecContext(ctx, g.d.Rewrite(edgeApply), p.TenantID, from.id, to.id, e.Relation, e.Origin, p.Subject, at, at, deleted)
	})
}

// write validates e (filling Link's defaults), checks its endpoints as Link documents, runs exec and, when a
// row changed, appends the feed rows; a dry run rolls back.
func (g *GraphSQL) write(ctx context.Context, p rag.Principal, e Edge, dryRun bool,
	exec func(tx *sql.Tx, e Edge, from, to graphDocRow) (sql.Result, error)) (changed bool, err error) {
	if e.Origin == "" {
		e.Origin = OriginManual
	}
	if e.Relation == "" {
		e.Relation = rag.RelationRelatesTo
	}
	if !e.Relation.Valid() || e.Origin != OriginManual && e.Origin != OriginIngest {
		return false, fmt.Errorf("link: relation %q or origin %q: %w", e.Relation, e.Origin, rag.ErrInvalid)
	}
	err = g.tx(ctx, func(tx *sql.Tx) error {
		from, err := g.findWritable(ctx, tx, p, e.From)
		if err != nil {
			return err
		}
		to, err := g.find(ctx, tx, p, e.To)
		if err != nil {
			return err
		}
		if from.id == to.id {
			return fmt.Errorf("link %s/%s to itself: %w", e.From.Collection, e.From.Path, rag.ErrInvalid)
		}
		res, err := exec(tx, e, from, to)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		changed = true
		if dryRun {
			return errDryRun
		}
		return g.touch(ctx, tx, p, from, to)
	})
	return changed, err
}

// Unlink implements Graph.
func (g *GraphSQL) Unlink(ctx context.Context, p rag.Principal, from, to rag.DocRef, relation rag.Relation) (n int, err error) {
	err = g.tx(ctx, func(tx *sql.Tx) error {
		f, err := g.findWritable(ctx, tx, p, from)
		if err != nil {
			return err
		}
		t, err := g.find(ctx, tx, p, to)
		if err != nil {
			return err
		}
		q, args := `UPDATE edges SET deleted_at = {now}, updated_at = {now} WHERE tenant_id = ? AND from_doc = ? AND to_doc = ? AND deleted_at IS NULL`, []any{p.TenantID, f.id, t.id}
		if relation != "" {
			q, args = q+` AND relation = ?`, append(args, relation)
		}
		res, err := tx.ExecContext(ctx, g.d.Rewrite(q), args...)
		if err != nil {
			return err
		}
		deleted, err := res.RowsAffected()
		if err != nil || deleted == 0 {
			return err
		}
		n = int(deleted)
		return g.touch(ctx, tx, p, f, t)
	})
	return n, err
}

// query runs edgeSelect with extra conditions (and their arguments) after the
// read joins on both endpoints; extra must filter tombstoned edges unless wanted.
func (g *GraphSQL) query(ctx context.Context, p rag.Principal, extra string, extraArgs ...any) ([]Edge, error) {
	groups, err := GroupsJSON(p)
	if err != nil {
		return nil, err
	}
	q := strings.NewReplacer("{aclf}", acl("f", "read"), "{aclt}", acl("t", "read")).Replace(edgeSelect) + extra + edgeOrder
	args := append([]any{p.TenantID, p.BypassACL(), groups, p.BypassACL(), groups}, extraArgs...)
	rows, err := g.ro.QueryContext(ctx, g.d.Rewrite(q), args...)
	if err != nil {
		return nil, fmt.Errorf("edges: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Edge
	for rows.Next() {
		var e Edge
		if err := rows.Scan(&e.FromID, &e.ToID, &e.From.Collection, &e.From.Path, &e.To.Collection, &e.To.Path,
			&e.Relation, &e.Origin, &e.CreatedBy, timeScan{&e.CreatedAt}, timeScan{&e.UpdatedAt}, &e.Deleted); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// Edges implements Graph.
func (g *GraphSQL) Edges(ctx context.Context, p rag.Principal, ids []rag.DocumentID) ([]Edge, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	b, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	return g.query(ctx, p, liveEdge+` AND (e.from_doc IN ({groups}) OR e.to_doc IN ({groups}))`, string(b), string(b))
}

// liveEdge is the condition every read but SyncEdges adds.
const liveEdge = ` AND e.deleted_at IS NULL`

// SyncEdges implements Graph.
func (g *GraphSQL) SyncEdges(ctx context.Context, p rag.Principal, id rag.DocumentID) ([]Edge, error) {
	return g.query(ctx, p, ` AND (e.from_doc = ? OR e.to_doc = ?)`, id, id)
}

// GraphMap implements Graph.
func (g *GraphSQL) GraphMap(ctx context.Context, p rag.Principal, collections []string, limit int) ([]GraphNode, []Edge, error) {
	var edges []Edge
	var err error
	if len(collections) == 0 {
		edges, err = g.query(ctx, p, liveEdge)
	} else {
		var b []byte
		if b, err = json.Marshal(collections); err == nil {
			edges, err = g.query(ctx, p, liveEdge+` AND fc.name IN ({groups}) AND tc.name IN ({groups})`, string(b), string(b))
		}
	}
	if err != nil {
		return nil, nil, err
	}
	nodes := map[rag.DocumentID]*GraphNode{}
	count := func(id rag.DocumentID, ref rag.DocRef) {
		if nodes[id] == nil {
			nodes[id] = &GraphNode{ID: id, Ref: ref}
		}
		nodes[id].Degree++
	}
	for _, e := range edges {
		count(e.FromID, e.From)
		count(e.ToID, e.To)
	}
	top := make([]GraphNode, 0, len(nodes))
	for _, n := range nodes {
		top = append(top, *n)
	}
	slices.SortFunc(top, func(a, b GraphNode) int {
		if a.Degree != b.Degree {
			return b.Degree - a.Degree
		}
		if c := strings.Compare(a.Ref.Collection, b.Ref.Collection); c != 0 {
			return c
		}
		return strings.Compare(a.Ref.Path, b.Ref.Path)
	})
	if limit >= 1 && len(top) > limit {
		top = top[:limit]
	}
	kept := make(map[rag.DocumentID]bool, len(top))
	for _, n := range top {
		kept[n.ID] = true
	}
	among := edges[:0]
	for _, e := range edges {
		if kept[e.FromID] && kept[e.ToID] {
			among = append(among, e)
		}
	}
	return top, among, nil
}
