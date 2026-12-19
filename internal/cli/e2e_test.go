package cli_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// embedStub is an OpenAI-compatible embeddings server: a bag of words over 8
// dimensions, so texts sharing words are close.
func embedStub(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input []string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		type item struct {
			Index     int       `json:"index"`
			Embedding []float64 `json:"embedding"`
		}
		var data []item
		for i, txt := range body.Input {
			v := make([]float64, 8)
			for j := range v {
				v[j] = 0.01
			}
			for _, word := range strings.Fields(strings.ToLower(txt)) {
				sum := 0
				for _, c := range word {
					sum += int(c)
				}
				v[sum%8]++
			}
			data = append(data, item{i, v})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// TestE2ELocalCLI drives the built binary: create, ingest (file, glob, dir,
// stdin), search, get, delete, jobs. It runs on every CI OS.
func TestE2ELocalCLI(t *testing.T) { e2eScenario(t, false) }

// TestE2ERemoteCLI runs the same scenario unchanged, but every command is
// pointed at a `serve` process through remote.url.
func TestE2ERemoteCLI(t *testing.T) { e2eScenario(t, true) }

func e2eScenario(t *testing.T, remote bool) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "any-rag")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	build := exec.Command("go", "build", "-o", bin, "../../cmd/any-rag")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	stubURL := embedStub(t)
	writeCfg := func(name, db string) string {
		conf := fmt.Sprintf("database:\n  driver: sqlite\n  url: %s\nembedders:\n  stub:\n    kind: openai\n    base_url: %s\n    model: m\n    dimensions: 8\naccess:\n  rules:\n    - collection: \"*\"\n      path: \"**\"\n      read: [eng]\n      write: [eng]\n",
			"file:"+filepath.ToSlash(filepath.Join(dir, db)), stubURL)
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(conf), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	cfg := writeCfg("c.yaml", "a.db")
	if remote {
		cfg = startRemote(t, bin, cfg, dir)
	}
	docs := filepath.Join(dir, "docs")
	if err := os.MkdirAll(filepath.Join(docs, "sub"), 0o750); err != nil {
		t.Fatal(err)
	}
	write := func(rel, body string) {
		if err := os.WriteFile(filepath.Join(docs, rel), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("alpha.md", "# Alpha\n\nThe giraffe eats acacia leaves.\n")
	write("sub/beta.md", "# Beta\n\nSubmarines dive under the ocean.\n")
	write("skip.txt", "not markdown")
	write("sub/note.txt", "plain text beside beta")
	write("sub/gamma.markdown", "# Gamma\n\nA different extension than the glob.\n")

	runWith := func(cfg, stdin string, args ...string) string {
		t.Helper()
		cmd := exec.Command(bin, append(args, "--config", cfg)...)
		cmd.Stdin = strings.NewReader(stdin)
		var out, errb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errb
		if err := cmd.Run(); err != nil {
			t.Fatalf("any-rag %v: %v\n%s", args, err, errb.String())
		}
		return out.String()
	}
	run := func(stdin string, args ...string) string {
		t.Helper()
		return runWith(cfg, stdin, args...)
	}

	run("", "collections", "create", "notes", "--embedder", "stub")
	if out := run("", "collections", "list", "-o", "json"); !strings.Contains(out, `"name": "notes"`) {
		t.Fatalf("collections list: %s", out)
	}
	run("", "ingest", docs, "--collection", "notes")
	run("", "ingest", filepath.Join(docs, "*.md"), "--collection", "notes")
	linkScenario(t, run)
	run("# Stdin\n\nPelicans fish near the harbour.\n", "ingest", "-", "--collection", "notes", "--path", "inbox/pelican.md")

	var hits []struct {
		Collection string `json:"collection"`
		Path       string `json:"path"`
		Chunk      struct{ ID string }
	}
	if err := json.Unmarshal([]byte(run("", "search", "giraffe", "acacia", "--collection", "notes", "--k", "1", "-o", "json")), &hits); err != nil || len(hits) != 1 {
		t.Fatalf("search: %v %v", hits, err)
	}
	if hits[0].Path != "alpha.md" {
		t.Fatalf("top hit %q, want alpha.md", hits[0].Path)
	}
	if out := run("", "search", "pelicans harbour", "--methods", "lexical"); !strings.Contains(out, "notes/inbox/pelican.md") || !strings.Contains(out, "Pelicans fish near the harbour.") {
		t.Fatalf("stdin doc not searchable: %s", out)
	}
	if out := run("", "get", "notes/sub/beta.md"); !strings.Contains(out, "status: ready") {
		t.Fatalf("get: %s", out)
	}
	if out := run("", "get", "--chunk", hits[0].Chunk.ID); !strings.Contains(out, "giraffe") {
		t.Fatalf("get chunk: %s", out)
	}
	var jobs []struct {
		ID     string `json:"id"`
		Kind   string `json:"kind"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal([]byte(run("", "jobs", "list", "--status", "done", "-o", "json")), &jobs); err != nil || len(jobs) == 0 {
		t.Fatalf("jobs list: %v %v", jobs, err)
	}
	if jobs[0].ID == "" || jobs[0].Kind != "embed_document" || jobs[0].Status != "done" {
		t.Fatalf("job = %+v, want a done embed_document with an id", jobs[0])
	}
	if out := run("", "jobs", "get", jobs[0].ID); !strings.Contains(out, jobs[0].ID) {
		t.Fatalf("jobs get: %s", out)
	}
	var re struct {
		Files     int      `json:"files"`
		Unchanged []string `json:"unchanged"`
	}
	if err := json.Unmarshal([]byte(run("", "ingest", docs, "--collection", "notes", "-o", "json")), &re); err != nil || !slices.Contains(re.Unchanged, "alpha.md") {
		t.Fatalf("re-ingest json unchanged = %+v, %v", re, err)
	}
	if out := run("", "ingest", docs, "--collection", "notes"); !strings.Contains(out, "unchanged alpha.md") {
		t.Fatalf("re-ingest does not report unchanged: %s", out)
	}
	run("", "collections", "create", "globbed", "--embedder", "stub")
	var gl struct {
		Files int `json:"files"`
	}
	if err := json.Unmarshal([]byte(run("", "ingest", filepath.Join(docs, "sub", "*.md"), "--collection", "globbed", "-o", "json")), &gl); err != nil || gl.Files != 1 {
		t.Fatalf("glob ingest = %+v, %v; want only sub/beta.md", gl, err)
	}
	if out := run("", "get", "globbed/beta.md"); !strings.Contains(out, "status: ready") {
		t.Fatalf("glob doc beta.md not named below the pattern prefix: %s", out)
	}
	// Re-ingesting the same glob reports every document it holds as unchanged,
	// so that list is exactly what the first glob ingest stored.
	var reingest struct {
		Unchanged []string `json:"unchanged"`
	}
	if err := json.Unmarshal([]byte(run("", "ingest", filepath.Join(docs, "sub", "*.md"), "--collection", "globbed", "-o", "json")), &reingest); err != nil || !slices.Equal(reingest.Unchanged, []string{"beta.md"}) {
		t.Fatalf("glob re-ingest reports unchanged list = %+v, %v; want exactly beta.md", reingest, err)
	}
	run("", "delete", "notes/alpha.md")
	if out := run("", "search", "giraffe acacia", "--collection", "notes", "-o", "json"); strings.Contains(out, "alpha.md") {
		t.Fatalf("deleted document still found: %s", out)
	}
	if out := run("", "get", "notes/alpha.md"); !strings.Contains(out, "status: deleted") || !strings.Contains(out, "deleted_at: ") {
		t.Fatalf("get of a deleted document does not say so: %s", out)
	}
	if out := run("", "search", "submarines ocean", "--collection", "notes", "-o", "json"); !strings.Contains(out, "sub/beta.md") {
		t.Fatalf("beta.md lost after deleting alpha.md: %s", out)
	}

	// Export the instance to a bundle and import it into a fresh database.
	bundle := filepath.Join(dir, "notes.tar.gz")
	run("", "export", "--out", bundle)
	cfg2 := writeCfg("c2.yaml", "b.db")
	runWith(cfg2, "", "collections", "create", "notes", "--embedder", "stub")
	runWith(cfg2, "", "collections", "create", "globbed", "--embedder", "stub")
	runWith(cfg2, "", "import", bundle)
	if out := runWith(cfg2, "", "search", "submarines ocean", "--collection", "notes", "-o", "json"); !strings.Contains(out, "sub/beta.md") {
		t.Fatalf("imported instance cannot find sub/beta.md: %s", out)
	}

	// A failed export leaves a pre-existing --out file alone.
	keep := filepath.Join(dir, "keep.tar.gz")
	if err := os.WriteFile(keep, []byte("precious"), 0o600); err != nil {
		t.Fatal(err)
	}
	failCmd := exec.Command(bin, "export", "--out", keep, "--collection", "nope", "--config", cfg)
	if err := failCmd.Run(); err == nil {
		t.Fatal("export of a missing collection succeeded")
	}
	if got, err := os.ReadFile(keep); err != nil || string(got) != "precious" {
		t.Fatalf("pre-existing --out after failed export = %q, %v", got, err)
	}

	// A bundle whose second file is invalid: the first file's report is shown
	// and the command fails.
	var raw bytes.Buffer
	gz := gzip.NewWriter(&raw)
	tw := tar.NewWriter(gz)
	for _, f := range []struct{ name, body string }{
		{"notes.ndjson", `{"type":"manifest","format":2,"collection":"notes"}` + "\n" +
			`{"type":"document","path":"fresh.md","content":"# Fresh\n\nA new page.\n"}` + "\n"},
		{"zzz.ndjson", "not json\n"},
	} {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o600, Size: int64(len(f.body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(f.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(tw.Close(), gz.Close()); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(dir, "bad.tar.gz")
	if err := os.WriteFile(bad, raw.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	impCmd := exec.Command(bin, "import", bad, "--config", cfg2)
	var impOut bytes.Buffer
	impCmd.Stdout = &impOut
	if err := impCmd.Run(); err == nil || !strings.Contains(impOut.String(), "notes: applied 1") {
		t.Fatalf("import of a bundle with a bad second file: err = %v, output %q; want failure with the first file's report", err, impOut.String())
	}
}

// startRemote runs `serve` on cfg and returns a config file whose remote.url
// points at it.
func startRemote(t *testing.T, bin, serverCfg, dir string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	srv := exec.Command(bin, "serve", "--listen", addr, "--config", serverCfg)
	srv.Env = append(os.Environ(), "ANY_RAG_VIEWS__LISTEN=127.0.0.1:0")
	var logs bytes.Buffer
	srv.Stdout, srv.Stderr = &logs, &logs
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Process.Kill(); _ = srv.Wait() })
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if resp, err := http.Get("http://" + addr + "/readyz"); err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("serve never became ready: %s", logs.String())
		}
	}
	path := filepath.Join(dir, "remote.yaml")
	if err := os.WriteFile(path, []byte("remote:\n  url: http://"+addr+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// linkScenario covers link, links, graph, unlink and ingest --link on the
// notes collection (alpha.md and sub/beta.md are ingested).
func linkScenario(t *testing.T, run func(stdin string, args ...string) string) {
	t.Helper()
	run("", "link", "notes/alpha.md", "notes/sub/beta.md", "--relation", "builds_on")
	run("# Delta\n\nA document linked at ingest.\n", "ingest", "-", "--collection", "notes", "--path", "delta.md", "--link", "notes/alpha.md", "--relation", "see_also")
	var ls []struct{ Relation, Origin string }
	if err := json.Unmarshal([]byte(run("", "links", "notes/alpha.md", "-o", "json")), &ls); err != nil || len(ls) != 2 {
		t.Fatalf("links of alpha = %+v, %v; want the manual and the ingest link", ls, err)
	}
	var g struct{ Nodes, Edges []json.RawMessage }
	if err := json.Unmarshal([]byte(run("", "graph", "--collection", "notes", "-o", "json")), &g); err != nil || len(g.Nodes) != 3 || len(g.Edges) != 2 {
		t.Fatalf("graph = %+v, %v; want 3 nodes and 2 edges", g, err)
	}
	if out := run("", "unlink", "notes/alpha.md", "notes/sub/beta.md"); !strings.Contains(out, "removed 1") {
		t.Fatalf("unlink = %q", out)
	}
	if out := run("", "links", "notes/alpha.md"); strings.Contains(out, "beta.md") || !strings.Contains(out, "delta.md") {
		t.Fatalf("links after unlink = %q", out)
	}
}
