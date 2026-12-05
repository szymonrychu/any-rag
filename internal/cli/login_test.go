package cli_test

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/szymonrychu/any-rag/internal/auth/authtest"
	"github.com/szymonrychu/any-rag/internal/cli"
)

// idpRemote answers whoami only to a bearer token minted by the test IdP and
// records the tokens it saw.
type idpRemote struct {
	URL string

	mu   sync.Mutex
	seen []string
}

func newIdpRemote(t *testing.T) *idpRemote {
	t.Helper()
	s := &idpRemote{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		s.mu.Lock()
		s.seen = append(s.seen, tok)
		s.mu.Unlock()
		if !strings.HasPrefix(tok, "access-") {
			http.Error(w, `{"error":"unauthenticated"}`, http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"subject":"alice","tenant_id":"default","groups":[],"admin":false}`))
	}))
	t.Cleanup(srv.Close)
	s.URL = srv.URL
	return s
}

func (s *idpRemote) tokens() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.seen...)
}

func isolateUserConfig(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("HOME", dir)
	t.Setenv("AppData", dir)
	t.Setenv("ANY_RAG_REMOTE__TOKEN", "")
	return dir
}

const clientID = "any-rag-cli"

func loginCfg(t *testing.T, remote string, idp *authtest.Issuer) string {
	return cfgFile(t, "remote:\n  url: "+remote+"\nserver:\n  public_url: https://rag.example.com\n"+
		"auth:\n  oidc: {issuer: '"+idp.URL+"', audience: any-rag, client_id: "+clientID+"}\n"+
		"ui:\n  session_key: "+strings.Repeat("s", 32)+"\n")
}

func TestLoginWhoamiLogoutCycle(t *testing.T) {
	for _, mode := range []string{"--device", "--browser"} {
		t.Run(mode, func(t *testing.T) {
			dir := isolateUserConfig(t)
			idp := authtest.New(t)
			remote := newIdpRemote(t)
			cfg := loginCfg(t, remote.URL, idp)
			run := func(args ...string) (string, error) {
				var out bytes.Buffer
				root := cli.NewRootCmd(cli.WithBrowserOpener(func(u string) error {
					resp, err := http.Get(u)
					if err != nil {
						return err
					}
					_, _ = io.Copy(io.Discard, resp.Body)
					return resp.Body.Close()
				}))
				root.SetOut(&out)
				root.SetErr(&out)
				root.SetArgs(append(args, "--config", cfg))
				err := root.Execute()
				return out.String(), err
			}

			if _, err := run("whoami"); err == nil {
				t.Fatal("whoami before login succeeded")
			}
			out, err := run("login", mode)
			if err != nil || !strings.Contains(out, "logged in to "+remote.URL) {
				t.Fatalf("login = %q, %v", out, err)
			}
			cached, err := os.ReadFile(filepath.Join(dir, "any-rag", "tokens.json"))
			if err != nil {
				t.Fatal(err)
			}
			if out, err := run("whoami"); err != nil || !strings.Contains(out, `"subject": "alice"`) {
				t.Fatalf("whoami after login = %q, %v", out, err)
			}
			seen := remote.tokens()
			last := seen[len(seen)-1]
			if !strings.Contains(string(cached), last) {
				t.Fatalf("whoami did not send the cached token")
			}
			if strings.Contains(out, last) {
				t.Fatal("login output leaks the token")
			}
			if runtime.GOOS != "windows" {
				if st, _ := os.Stat(filepath.Join(dir, "any-rag", "tokens.json")); st.Mode().Perm() != 0o600 {
					t.Fatalf("cache mode = %o", st.Mode().Perm())
				}
			}
			if out, err := run("logout"); err != nil || !strings.Contains(out, "logged out of") {
				t.Fatalf("logout = %q, %v", out, err)
			}
			if _, err := run("whoami"); err == nil {
				t.Fatal("whoami after logout succeeded")
			}
			if out, err := run("logout"); err != nil || !strings.Contains(out, "no cached login") {
				t.Fatalf("second logout = %q, %v", out, err)
			}
		})
	}
}

func TestLoginRefusals(t *testing.T) {
	isolateUserConfig(t)
	idp := authtest.New(t)
	cases := map[string]struct {
		args []string
		cfg  string
		code int
	}{
		"both flags":       {[]string{"login", "--browser", "--device"}, loginCfg(t, "https://rag.example.com", idp), cli.ExitUsage},
		"no remote":        {[]string{"login"}, cfgFile(t, "log:\n  level: info\n"), cli.ExitConfig},
		"no issuer":        {[]string{"login"}, cfgFile(t, "remote:\n  url: https://rag.example.com\n"), cli.ExitConfig},
		"logout no remote": {[]string{"logout"}, cfgFile(t, "log:\n  level: info\n"), cli.ExitConfig},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := runCLI(t, append(tc.args, "--config", tc.cfg)...)
			if err == nil || cli.ExitCode(err) != tc.code {
				t.Fatalf("err = %v, exit %d, want %d", err, cli.ExitCode(err), tc.code)
			}
		})
	}
}
