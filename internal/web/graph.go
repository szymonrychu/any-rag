package web

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/szymonrychu/any-rag/internal/rag"
)

// allMethods is the full retrieval set, the default of the search form.
var allMethods = []rag.SearchMethod{rag.SearchVector, rag.SearchLexical, rag.SearchGraph}

// via tells which retrieval methods found a hit and, for a graph hit, the
// stored link that connected it to another hit of the same result list.
type via struct {
	Methods  []string
	Relation rag.Relation
	Seed     string
}

func (v via) String() string {
	s := strings.Join(v.Methods, ", ")
	if v.Seed != "" {
		s += ": " + string(v.Relation) + " from " + v.Seed
	}
	return s
}

// viaOf derives the methods of hit i from the engine flags: vector when it
// has a similarity, lexical, graph. The graph relation and seed are the stored
// link to another hit that was itself found by vector or lexical search, when
// the result list holds one.
func viaOf(hits []rag.SearchHit, i int) via {
	h := hits[i]
	var v via
	if h.Similarity > 0 {
		v.Methods = append(v.Methods, "vector")
	}
	if h.LexicalMatched {
		v.Methods = append(v.Methods, "lexical")
	}
	if !h.GraphMatched {
		return v
	}
	v.Methods = append(v.Methods, "graph")
	self := h.Collection + "/" + h.Path
	for _, l := range h.Links {
		for _, other := range []rag.DocRef{l.From, l.To} {
			id := other.Collection + "/" + other.Path
			if id == self {
				continue
			}
			for j, o := range hits {
				if j != i && o.Collection+"/"+o.Path == id && (o.Similarity > 0 || o.LexicalMatched) {
					v.Relation, v.Seed = l.Relation, id
					return v
				}
			}
		}
	}
	return v
}

// graphNode is one document of the graph, or the query node. Label is the
// short name drawn on the canvas; Collection and Path name the document in
// full for the hover title and the details panel.
type graphNode struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	Collection string `json:"collection,omitempty"`
	Path       string `json:"path,omitempty"`
	URL        string `json:"url,omitempty"`
	Degree     int    `json:"degree"`
}

type graphEdge struct {
	ID     string `json:"id"`
	Source string `json:"source"`
	Target string `json:"target"`
	Label  string `json:"label"`
	Dashed bool   `json:"dashed,omitempty"`
}

type graphData struct {
	Nodes []graphNode `json:"nodes"`
	Edges []graphEdge `json:"edges"`
}

func nodeID(r rag.DocRef) string { return r.Collection + "/" + r.Path }

func docNode(r rag.DocRef, degree int) graphNode {
	return graphNode{ID: nodeID(r), Label: shortName(r.Path), Collection: r.Collection, Path: r.Path, URL: docURL(r.Collection, r.Path, "", ""), Degree: degree}
}

// shortName is the file name of a document path without its Markdown
// extension, the label the graph draws; the full path is in the details.
func shortName(p string) string {
	if i := strings.LastIndexByte(p, '/'); i >= 0 && i < len(p)-1 {
		p = p[i+1:]
	}
	for _, ext := range []string{".md", ".markdown"} {
		if len(p) > len(ext) && strings.EqualFold(p[len(p)-len(ext):], ext) {
			return p[:len(p)-len(ext)]
		}
	}
	return p
}

func linkEdge(l rag.Link) graphEdge {
	rel := string(l.Relation)
	return graphEdge{ID: nodeID(l.From) + ">" + nodeID(l.To) + ">" + rel, Source: nodeID(l.From), Target: nodeID(l.To), Label: rel, Dashed: l.Origin == "ingest"}
}

// methodsOf reads the repeated method parameter; none ticked means all.
func methodsOf(q url.Values) ([]rag.SearchMethod, error) {
	var out []rag.SearchMethod
	for _, m := range q["method"] {
		if !rag.SearchMethod(m).Valid() {
			return nil, badRequest{"unknown method"}
		}
		out = append(out, rag.SearchMethod(m))
	}
	if len(out) == 0 {
		return allMethods, nil
	}
	return out, nil
}

// graphPage serves the container; graph.js fetches the data from data-src.
func (h *handler) graphPage(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	src := "/graph/data"
	if r.URL.RawQuery != "" {
		src += "?" + r.URL.RawQuery
	}
	q := r.URL.Query()
	cols, err := h.o.Service.ListCollections(r.Context(), p)
	if err != nil {
		return err
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	h.render(w, r, http.StatusOK, "graph.html", map[string]any{
		"Title": "Graph", "Subject": p.Subject, "Src": src, "Query": q.Get("q"), "Methods": q["method"],
		"Collection": q.Get("collection"), "Collections": cols, "Limit": limit, "Limits": []int{50, 100, 200},
	})
	return nil
}

// graphJSON is the map of the most linked documents, or with q the subgraph
// of a search: a query node, an edge to each hit labelled with its methods
// and the stored links among the hits.
func (h *handler) graphJSON(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	var cols []string
	if c := q.Get("collection"); c != "" {
		cols = []string{c}
	}
	out := graphData{Nodes: []graphNode{}, Edges: []graphEdge{}}
	if query := strings.TrimSpace(q.Get("q")); query != "" {
		methods, err := methodsOf(q)
		if err != nil {
			return err
		}
		hits, err := h.o.Service.Search(r.Context(), p, rag.SearchRequest{Query: query, Collections: cols, Methods: methods, Limit: 20})
		if err != nil {
			return err
		}
		out.Nodes = append(out.Nodes, graphNode{ID: "query", Label: query})
		seen, links := map[string]bool{}, map[string]bool{}
		for i, x := range hits {
			ref := rag.DocRef{Collection: x.Collection, Path: x.Path}
			if !seen[nodeID(ref)] {
				seen[nodeID(ref)] = true
				out.Nodes = append(out.Nodes, docNode(ref, 0))
				if m := viaOf(hits, i).Methods; len(m) > 0 {
					out.Edges = append(out.Edges, graphEdge{ID: "query>" + nodeID(ref), Source: "query", Target: nodeID(ref), Label: strings.Join(m, ", ")})
				}
			}
		}
		for _, x := range hits {
			for _, l := range x.Links {
				e := linkEdge(l)
				if seen[e.Source] && seen[e.Target] && !links[e.ID] {
					links[e.ID] = true
					out.Edges = append(out.Edges, e)
				}
			}
		}
	} else {
		limit, _ := strconv.Atoi(q.Get("limit"))
		g, err := h.o.Service.Graph(r.Context(), p, rag.GraphRequest{Collections: cols, Limit: limit})
		if err != nil {
			return err
		}
		for _, n := range g.Nodes {
			out.Nodes = append(out.Nodes, docNode(rag.DocRef{Collection: n.Collection, Path: n.Path}, n.Degree))
		}
		for _, l := range g.Edges {
			out.Edges = append(out.Edges, linkEdge(l))
		}
	}
	w.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(w).Encode(out)
}

func methodStrings(ms []rag.SearchMethod) []string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = string(m)
	}
	return out
}
