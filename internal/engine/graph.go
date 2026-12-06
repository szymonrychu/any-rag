package engine

import (
	"context"
	"fmt"

	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
)

// Graph limits: the default and the most a caller may ask for.
const (
	defaultGraphLimit = 50
	maxGraphLimit     = 200
)

// Link adds a link from a document the principal may write.
func (e *Engine) Link(ctx context.Context, p rag.Principal, l rag.Link) error {
	l.Origin = store.OriginManual
	return e.link(ctx, p, l)
}

// link is Link keeping l.Origin (sync applies the sender's origin).
func (e *Engine) link(ctx context.Context, p rag.Principal, l rag.Link) error {
	if _, err := e.rules.AuthorizeWrite(p, l.From); err != nil {
		return err
	}
	_, err := e.st.Link(ctx, p, store.Edge{From: l.From, To: l.To, Relation: l.Relation, Origin: l.Origin})
	return err
}

// Unlink removes the links from -> to and returns how many it removed.
func (e *Engine) Unlink(ctx context.Context, p rag.Principal, from, to rag.DocRef, relation rag.Relation) (int, error) {
	if _, err := e.rules.AuthorizeWrite(p, from); err != nil {
		return 0, err
	}
	return e.st.Unlink(ctx, p, from, to, relation)
}

// Links returns the readable links touching ref, both directions.
func (e *Engine) Links(ctx context.Context, p rag.Principal, ref rag.DocRef) ([]rag.Link, error) {
	doc, err := e.st.GetDocument(ctx, p, ref)
	if err != nil {
		return nil, err
	}
	edges, err := e.st.Edges(ctx, p, []rag.DocumentID{doc.ID})
	if err != nil {
		return nil, err
	}
	return links(edges), nil
}

// Graph returns the most linked documents, at most 200 (default 50).
func (e *Engine) Graph(ctx context.Context, p rag.Principal, req rag.GraphRequest) (rag.Graph, error) {
	limit := req.Limit
	if limit < 1 {
		limit = defaultGraphLimit
	}
	nodes, edges, err := e.st.GraphMap(ctx, p, req.Collections, min(limit, maxGraphLimit))
	if err != nil {
		return rag.Graph{}, err
	}
	g := rag.Graph{Nodes: make([]rag.GraphNode, len(nodes)), Edges: links(edges)}
	for i, n := range nodes {
		g.Nodes[i] = rag.GraphNode{Collection: n.Ref.Collection, Path: n.Ref.Path, Degree: n.Degree}
	}
	return g, nil
}

func links(edges []store.Edge) []rag.Link {
	out := make([]rag.Link, len(edges))
	for i, e := range edges {
		out[i] = rag.Link{From: e.From, To: e.To, Relation: e.Relation, Origin: e.Origin, CreatedBy: e.CreatedBy, CreatedAt: e.CreatedAt}
	}
	return out
}

// checkIngestLinks fails before anything is written when a link has an
// invalid relation or a target that is missing, tombstoned or unreadable.
func (e *Engine) checkIngestLinks(ctx context.Context, p rag.Principal, ref rag.DocRef, ls []rag.Link) error {
	for _, l := range ls {
		if l.Relation != "" && !l.Relation.Valid() {
			return fmt.Errorf("%s/%s: link relation %q: %w", ref.Collection, ref.Path, l.Relation, rag.ErrInvalid)
		}
		if l.To == ref {
			return fmt.Errorf("%s/%s: link to itself: %w", ref.Collection, ref.Path, rag.ErrInvalid)
		}
		if err := e.readable(ctx, p, l.To); err != nil {
			return fmt.Errorf("%s/%s: link target %s/%s: %w", ref.Collection, ref.Path, l.To.Collection, l.To.Path, err)
		}
	}
	return nil
}

// linkIngested adds the links of an ingested file with origin ingest.
func (e *Engine) linkIngested(ctx context.Context, p rag.Principal, ref rag.DocRef, ls []rag.Link) error {
	for _, l := range ls {
		if _, err := e.st.Link(ctx, p, store.Edge{From: ref, To: l.To, Relation: l.Relation, Origin: store.OriginIngest}); err != nil {
			return err
		}
	}
	return nil
}
