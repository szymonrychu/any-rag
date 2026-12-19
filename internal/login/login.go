package login

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

// Scopes requested at login. offline_access is not requested: an offline token outlives Keycloak logout.
var Scopes = []string{"openid"}

// ErrLoginRequired means the cached credential cannot be used any more.
var ErrLoginRequired = errors.New("login required: run 'any-rag login'")

// Params identify the identity provider and the public client.
type Params struct {
	Issuer   string
	ClientID string
	HTTP     *http.Client // nil: a client with a 30s timeout
}

func (p Params) client() *http.Client {
	if p.HTTP != nil {
		return p.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (p Params) ctx(ctx context.Context) context.Context {
	return context.WithValue(ctx, oauth2.HTTPClient, p.client())
}

type discovery struct {
	Auth       string `json:"authorization_endpoint"`
	Token      string `json:"token_endpoint"`
	Device     string `json:"device_authorization_endpoint"`
	Revocation string `json:"revocation_endpoint"`
}

func (p Params) discover(ctx context.Context) (discovery, error) {
	u := strings.TrimRight(p.Issuer, "/") + "/.well-known/openid-configuration"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return discovery{}, err
	}
	resp, err := p.client().Do(req)
	if err != nil {
		return discovery{}, fmt.Errorf("oidc discovery: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return discovery{}, fmt.Errorf("oidc discovery: %s answered %d", p.Issuer, resp.StatusCode)
	}
	var d discovery
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&d); err != nil {
		return discovery{}, fmt.Errorf("oidc discovery: %w", err)
	}
	if d.Token == "" {
		return discovery{}, errors.New("oidc discovery: no token_endpoint")
	}
	return d, nil
}

func (p Params) config(ctx context.Context, redirect string) (*oauth2.Config, error) {
	d, err := p.discover(ctx)
	if err != nil {
		return nil, err
	}
	return &oauth2.Config{
		ClientID:    p.ClientID,
		Endpoint:    oauth2.Endpoint{AuthURL: d.Auth, TokenURL: d.Token, DeviceAuthURL: d.Device, AuthStyle: oauth2.AuthStyleInParams},
		RedirectURL: redirect,
		Scopes:      Scopes,
	}, nil
}

func (p Params) entry(t *oauth2.Token) Entry {
	return Entry{AccessToken: t.AccessToken, RefreshToken: t.RefreshToken, Expiry: t.Expiry, Issuer: trimURL(p.Issuer)}
}

// Device runs the device authorization grant (RFC 8628). The verification URL
// and user code are written to out; they are not secrets.
func Device(ctx context.Context, p Params, out io.Writer) (Entry, error) {
	cfg, err := p.config(ctx, "")
	if err != nil {
		return Entry{}, err
	}
	if cfg.Endpoint.DeviceAuthURL == "" {
		return Entry{}, errors.New("the identity provider does not support the device flow (use --browser)")
	}
	ctx = p.ctx(ctx)
	verifier := oauth2.GenerateVerifier()
	da, err := cfg.DeviceAuth(ctx, oauth2.S256ChallengeOption(verifier))
	if err != nil {
		return Entry{}, fmt.Errorf("device authorization: %w", err)
	}
	if da.VerificationURIComplete != "" {
		_, _ = fmt.Fprintf(out, "Open %s to sign in (code %s).\n", da.VerificationURIComplete, da.UserCode)
	} else {
		_, _ = fmt.Fprintf(out, "Open %s and enter the code %s.\n", da.VerificationURI, da.UserCode)
	}
	t, err := cfg.DeviceAccessToken(ctx, da, oauth2.VerifierOption(verifier))
	if err != nil {
		return Entry{}, fmt.Errorf("device login: %w", err)
	}
	return p.entry(t), nil
}

// Browser runs the authorization code grant with PKCE (S256) and a redirect
// to a one-shot listener on the loopback address. open launches the browser
// (nil only prints the URL). The listener answers only /callback, checks the
// state, and never redirects anywhere.
func Browser(ctx context.Context, p Params, out io.Writer, open func(string) error) (Entry, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return Entry{}, fmt.Errorf("loopback listener: %w", err)
	}
	defer func() { _ = ln.Close() }()
	cfg, err := p.config(ctx, "http://"+ln.Addr().String()+"/callback")
	if err != nil {
		return Entry{}, err
	}
	if cfg.Endpoint.AuthURL == "" {
		return Entry{}, errors.New("oidc discovery: no authorization_endpoint")
	}
	state, verifier := rand.Text(), oauth2.GenerateVerifier()
	authURL := cfg.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier))

	type result struct {
		code string
		err  error
	}
	res := make(chan result, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /callback", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		var rs result
		if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 {
			// Not from our authorization request: answer it, keep waiting for the real one.
			http.Error(w, "login failed, see the terminal", http.StatusBadRequest)
			return
		}
		switch {
		case q.Get("error") != "":
			rs.err = fmt.Errorf("login refused by the identity provider: %s", q.Get("error"))
		case q.Get("code") == "":
			rs.err = errors.New("login callback: no code")
		default:
			rs.code = q.Get("code")
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if rs.err != nil {
			http.Error(w, "login failed, see the terminal", http.StatusBadRequest)
		} else {
			_, _ = io.WriteString(w, "Login complete. You can close this tab.\n")
		}
		select {
		case res <- rs:
		default:
		}
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	_, _ = fmt.Fprintf(out, "Open this URL to sign in:\n%s\n", authURL)
	if open != nil {
		_ = open(authURL) // the URL is printed above, so a failed launch is not fatal
	}
	select {
	case <-ctx.Done():
		return Entry{}, ctx.Err()
	case r := <-res:
		if r.err != nil {
			return Entry{}, r.err
		}
		t, err := cfg.Exchange(p.ctx(ctx), r.code, oauth2.VerifierOption(verifier))
		if err != nil {
			return Entry{}, fmt.Errorf("code exchange: %w", err)
		}
		return p.entry(t), nil
	}
}
