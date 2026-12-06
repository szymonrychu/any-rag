package cli_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/auth/authtest"
	"github.com/szymonrychu/any-rag/internal/cli"
)

// syncServer runs serve with OIDC (tenant from the org claim, default tenant
// without it) and rules under which secret/** needs group s to read.
func syncServer(t *testing.T) (string, *authtest.Issuer) {
	t.Helper()
	iss := authtest.New(t)
	cfg := "embedders:\n  e: {kind: local, model: m}\ncollections:\n  - {name: docs, embedder: e}\n" +
		"access:\n  admins: [admins]\n  rules:\n    - {collection: '*', path: 'secret/**', read: [s], write: [w]}\n" +
		"    - {collection: '*', path: '**', read: [r], write: [w]}\n" +
		"server:\n  public_url: https://rag.example.com\n" +
		"auth:\n  oidc: {issuer: '" + iss.URL + "', audience: " + authtest.Audience + ", client_id: any-rag-ui}\n  claims: {groups: groups, tenant: org}\n" +
		"ui:\n  session_key: " + strings.Repeat("s", 32) + "\n"
	base, _, _ := startServe(t, cfg, "127.0.0.1:0")
	return base, iss
}

// peer is a local instance (its own SQLite database) that syncs with a remote.
type peer struct {
	t   *testing.T
	cfg string
}

func newPeer(t *testing.T, embedURL string) *peer {
	t.Helper()
	db := filepath.ToSlash(filepath.Join(t.TempDir(), "p.db"))
	return &peer{t: t, cfg: cfgFile(t, fmt.Sprintf("database: {driver: sqlite, url: 'file:%s'}\n"+
		"embedders:\n  stub: {kind: openai, base_url: '%s', model: m, dimensions: 8}\ncollections:\n  - {name: docs, embedder: stub}\n"+
		"access:\n  rules:\n    - {collection: '*', path: '**', read: [eng], write: [eng]}\n", db, embedURL))}
}

func (p *peer) run(stdin string, args ...string) (string, error) {
	p.t.Helper()
	var out bytes.Buffer
	root := cli.NewRootCmd()
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetIn(strings.NewReader(stdin))
	root.SetArgs(append(args, "--config", p.cfg))
	err := root.Execute()
	return out.String(), err
}

func (p *peer) must(args ...string) string {
	p.t.Helper()
	out, err := p.run("", args...)
	if err != nil {
		p.t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return out
}

func (p *peer) put(path, body string) {
	p.t.Helper()
	if out, err := p.run(body, "ingest", "-", "--path", path, "--collection", "docs"); err != nil {
		p.t.Fatalf("ingest %s: %v\n%s", path, err, out)
	}
}

// hash is the document's content hash, "" when it is absent or deleted.
func (p *peer) hash(path string) string {
	p.t.Helper()
	out, err := p.run("", "get", "docs/"+path, "-o", "json")
	var d struct {
		ContentHash string `json:"content_hash"`
		Deleted     bool   `json:"deleted"`
	}
	if err != nil || json.Unmarshal([]byte(out), &d) != nil || d.Deleted {
		return ""
	}
	return d.ContentHash
}

func wantReport(t *testing.T, out, want string) {
	t.Helper()
	if !strings.Contains(out, want) {
		t.Fatalf("output %q, want it to contain %q", out, want)
	}
}

// TestPushPullBetweenTwoInstancesThroughServe: two local instances sync
// through a real serve: push, pull (only what the token may read), idempotent
// reruns, delete propagation, and a conflict reported by a dry run, refused,
// overwritten with --force and passed with --skip.
func TestPushPullBetweenTwoInstancesThroughServe(t *testing.T) {
	isolateUserConfig(t)
	base, iss := syncServer(t)
	t.Setenv("ANY_RAG_REMOTE__TOKEN", iss.Token(t, map[string]any{"groups": []string{"w", "r"}}))
	stub := embedStub(t)
	a, b := newPeer(t, stub), newPeer(t, stub)
	sync := func(p *peer, verb string, flags ...string) string {
		t.Helper()
		return p.must(append([]string{verb, "--remote", base, "--collection", "docs"}, flags...)...)
	}

	a.put("a.md", "# A\n\nalpha\n")
	a.put("secret/x.md", "# X\n\nhidden\n")
	wantReport(t, sync(a, "push"), "pushed docs: applied 2")
	wantReport(t, sync(b, "pull"), "pulled docs: applied 1, skipped 0")
	if b.hash("a.md") != a.hash("a.md") || b.hash("secret/x.md") != "" {
		t.Fatalf("after pull: a.md %q, secret/x.md %q; want a.md as on a and no unreadable document", b.hash("a.md"), b.hash("secret/x.md"))
	}
	wantReport(t, sync(a, "push"), "pushed docs: applied 0")
	wantReport(t, sync(b, "pull"), "pulled docs: applied 0")

	a.must("delete", "docs/a.md")
	wantReport(t, sync(a, "push"), "pushed docs: applied 1")
	wantReport(t, sync(b, "pull"), "pulled docs: applied 1")
	if h := b.hash("a.md"); h != "" {
		t.Fatalf("a.md on b after the delete propagated = %q, want deleted", h)
	}

	// b changes c.md on the server after a last had it: a's edit conflicts.
	a.put("c.md", "# C\n\none\n")
	sync(a, "push")
	wantReport(t, sync(b, "pull", "--dry-run"), "pull dry run docs: applied 1")
	if h := b.hash("c.md"); h != "" {
		t.Fatalf("c.md on b after pull --dry-run = %q, want nothing written", h)
	}
	wantReport(t, sync(b, "pull"), "pulled docs: applied 1") // the dry run kept the cursor
	b.put("c.md", "# C\n\ntwo from b\n")
	b.put("c.md", "# C\n\nthree from b\n") // two local edits between syncs still fast-forward
	wantReport(t, sync(b, "push"), "pushed docs: applied 1")
	a.put("c.md", "# C\n\nfour from a\n")
	wantReport(t, sync(a, "push", "--dry-run"), "push dry run docs: applied 0, skipped 0, conflicts 1")
	out, err := a.run("", "push", "--remote", base, "--collection", "docs")
	if err == nil || !strings.Contains(out, "conflict c.md") {
		t.Fatalf("push of a conflicting edit = %q, %v; want an error naming c.md", out, err)
	}
	wantReport(t, sync(a, "push", "--force"), "pushed docs: applied 1")
	sync(b, "pull")
	if b.hash("c.md") != a.hash("c.md") {
		t.Fatal("after push --force and pull, b's c.md differs from a's")
	}
	b.put("c.md", "# C\n\nfive from b\n")
	sync(b, "push")
	a.put("c.md", "# C\n\nsix from a\n")
	wantReport(t, sync(a, "push", "--skip"), "conflict c.md")
	wantReport(t, sync(a, "push"), "pushed docs: applied 0, skipped 0, conflicts 0")

	// A local delete of a document edited on the remote since is a conflict.
	sync(b, "pull")
	b.put("c.md", "# C\n\nseven from b\n")
	sync(b, "push")
	a.must("delete", "docs/c.md")
	out, err = a.run("", "push", "--remote", base, "--collection", "docs")
	if err == nil || !strings.Contains(out, "conflict c.md") {
		t.Fatalf("push of a delete of a remotely edited document = %q, %v; want an error naming c.md", out, err)
	}
	sync(a, "pull")
	if b.hash("c.md") == "" || a.hash("c.md") != b.hash("c.md") {
		t.Fatal("the conflicting delete reached the remote")
	}
}

func TestPushPullOfAnUnknownCollectionFailWithoutASuccessLine(t *testing.T) {
	isolateUserConfig(t)
	base, iss := syncServer(t)
	t.Setenv("ANY_RAG_REMOTE__TOKEN", iss.Token(t, map[string]any{"groups": []string{"w", "r"}}))
	a := newPeer(t, embedStub(t))
	for _, verb := range []string{"push", "pull"} {
		out, err := a.run("", verb, "--remote", base, "--collection", "nope")
		if err == nil || strings.Contains(out, verb+"ed") {
			t.Errorf("%s of an unknown collection = %q, %v; want an error and no success line", verb, out, err)
		}
	}
}

// TestPullFullRemovesDocumentsWhoseTombstonesWereCollected: once the remote's
// GC removed a tombstone, a laggard's pull gets 410; pull --full then removes
// the local copy of the remotely deleted document and keeps a local-only one.
func TestPullFullRemovesDocumentsWhoseTombstonesWereCollected(t *testing.T) {
	isolateUserConfig(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listen := l.Addr().String() // the same address after the restart: the peer key stays
	_ = l.Close()
	db, cfg := filepath.Join(t.TempDir(), "remote.db"), serveCfg+"sync: {tombstone_retention: 1ns}\n"
	base, done, stop := startServeDB(t, cfg, listen, db)
	stub := embedStub(t)
	a, lag := newPeer(t, stub), newPeer(t, stub)
	sync := func(p *peer, verb string, flags ...string) string {
		t.Helper()
		return p.must(append([]string{verb, "--remote", base, "--collection", "docs"}, flags...)...)
	}
	a.put("gone.md", "# Gone\n\nconfidential\n")
	a.put("kept.md", "# Kept\n\nstays\n")
	sync(a, "push")
	lag.put("local.md", "# Local\n\nnever synced\n")
	wantReport(t, sync(lag, "pull"), "pulled docs: applied 2")
	a.must("delete", "docs/gone.md")
	sync(a, "push")

	stop()
	if err := <-done; err != nil {
		t.Fatalf("serve stopped with %v", err)
	}
	base, _, _ = startServeDB(t, cfg, listen, db) // startup queues the tombstone GC
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		resp, err := http.Get(base + "/api/v1/sync/changes?collection=docs&after=1")
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusGone {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("changes after an old cursor = %d, want 410 once the GC ran", resp.StatusCode)
		}
	}
	if out, err := lag.run("", "pull", "--remote", base, "--collection", "docs"); err == nil || !strings.Contains(err.Error(), "pull --full") {
		t.Fatalf("laggard pull = %q, %v; want an error pointing at pull --full", out, err)
	}
	wantReport(t, sync(lag, "pull", "--full"), "removed 1")
	if lag.hash("gone.md") != "" || lag.hash("kept.md") == "" || lag.hash("local.md") == "" {
		t.Fatalf("after pull --full: gone.md %q, kept.md %q, local.md %q; want gone.md removed, the others kept",
			lag.hash("gone.md"), lag.hash("kept.md"), lag.hash("local.md"))
	}
}

// TestSyncStaysInTheTokensTenant: the server applies and serves records only
// in the tenant of the token, whatever the records say, and a local instance
// keeps one cursor per remote tenant.
func TestSyncStaysInTheTokensTenant(t *testing.T) {
	isolateUserConfig(t)
	base, iss := syncServer(t)
	stub := embedStub(t)
	acme := iss.Token(t, map[string]any{"org": "acme", "groups": []string{"admins", "w", "r"}})
	globex := iss.Token(t, map[string]any{"org": "globex", "groups": []string{"admins", "w", "r"}})
	remote := cfgFile(t, "remote:\n  url: "+base+"\n")
	for _, tok := range []string{acme, globex} {
		t.Setenv("ANY_RAG_REMOTE__TOKEN", tok)
		if out, err := runCLI(t, "collections", "create", "docs", "--embedder", "e", "--config", remote); err != nil {
			t.Fatalf("create docs: %v\n%s", err, out)
		}
	}
	as := func(tok string, p *peer, verb string) string {
		t.Helper()
		t.Setenv("ANY_RAG_REMOTE__TOKEN", tok)
		return p.must(verb, "--remote", base, "--collection", "docs")
	}
	a, g, c := newPeer(t, stub), newPeer(t, stub), newPeer(t, stub)
	a.put("a.md", "# A\n\nacme only\n")
	g.put("g.md", "# G\n\nglobex only\n")
	wantReport(t, as(acme, a, "push"), "applied 1")
	wantReport(t, as(globex, g, "push"), "applied 1")
	wantReport(t, as(globex, c, "pull"), "applied 1")
	if c.hash("a.md") != "" || c.hash("g.md") == "" {
		t.Fatalf("globex pull: a.md %q, g.md %q; want only globex's document", c.hash("a.md"), c.hash("g.md"))
	}
	// The same local database pushed to acme already; globex is another peer.
	wantReport(t, as(globex, a, "push"), "applied 1")
	wantReport(t, as(acme, a, "push"), "applied 0")
}
