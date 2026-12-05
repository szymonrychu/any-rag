package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/szymonrychu/any-rag/internal/auth/authtest"
	"github.com/szymonrychu/any-rag/internal/cli"
	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/rag"
)

// With remote.url set, data commands run against the remote: the token comes
// from ANY_RAG_REMOTE__TOKEN, the principal and tenant are the remote's (the
// local principal in the config changes nothing), and a missing or rejected
// token is a runtime error, not a silent fall back to the local database.
func TestRemoteCommandsUseTheTokenFromTheEnvironment(t *testing.T) {
	iss := authtest.New(t)
	cfg := serveCfg + "server:\n  public_url: https://rag.example.com\n" +
		"auth:\n  oidc: {issuer: '" + iss.URL + "', audience: " + authtest.Audience + ", client_id: any-rag-ui}\n  claims: {groups: groups, tenant: org}\n" +
		"ui:\n  session_key: " + strings.Repeat("s", 32) + "\n"
	base, _, _ := startServe(t, cfg, "0.0.0.0:0")
	// A local principal with every group must not widen what the token allows.
	client := "remote:\n  url: " + base + "\nlocal:\n  principal: {subject: root, groups: ['*']}\n"
	run := func(token string, args ...string) (string, error) {
		t.Setenv("ANY_RAG_REMOTE__TOKEN", token)
		return runCLI(t, append(args, "--config", cfgFile(t, client))...)
	}
	acme := iss.Token(t, map[string]any{"org": "acme", "groups": []string{"admins", "w", "r"}})
	globex := iss.Token(t, map[string]any{"org": "globex", "groups": []string{"admins", "w", "r"}})

	out, err := run(acme, "whoami")
	var who struct {
		Subject  string `json:"subject"`
		TenantID string `json:"tenant_id"`
	}
	if err != nil || json.Unmarshal([]byte(out), &who) != nil || who.Subject != "alice" || who.TenantID != "acme" {
		t.Fatalf("whoami = %q, %v; want the token's subject and tenant, not the local principal", out, err)
	}
	if _, err := run("", "whoami"); err == nil || cli.ExitCode(err) != cli.ExitRuntime {
		t.Fatalf("whoami without a token: err = %v, want a runtime error", err)
	}
	if _, err := run(acme, "collections", "create", "notes", "--embedder", "e"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	doc := dir + "/a.md"
	if err := writeFile(doc, "# A\n\nhello remote world\n"); err != nil {
		t.Fatal(err)
	}
	if out, err := run(acme, "ingest", doc, "--collection", "notes"); err != nil || !strings.Contains(out, "ingested 1 files") {
		t.Fatalf("ingest --wait = %q, %v", out, err)
	}
	if out, err := run(acme, "get", "notes/a.md"); err != nil || !strings.Contains(out, "status: ready") {
		t.Fatalf("get after ingest --wait = %q, %v; want the document embedded", out, err)
	}
	if out, err := run(globex, "collections", "list", "-o", "json"); err != nil || strings.Contains(out, "notes") {
		t.Fatalf("other tenant lists %q, %v; want none of acme's collections", out, err)
	}
}

func writeFile(path, body string) error { return os.WriteFile(path, []byte(body), 0o600) }

type importStub struct{ rag.Service }

func (importStub) ImportBundle(context.Context, rag.Principal, io.Reader, rag.ApplyOptions) (map[string]rag.ApplyReport, error) {
	return nil, nil
}

// import --wait cannot wait against a remote (apply returns no job ids), so
// the CLI says so on stderr; locally it stays quiet.
func TestImportWaitWarnsAgainstARemote(t *testing.T) {
	bundle := filepath.Join(t.TempDir(), "b.tar.gz")
	if err := writeFile(bundle, "x"); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	root := cli.NewRootCmd(cli.WithRemote(func(*config.Config) (rag.Service, rag.Principal, error) {
		return importStub{}, rag.Principal{}, nil
	}))
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs([]string{"import", bundle, "--wait", "--config", cfgFile(t, "remote:\n  url: https://rag.example.com\n")})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr.String(), "--wait has no effect against a remote") {
		t.Errorf("stderr = %q, want the --wait warning", stderr.String())
	}
	if strings.Contains(stdout.String(), "--wait has no effect") {
		t.Errorf("warning leaked to stdout: %q", stdout.String())
	}
}
