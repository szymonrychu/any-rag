package web

import (
	"cmp"
	"net/http"
	"net/url"
	"slices"

	"github.com/szymonrychu/any-rag/internal/rag"
)

// relatedShown is how many related documents a search result card lists
// before the rest fold under "more".
const relatedShown = 4

// Related is one document linked to the one shown, seen from that document:
// Out means this document links to the other ("this builds_on other"), In
// means the other links to this one ("other builds_on this").
type Related struct {
	Relation   rag.Relation `json:"relation"`
	Out        bool         `json:"out"`
	Ingest     bool         `json:"ingest"`
	Collection string       `json:"collection"`
	Path       string       `json:"path"`
	URL        string       `json:"-"`
	// Foreign marks a document of another collection than the shown one.
	Foreign bool `json:"foreign"`
}

// related turns the links touching self into one entry per other document,
// relation and direction, outgoing first, then by relation order and path.
func related(self rag.DocRef, links []rag.Link) []Related {
	out := make([]Related, 0, len(links))
	seen := map[Related]bool{}
	for _, l := range links {
		other, isOut := l.To, true
		switch {
		case l.From == self:
		case l.To == self:
			other, isOut = l.From, false
		default:
			continue
		}
		rel := l.Relation
		if rel == "" {
			rel = rag.RelationRelatesTo
		}
		r := Related{Relation: rel, Out: isOut, Ingest: l.Origin == "ingest", Collection: other.Collection, Path: other.Path,
			URL: docURL(other.Collection, other.Path, "", 0, ""), Foreign: other.Collection != self.Collection}
		key := r
		key.Ingest = false
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, r)
	}
	order := rag.Relations()
	slices.SortFunc(out, func(a, b Related) int {
		if a.Out != b.Out {
			if a.Out {
				return -1
			}
			return 1
		}
		return cmp.Or(
			cmp.Compare(slices.Index(order, a.Relation), slices.Index(order, b.Relation)),
			cmp.Compare(a.Collection, b.Collection),
			cmp.Compare(a.Path, b.Path))
	})
	return out
}

// splitRelated returns the first n entries and the rest.
func splitRelated(rs []Related, n int) (head, rest []Related) {
	if len(rs) <= n {
		return rs, nil
	}
	return rs[:n], rs[n:]
}

// hitRelated is how hit i was found and its related documents, the first
// relatedShown and the rest.
func hitRelated(hits []rag.SearchHit, i int) (v via, head, rest []Related) {
	x := hits[i]
	head, rest = splitRelated(related(rag.DocRef{Collection: x.Collection, Path: x.Path}, x.Links), relatedShown)
	return viaOf(hits, i), head, rest
}

// splitDirections separates the output of related into outgoing and incoming.
func splitDirections(rs []Related) (out, in []Related) {
	n := slices.IndexFunc(rs, func(x Related) bool { return !x.Out })
	if n < 0 {
		n = len(rs)
	}
	return rs[:n], rs[n:]
}

// metaURL is the page listing the documents whose meta key holds value.
func metaURL(key, value string) string {
	return "/meta?" + url.Values{"key": {key}, "value": {value}}.Encode()
}

// metaPage lists the readable documents sharing one public meta key and value,
// so a label such as a parent or map id can be followed to its siblings.
func (h *handler) metaPage(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	key := q.Get("key")
	if !rag.ValidMetaKey(key) {
		return badRequest{"invalid meta key"}
	}
	mq := rag.MetaQuery{Key: key, Cursor: q.Get("cursor"), Limit: 100}
	if q.Has("value") {
		v := q.Get("value")
		mq.Value = &v
	}
	page, err := h.o.Service.FindByMeta(r.Context(), p, mq)
	if err != nil {
		return err
	}
	type row struct{ Collection, Path, URL string }
	rows := make([]row, len(page.Documents))
	for i, d := range page.Documents {
		rows[i] = row{d.Collection, d.Path, docURL(d.Collection, d.Path, "", 0, "")}
	}
	data := map[string]any{"Title": "Meta " + key, "Subject": p.Subject, "Key": key, "Value": mq.Value, "Docs": rows}
	if page.NextCursor != "" {
		nq := url.Values{"key": {key}, "cursor": {page.NextCursor}}
		if mq.Value != nil {
			nq.Set("value", *mq.Value)
		}
		data["Next"] = "/meta?" + nq.Encode()
	}
	h.render(w, r, http.StatusOK, "meta.html", data)
	return nil
}
