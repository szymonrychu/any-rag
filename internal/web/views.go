package web

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/szymonrychu/any-rag/internal/api"
	"github.com/szymonrychu/any-rag/internal/rag"
)

func NewViews(o Options) http.Handler {
	if o.MaxUpload <= 0 {
		o.MaxUpload = api.DefaultMaxUpload
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	h := &handler{o: o}
	mux := http.NewServeMux()
	mux.HandleFunc("/", h.view(func(*handler, rag.Principal, http.ResponseWriter, *http.Request) error { return rag.ErrNotFound }))
	mux.HandleFunc("GET /views/graph", h.view((*handler).graphView))
	mux.HandleFunc("POST /views/search", h.view((*handler).searchView))
	mux.HandleFunc("GET /views/document/{collection}/{path...}", h.view((*handler).documentView))
	mux.HandleFunc("GET /views/graph-style", h.view((*handler).graphStyleView))
	return mux
}

func (h *handler) view(f pageFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, err := h.o.Auth(r)
		if err == nil {
			r.Body = http.MaxBytesReader(w, r.Body, h.o.MaxUpload)
			err = f(h, p, w, r)
		}
		if err != nil {
			api.Fail(w, r, err, h.o.Resource, h.o.Log)
		}
	}
}

func writeView(w http.ResponseWriter, v any) error {
	w.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(w).Encode(v)
}

var collectionRoles = []string{"primary", "secondary", "tertiary", "error", "primary-container", "secondary-container", "tertiary-container", "error-container"}

const querySlot = -1

type viewNode struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	Kind       string `json:"kind"`
	Collection string `json:"collection,omitempty"`
	Path       string `json:"path,omitempty"`
	Degree     int    `json:"degree"`
	Slot       int    `json:"slot"`
}

type viewEdge struct {
	ID      string  `json:"id"`
	Source  string  `json:"source"`
	Target  string  `json:"target"`
	Label   string  `json:"label"`
	Kind    string  `json:"kind"`
	Dashed  bool    `json:"dashed,omitempty"`
	Similar bool    `json:"similar,omitempty"`
	Score   float64 `json:"score,omitempty"`
}

type graphLayout struct {
	Mode string `json:"mode"`
}

type graphView struct {
	Nodes  []viewNode  `json:"nodes"`
	Edges  []viewEdge  `json:"edges"`
	Layout graphLayout `json:"layout"`
}

func (h *handler) graphView(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	g, err := h.buildGraph(r.Context(), p, q)
	if err != nil {
		return err
	}
	var cols []string
	for _, n := range g.Nodes {
		if n.Collection != "" && !slices.Contains(cols, n.Collection) {
			cols = append(cols, n.Collection)
		}
	}
	slices.Sort(cols)
	out := graphView{Nodes: make([]viewNode, len(g.Nodes)), Edges: make([]viewEdge, len(g.Edges)), Layout: graphLayout{Mode: "map"}}
	for i, n := range g.Nodes {
		vn := viewNode{ID: n.ID, Label: n.Label, Kind: "document", Collection: n.Collection, Path: n.Path, Degree: n.Degree}
		if n.ID == "query" {
			vn.Kind, vn.Slot = "query", querySlot
			out.Layout.Mode = "search"
		} else {
			vn.Slot = slices.Index(cols, n.Collection) % len(collectionRoles)
		}
		out.Nodes[i] = vn
	}
	for i, e := range g.Edges {
		kind := "link"
		switch {
		case e.Similar:
			kind = "similar"
		case e.Source == "query":
			kind = "query"
		}
		out.Edges[i] = viewEdge{ID: e.ID, Source: e.Source, Target: e.Target, Label: e.Label, Kind: kind, Dashed: e.Dashed, Similar: e.Similar, Score: e.Score}
	}
	return writeView(w, out)
}

type span struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

func spans(segs []Seg) []span {
	out := []span{}
	pos := 0
	for _, s := range segs {
		n := len(utf16.Encode([]rune(s.Text)))
		if s.Match {
			out = append(out, span{pos, pos + n})
		}
		pos += n
	}
	return out
}

type hitView struct {
	Collection string    `json:"collection"`
	Path       string    `json:"path"`
	ChunkID    string    `json:"chunk_id"`
	Heading    string    `json:"heading_path"`
	Score      float64   `json:"score"`
	Snippet    string    `json:"snippet"`
	Highlights []span    `json:"highlights"`
	Via        via       `json:"via"`
	Related    []Related `json:"related"`
	More       []Related `json:"more"`
}

func (h *handler) searchView(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	var req rag.SearchRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return api.Invalid("invalid JSON body: " + err.Error())
	}
	if strings.TrimSpace(req.Query) == "" && len(req.Queries) == 0 {
		return api.Invalid("query or queries is required")
	}
	for _, m := range req.Methods {
		if !m.Valid() {
			return api.Invalid("unknown method " + string(m))
		}
	}
	hits, err := h.o.Service.Search(r.Context(), p, req)
	if err != nil {
		return err
	}
	out := struct {
		Hits []hitView `json:"hits"`
	}{make([]hitView, len(hits))}
	for i, x := range hits {
		v, rel, more := hitRelated(hits, i)
		v.Methods = nonNil(v.Methods)
		out.Hits[i] = hitView{x.Collection, x.Path, string(x.Chunk.ID), x.Chunk.HeadingPath, x.Score, x.Snippet, spans(highlight(x.Snippet, req.Query)), v, nonNil(rel), nonNil(more)}
	}
	return writeView(w, out)
}

type similarView struct {
	Collection string  `json:"collection"`
	Path       string  `json:"path"`
	Score      float64 `json:"score"`
}

type documentView struct {
	Collection  string            `json:"collection"`
	Path        string            `json:"path"`
	Status      string            `json:"status"`
	Deleted     bool              `json:"deleted"`
	Version     int64             `json:"version"`
	SizeBytes   int64             `json:"size_bytes"`
	UpdatedAt   string            `json:"updated_at"`
	ReadGroups  []string          `json:"read_groups"`
	FrontMatter map[string]any    `json:"front_matter,omitempty"`
	Meta        map[string]string `json:"meta,omitempty"`
	Lines       []srcLine         `json:"lines"`
	Range       *span             `json:"range,omitempty"`
	Chunk       *chunkView        `json:"chunk,omitempty"`
	Out         []Related         `json:"out"`
	In          []Related         `json:"in"`
	Similar     []similarView     `json:"similar"`
}

type chunkView struct {
	ID          string `json:"id"`
	HeadingPath string `json:"heading_path"`
	Text        string `json:"text"`
	StartLine   int    `json:"start_line"`
	EndLine     int    `json:"end_line"`
}

const similarDocs = 200

func (h *handler) documentView(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	ref := rag.DocRef{Collection: r.PathValue("collection"), Path: r.PathValue("path")}
	d, err := h.buildDocument(r.Context(), p, ref, r.URL.Query().Get("chunk"))
	if err != nil {
		return err
	}
	doc := d.Doc
	out := documentView{
		Collection: doc.Collection, Path: doc.Path, Status: string(doc.Status), Deleted: doc.Deleted, Version: doc.Version, SizeBytes: doc.SizeBytes,
		UpdatedAt: doc.UpdatedAt.UTC().Format("2006-01-02T15:04:05Z"), ReadGroups: nonNil(doc.ReadGroups), FrontMatter: doc.FrontMatter, Meta: doc.Meta,
		Lines: nonNil(d.Lines), Out: nonNil(d.Out), In: nonNil(d.In), Similar: h.similarTo(r, p, ref, d),
	}
	if c := d.Chunk; c != nil {
		out.Range = &span{c.StartLine, c.EndLine}
		out.Chunk = &chunkView{string(c.ID), c.HeadingPath, c.Text, c.StartLine, c.EndLine}
	}
	return writeView(w, out)
}

func (h *handler) similarTo(r *http.Request, p rag.Principal, self rag.DocRef, d documentData) []similarView {
	out := []similarView{}
	docs := []rag.DocRef{self}
	for _, x := range append(slices.Clone(d.Out), d.In...) {
		o := rag.DocRef{Collection: x.Collection, Path: x.Path}
		if len(docs) < similarDocs && !slices.Contains(docs, o) {
			docs = append(docs, o)
		}
	}
	if len(docs) < 2 {
		return out
	}
	sim, err := h.o.Service.Similar(r.Context(), p, rag.SimilarRequest{Docs: docs})
	if err != nil {
		h.o.Log.Warn("document similar failed", "error", err)
		return out
	}
	for _, l := range sim {
		switch self {
		case l.From:
			out = append(out, similarView{l.To.Collection, l.To.Path, l.Score})
		case l.To:
			out = append(out, similarView{l.From.Collection, l.From.Path, l.Score})
		}
	}
	return out
}

type styleRule struct {
	Selector string         `json:"selector"`
	Style    map[string]any `json:"style"`
}

type graphStyle struct {
	Selectors []styleRule    `json:"selectors"`
	Colors    []string       `json:"colors"`
	Sizes     map[string]any `json:"sizes"`
	Edges     map[string]any `json:"edges"`
	Layout    map[string]any `json:"layout"`
}

var style = graphStyle{
	Selectors: []styleRule{
		{"node", map[string]any{"shape": "ellipse", "border-width": 1, "border-color": "surface", "color": "on-surface", "text-outline-color": "surface", "text-outline-width": 2, "text-valign": "bottom"}},
		{`node[kind = "query"]`, map[string]any{"shape": "diamond", "background-color": "error", "width": 26, "height": 26}},
		{"edge", map[string]any{"width": 1, "line-color": "outline-variant", "target-arrow-color": "outline-variant", "target-arrow-shape": "triangle", "curve-style": "bezier", "opacity": 0.55}},
		{"edge[?dashed]", map[string]any{"line-style": "dashed"}},
		{`edge[kind = "query"]`, map[string]any{"line-style": "dotted", "target-arrow-shape": "none"}},
		{`edge[kind = "similar"]`, map[string]any{"line-color": "tertiary", "target-arrow-shape": "none", "opacity": 0.3}},
		{"node:selected", map[string]any{"border-width": 3, "border-color": "primary"}},
	},
	Colors: collectionRoles,
	Sizes: map[string]any{
		"node":  map[string]any{"min": 10, "max": 36, "perSqrtDegree": 4},
		"query": 26,
	},
	Edges: map[string]any{
		"width":        1,
		"highlight":    map[string]any{"width": 2, "color": "primary"},
		"similarWidth": map[string]any{"base": 0.6, "perScoreAboveHalf": 3},
	},
	Layout: map[string]any{
		"name": "fcose", "quality": "default", "randomize": true, "animate": true, "animationDuration": 400,
		"nodeDimensionsIncludeLabels": false, "packComponents": true, "tile": true, "tilingPaddingVertical": 14, "tilingPaddingHorizontal": 14,
		"nodeRepulsion": 20000, "idealEdgeLength": map[string]any{"link": 90, "similar": 140}, "edgeElasticity": map[string]any{"link": 0.4, "similar": 0.15},
		"gravity": 0.3, "gravityRange": 3.2, "nodeSeparation": 80, "numIter": 2500, "padding": 24,
	},
}

func (h *handler) graphStyleView(_ rag.Principal, w http.ResponseWriter, _ *http.Request) error {
	return writeView(w, style)
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
