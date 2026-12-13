package web_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/szymonrychu/any-rag/internal/rag"
)

var (
	selfRef  = rag.DocRef{Collection: "docs", Path: "dir/a b.md"}
	relLinks = []rag.Link{
		{From: selfRef, To: rag.DocRef{Collection: "docs", Path: "base.md"}, Relation: rag.RelationBuildsOn, Origin: "manual"},
		{From: rag.DocRef{Collection: "notes", Path: "later.md"}, To: selfRef, Relation: rag.RelationSupersedes, Origin: "ingest"},
		{From: selfRef, To: rag.DocRef{Collection: "docs", Path: "x1.md"}, Relation: rag.RelationSeeAlso},
		{From: selfRef, To: rag.DocRef{Collection: "docs", Path: "x2.md"}, Relation: rag.RelationSeeAlso},
		{From: selfRef, To: rag.DocRef{Collection: "docs", Path: "x3.md"}, Relation: rag.RelationSeeAlso},
		{From: selfRef, To: rag.DocRef{Collection: "docs", Path: "x3.md"}, Relation: rag.RelationSeeAlso, Origin: "ingest"},
	}
)

// relatedService gives the fake document links and one meta label.
type relatedService struct{ fakeService }

func (*relatedService) Search(context.Context, rag.Principal, rag.SearchRequest) ([]rag.SearchHit, error) {
	return []rag.SearchHit{{Collection: "docs", Path: "dir/a b.md", Snippet: "alpha", Chunk: rag.Chunk{ID: "c1"}, Links: relLinks}}, nil
}

func (*relatedService) Links(_ context.Context, _ rag.Principal, ref rag.DocRef) ([]rag.Link, error) {
	return relLinks, nil
}

func (*relatedService) FindByMeta(_ context.Context, _ rag.Principal, q rag.MetaQuery) (rag.MetaPage, error) {
	if q.Key != "topic" || q.Value == nil || *q.Value != "<b>x</b>" {
		return rag.MetaPage{}, nil
	}
	return rag.MetaPage{Documents: []rag.Document{{Collection: "docs", Path: "sibling.md"}}, NextCursor: "n1"}, nil
}

func TestSearchResultListsRelatedDocumentsWithRelationAndDirection(t *testing.T) {
	base, c := start(t, &relatedService{}, local(), 0)
	_, body := get(t, c, base+"/search?q=alpha", "HX-Request", "true")
	for _, want := range []string{
		`title="this document builds_on base.md"`, `>builds_on</span> <a href="/documents/docs/base.md">base.md</a>`,
		`title="later.md supersedes this document"`, `>in: supersedes</span> <a href="/documents/notes/later.md">later.md</a> <span class="badge coll">notes</span> <span class="badge">ingest</span>`,
		`<summary>1 more</summary>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("results lack %q: %s", want, body)
		}
	}
	// One entry per document, relation and direction, whatever the origin.
	if n := strings.Count(body, `href="/documents/docs/x3.md"`); n != 1 {
		t.Errorf("x3.md listed %d times", n)
	}
	// Outgoing links come before incoming ones.
	if strings.Index(body, "base.md") > strings.Index(body, "later.md") {
		t.Errorf("incoming link listed before outgoing")
	}
}

func TestDocumentPageGroupsRelatedByDirection(t *testing.T) {
	base, c := start(t, &relatedService{}, local(), 0)
	_, body := get(t, c, base+"/documents/docs/dir/a%20b.md")
	out, in := strings.Index(body, "This document links to"), strings.Index(body, "Linked from")
	if out < 0 || in < out {
		t.Fatalf("related panel lacks ordered groups: %s", body)
	}
	if b, l := strings.Index(body, `href="/documents/docs/base.md"`), strings.Index(body, `href="/documents/notes/later.md"`); b < out || b > in || l < in {
		t.Errorf("links in the wrong group: %s", body)
	}
}

func TestDocumentPageWithoutLinksSaysSo(t *testing.T) {
	base, c := start(t, &fakeService{}, local(), 0)
	_, body := get(t, c, base+"/documents/docs/dir/a%20b.md")
	if !strings.Contains(body, "No linked documents.") {
		t.Errorf("empty related panel not explained: %s", body)
	}
}

func TestMetaValueLeadsToDocumentsSharingIt(t *testing.T) {
	base, c := start(t, &relatedService{}, local(), 0)
	_, body := get(t, c, base+"/documents/docs/dir/a%20b.md")
	href := `href="/meta?key=topic&amp;value=%3Cb%3Ex%3C%2Fb%3E"`
	if !strings.Contains(body, href) {
		t.Fatalf("meta value is not a link %s: %s", href, body)
	}
	resp, body := get(t, c, base+"/meta?key=topic&value=%3Cb%3Ex%3C%2Fb%3E")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("meta page = %d", resp.StatusCode)
	}
	for _, want := range []string{`href="/documents/docs/sibling.md"`, `href="/meta?cursor=n1&amp;key=topic&amp;value=%3Cb%3Ex%3C%2Fb%3E"`, "&lt;b&gt;x&lt;/b&gt;"} {
		if !strings.Contains(body, want) {
			t.Errorf("meta page lacks %q: %s", want, body)
		}
	}
	if resp, _ := get(t, c, base+"/meta?key=BAD%20KEY"); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("invalid key = %d, want 400", resp.StatusCode)
	}
}
