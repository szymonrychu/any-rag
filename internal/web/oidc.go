package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/szymonrychu/any-rag/internal/api"
	"github.com/szymonrychu/any-rag/internal/oidcsession"
	"github.com/szymonrychu/any-rag/internal/rag"
)

const (
	cookieName   = "anyrag" // the prefix of the session and login cookies of oidcsession
	tenantCookie = "anyrag_tenant"
	loginPath    = "/auth/login"
	callbackPath = "/auth/callback"
	logoutPath   = "/auth/logout"
	tenantPath   = "/auth/tenant"
	defaultNext  = "/collections"
)

// OIDCConfig configures browser login (authorization code with PKCE; a public
// client, no client secret). Sessions, Map, Select and Tenants are required
// with Map.
type OIDCConfig struct {
	Issuer      string
	ClientID    string
	RedirectURL string // the public URL of /auth/callback
	// SessionKey keys the sealing of sessions and cookies; it is never logged or echoed.
	SessionKey  string
	SigningAlgs []string
	// Sessions keeps the sessions: they live in the database, the cookie is only
	// a handle. How long a login lasts is decided by the identity provider.
	Sessions oidcsession.Store
	// Map turns the claims of a verified ID token into a principal (tenant,
	// groups), at login and again at every refresh; an error ends the session.
	// Select then sets the request's tenant from the session and the
	// rag.TenantHeader value (required with Map) and Resolve
	// applies the admin rules, both on every request.
	Map     func(claims map[string]any, subject string) (rag.Principal, error)
	Select  func(p rag.Principal, selected string) (rag.Principal, error)
	Resolve func(rag.Principal) rag.Principal
	// Tenants lists the tenants a user's groups grant (nil without
	// tenancy.tenants); with several the UI shows a picker.
	Tenants func(groups []string) []rag.TenantID
	Log     *slog.Logger
	Now     func() time.Time // time.Now when nil
}

// OIDC is the browser login: the /auth routes and the session authenticator,
// on an oidcsession.Manager. How long a login lasts is the identity provider's
// decision; a group removed there stops working within one access token
// lifetime, when the session is next used.
type OIDC struct {
	c          OIDCConfig
	m          *oidcsession.Manager
	publicHost string
}

// NewOIDC runs discovery against the issuer.
func NewOIDC(ctx context.Context, c OIDCConfig) (*OIDC, error) {
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Resolve == nil {
		c.Resolve = func(p rag.Principal) rag.Principal { return p }
	}
	if c.Map != nil && c.Select == nil {
		return nil, errors.New("oidc: Select is required with Map (a session must never carry an unselected tenant)")
	}
	pub, err := url.Parse(c.RedirectURL)
	if err != nil {
		return nil, fmt.Errorf("oidc redirect url: %w", err)
	}
	m, err := oidcsession.New(ctx, oidcsession.Config{
		Issuer: c.Issuer, ClientID: c.ClientID, RedirectURL: c.RedirectURL, Key: c.SessionKey, Name: cookieName,
		SigningAlgs: c.SigningAlgs, Store: c.Sessions, Log: c.Log, Now: c.Now,
		Map: func(claims map[string]any, subject string) (json.RawMessage, error) {
			p, err := c.Map(claims, subject)
			if err != nil {
				return nil, err
			}
			return json.Marshal(session{Subject: p.Subject, Tenant: string(p.TenantID), Groups: p.Groups})
		},
	})
	if err != nil {
		return nil, err
	}
	return &OIDC{c: c, m: m, publicHost: pub.Host}, nil
}

// session is the identity a session holds: the mapped principal (its tenant
// set only without tenancy.tenants).
type session struct {
	Subject string   `json:"s"`
	Tenant  string   `json:"t"`
	Groups  []string `json:"g"`
}

// tenantChoice is the picker cookie payload: the tenant a user chose, bound to
// the subject. A new login of the same person keeps it, another person's login
// ignores it.
type tenantChoice struct {
	Subject string `json:"s"`
	Tenant  string `json:"t"`
}

// errSignInUnavailable is a session that cannot be renewed because the
// identity provider cannot be reached: the session is kept, the page says so.
var errSignInUnavailable = errors.New("the sign-in service cannot be reached right now: your sign-in is kept, try again in a few seconds")

// Authenticate is the UI's api.Authenticator: the principal of the session
// cookie, rag.ErrUnauthenticated when it is missing, forged or ended,
// errSignInUnavailable when it cannot be renewed now, and the rag.ErrForbidden
// of Select when no tenant can be set.
func (o *OIDC) Authenticate(r *http.Request) (rag.Principal, error) {
	s, err := o.session(r)
	if err != nil {
		return rag.Principal{}, err
	}
	selected := r.Header.Get(rag.TenantHeader)
	if selected == "" {
		selected = o.chosen(r, s)
	}
	p, err := o.c.Select(rag.Principal{Subject: s.Subject, TenantID: rag.TenantID(s.Tenant), Groups: s.Groups}, selected)
	if err != nil {
		if selected == "" && o.c.Tenants != nil && len(o.c.Tenants(s.Groups)) > 1 {
			return rag.Principal{}, errChooseTenant
		}
		return rag.Principal{}, err
	}
	if p.TenantID == "" {
		return rag.Principal{}, fmt.Errorf("%w: no tenant", rag.ErrForbidden)
	}
	return o.c.Resolve(p), nil
}

// errChooseTenant is a login in several tenants that has chosen none (and has
// no default among them): a GET shows the choice, anything else is refused as
// forbidden.
var errChooseTenant = fmt.Errorf("%w: choose a tenant first: open a page and pick one", rag.ErrForbidden)

// session reads the live session of a request: rag.Unauthenticated when there
// is none or it ended, errSignInUnavailable when it cannot be renewed now, any
// other error (the database) as it is.
func (o *OIDC) session(r *http.Request) (session, error) {
	s, err := o.m.Current(r)
	switch {
	case errors.Is(err, oidcsession.ErrNoSession):
		return session{}, rag.Unauthenticated{Reason: "no session"}
	case errors.Is(err, oidcsession.ErrEnded):
		return session{}, rag.Unauthenticated{Reason: "sign-in ended"}
	case errors.Is(err, oidcsession.ErrUnavailable):
		return session{}, errSignInUnavailable
	case err != nil:
		return session{}, err
	}
	var id session
	if err := json.Unmarshal(s.Identity, &id); err != nil || id.Subject == "" {
		return session{}, rag.Unauthenticated{Reason: "no session"}
	}
	return id, nil
}

// chosen is the tenant the picker stored for this session ("" when none). It
// is not checked here: Select rejects a choice the user is no longer granted.
func (o *OIDC) chosen(r *http.Request, s session) string {
	c, err := r.Cookie(tenantCookie)
	var t tenantChoice
	if err != nil || o.m.Open("tenant", c.Value, &t) != nil || t.Subject != s.Subject {
		return ""
	}
	return t.Tenant
}

// picker returns the tenants to offer and the one in force; nil unless the
// session's groups grant several.
func (o *OIDC) picker(r *http.Request) (granted []rag.TenantID, current string) {
	s, err := o.session(r)
	if err != nil || o.c.Tenants == nil {
		return nil, ""
	}
	if granted = o.c.Tenants(s.Groups); len(granted) < 2 {
		return nil, ""
	}
	current = o.chosen(r, s)
	if !slices.Contains(granted, rag.TenantID(current)) {
		current = ""
	}
	return granted, current
}

// choose stores the picked tenant; a tenant the session's groups do not grant
// is rag.ErrForbidden and nothing is stored.
func (o *OIDC) choose(w http.ResponseWriter, r *http.Request) error {
	s, err := o.session(r)
	if err != nil {
		return err
	}
	t := r.PostFormValue("tenant")
	if o.c.Tenants == nil || !slices.Contains(o.c.Tenants(s.Groups), rag.TenantID(t)) {
		return fmt.Errorf("%w: tenant is not granted", rag.ErrForbidden)
	}
	v, err := o.m.Seal("tenant", tenantChoice{Subject: s.Subject, Tenant: t})
	if err != nil {
		return err
	}
	o.m.SetCookie(w, tenantCookie, v)
	http.Redirect(w, r, safeNext(r.PostFormValue("next")), http.StatusSeeOther)
	return nil
}

// authenticator is Authenticate, with requests that carry an Authorization
// header (scripts, tests) still going to bearer when it is set.
func (o *OIDC) authenticator(bearer api.Authenticator) api.Authenticator {
	return func(r *http.Request) (rag.Principal, error) {
		if bearer != nil && r.Header.Get("Authorization") != "" {
			return bearer(r)
		}
		return o.Authenticate(r)
	}
}

// loginURL is where an unauthenticated browser starts.
func loginURL(next string) string { return loginPath + "?next=" + url.QueryEscape(next) }

// nextFor is the page to come back to after a new sign-in. For an htmx request
// that is the page the person is on (HX-Current-URL, when it is this site), not
// the URL of the fragment.
func (o *OIDC) nextFor(r *http.Request) string {
	if isHTMX(r) {
		if u, err := url.Parse(r.Header.Get("HX-Current-URL")); err == nil && u.Host != "" && u.Host == o.publicHost {
			return u.RequestURI()
		}
	}
	return r.URL.RequestURI()
}

// safeNext keeps the post-login redirect on this site: a path only. Browsers
// strip TAB, CR and LF inside a Location value, so every control byte and the
// backslash are refused outright.
func safeNext(next string) string {
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.ContainsFunc(next, func(r rune) bool { return r < 0x20 || r == 0x7f || r == '\\' }) {
		return defaultNext
	}
	if u, err := url.Parse(next); err != nil || u.Scheme != "" || u.Host != "" {
		return defaultNext
	}
	return next
}

var errLogin = errors.New("login failed")

func (o *OIDC) routes(mux *http.ServeMux, h *handler) {
	mux.HandleFunc("GET "+loginPath, func(w http.ResponseWriter, r *http.Request) {
		o.m.Start(w, r, safeNext(r.URL.Query().Get("next")))
	})
	mux.HandleFunc("GET "+callbackPath, func(w http.ResponseWriter, r *http.Request) {
		l, err := o.m.Callback(w, r)
		if err != nil {
			h.o.Log.Debug("ui login failed", "reason", err.Error())
			h.fail(w, r, errLogin)
			return
		}
		// The tenant cookie stays: it is sealed to its subject and checked on use,
		// so the same person keeps the choice and another person ignores it.
		http.Redirect(w, r, safeNext(l.Next), http.StatusSeeOther)
	})
	mux.HandleFunc("POST "+tenantPath, func(w http.ResponseWriter, r *http.Request) {
		err := h.checkCSRF(r)
		if err == nil {
			err = o.choose(w, r)
		}
		if err != nil {
			h.fail(w, r, err)
		}
	})
	mux.HandleFunc("POST "+logoutPath, func(w http.ResponseWriter, r *http.Request) {
		if err := h.checkCSRF(r); err != nil {
			h.fail(w, r, err)
			return
		}
		to, err := o.m.Logout(w, r)
		if err != nil {
			h.fail(w, r, err)
			return
		}
		o.m.SetCookie(w, tenantCookie, "")
		h.leave(w, r, to)
	})
}

// leave sends the browser on after a logout. A target on this site is a plain
// redirect. The issuer's end session endpoint is another origin, and a browser
// that enforces form-action 'self' on the redirects of a form POST (Chromium)
// would block it without a word, so the POST is answered with a page of this
// site that navigates there itself (a meta refresh and a link), which no form
// action covers. The logout stays a POST with a CSRF token: a cross-site GET
// cannot sign anybody out.
func (h *handler) leave(w http.ResponseWriter, r *http.Request, to string) {
	if strings.HasPrefix(to, "/") && !strings.HasPrefix(to, "//") {
		http.Redirect(w, r, to, http.StatusSeeOther)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = signedOut.Execute(w, to)
}

// signedOut is the page that carries the browser to the issuer's end session
// endpoint. It is not part of the layout: it has no session left to show.
var signedOut = template.Must(template.New("signedout").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta http-equiv="refresh" content="0;url={{.}}"><title>Signing out</title></head>
<body><p>Signing out. <a href="{{.}}">Continue</a> if nothing happens.</p></body></html>
`))
