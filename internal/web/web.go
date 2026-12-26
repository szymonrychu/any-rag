// Package web is the browser front end of rag.Service: server-rendered pages
// (html/template, vendored htmx, one stylesheet, all embedded). It talks only
// to rag.Service, behind the same api.Authenticator as the JSON API.
package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/szymonrychu/any-rag/internal/api"
	"github.com/szymonrychu/any-rag/internal/rag"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

// csp forbids everything but same-origin scripts, styles and forms: the vendored
// htmx, cytoscape and graph.js are served from /static and no page carries an inline script or style.
const csp = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; font-src 'self'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"

const (
	csrfCookie = "anyrag_csrf"
	maxFormMem = 8 << 20
)

// Options configure New.
type Options struct {
	Service rag.Service
	// Auth is the same Authenticator the JSON API uses; every page needs it.
	Auth api.Authenticator
	// Resource, when set (token authentication), is named in the
	// WWW-Authenticate header of every 401, as the API does.
	Resource *api.ProtectedResource
	// OIDC, when set, is browser login: the session cookie authenticates a
	// request (a bearer header still goes to Auth) and an unauthenticated page
	// request redirects to /auth/login.
	OIDC *OIDC
	// MaxUpload bounds one upload request body (api.DefaultMaxUpload when zero).
	MaxUpload int64
	Log       *slog.Logger
}

type handler struct {
	o    Options
	tmpl *template.Template
}

// New builds the UI handler; mount it at "/".
func New(o Options) http.Handler { return build(o, nil) }

// pageRegistrar registers one guarded page under a mux pattern.
type pageRegistrar func(pattern string, f func(*handler, rag.Principal, http.ResponseWriter, *http.Request) error)

// build is New plus extra pages registered by tests.
func build(o Options, extra func(page pageRegistrar)) http.Handler {
	if o.MaxUpload <= 0 {
		o.MaxUpload = api.DefaultMaxUpload
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.OIDC != nil {
		o.Auth = o.OIDC.authenticator(o.Auth)
	}
	static, err := fs.Sub(staticFS, "static")
	if err != nil {
		panic(err)
	}
	h := &handler{o: o, tmpl: template.Must(template.New("").Funcs(template.FuncMap{
		"collectionURL": collectionURL,
		"uploadURL":     func(c string) string { return collectionURL(c) + "/upload" },
		"jobURL":        jobURL,
		"metaURL":       metaURL,
		"asset":         assetURLs(static),
	}).ParseFS(templateFS, "templates/*.html"))}
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix("/static/", cached(http.FileServerFS(static))))
	page := func(pattern string, f func(*handler, rag.Principal, http.ResponseWriter, *http.Request) error) {
		mux.HandleFunc(pattern, h.guard(f))
	}
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/collections", http.StatusSeeOther)
	})
	page("GET /collections", (*handler).collections)
	page("GET /collections/{c}", (*handler).collection)
	page("POST /collections/{c}/upload", (*handler).upload)
	page("GET /search", (*handler).search)
	page("GET /graph", (*handler).graphPage)
	page("GET /graph/data", (*handler).graphJSON)
	page("GET /graph/preview", (*handler).graphPreviewJSON)
	page("GET /documents/{c}/{path...}", (*handler).document)
	page("GET /meta", (*handler).metaPage)
	page("GET /jobs", (*handler).jobs)
	page("GET /jobs/{id}", (*handler).job)
	if extra != nil {
		extra(page)
	}
	var root http.Handler = mux
	if o.OIDC != nil {
		o.OIDC.routes(mux, h)
		root = o.OIDC.m.Middleware(mux) // one session resolution per request
	}
	return secure(root)
}

func assetURLs(static fs.FS) func(string) (string, error) {
	sums := map[string]string{}
	err := fs.WalkDir(static, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(static, p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		sums[p] = hex.EncodeToString(sum[:5])
		return nil
	})
	if err != nil {
		panic(err)
	}
	return func(name string) (string, error) {
		v, ok := sums[name]
		if !ok {
			return "", fmt.Errorf("no static file %q", name)
		}
		return "/static/" + name + "?v=" + v, nil
	}
}

func collectionURL(c string) string { return "/collections/" + url.PathEscape(c) }

func jobURL(id rag.JobID) string { return "/jobs/" + url.PathEscape(string(id)) }

func cached(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=3600")
		next.ServeHTTP(w, r)
	})
}

// secure sets the security headers on every response.
func secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		hd.Set("Content-Security-Policy", csp)
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("Referrer-Policy", "no-referrer")
		hd.Set("Vary", "HX-Request")
		next.ServeHTTP(w, r)
	})
}

type pageFunc func(*handler, rag.Principal, http.ResponseWriter, *http.Request) error

// guard authenticates, bounds the body, checks CSRF on POST and maps errors.
func (h *handler) guard(f pageFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, err := h.o.Auth(r)
		if err != nil && h.sessionEnded(w, r, err) {
			return
		}
		if err == nil && r.Method == http.MethodPost {
			r.Body = http.MaxBytesReader(w, r.Body, h.o.MaxUpload)
			err = h.checkCSRF(r)
		}
		if err == nil {
			err = f(h, p, w, r)
		}
		if err != nil {
			if h.loginRedirect(w, r, err) {
				return
			}
			h.fail(w, r, err)
		}
	}
}

// sessionEnded answers a POST whose browser session ended, or cannot be renewed
// at the moment, with a page saying so and that nothing was saved, and reports
// whether it did. It never runs for a request with an Authorization header.
// Nothing the form held is echoed and the body is not read, before or after the
// request is authenticated: for an upload the page says to choose the file again.
func (h *handler) sessionEnded(w http.ResponseWriter, r *http.Request, err error) bool {
	unavailable := errors.Is(err, errSignInUnavailable)
	if h.o.OIDC == nil || r.Method != http.MethodPost || r.Header.Get("Authorization") != "" || !unavailable && !errors.Is(err, rag.ErrUnauthenticated) {
		return false
	}
	// The page echoes nothing, so the body is never read: an unauthenticated
	// upload is not buffered, and no CSRF check is needed before answering.
	w.Header().Set("Cache-Control", "private, no-store")
	data := map[string]any{"Title": "Sign-in ended"}
	code := http.StatusUnauthorized
	if !unavailable && h.o.Resource != nil {
		w.Header().Set("WWW-Authenticate", h.o.Resource.ChallengeFor(r))
	}
	if unavailable {
		w.Header().Set("Retry-After", retryAfter)
		code, data["Title"], data["Unavailable"] = http.StatusServiceUnavailable, "Sign-in service unreachable", true
	}
	h.render(w, r, code, "sessionended.html", data)
	return true
}

// retryAfter is the Retry-After of a 429 and a 503: oidcsession tries again after 5 seconds.
const retryAfter = "5"

// loginRedirect sends an unauthenticated browser to the login; other methods
// and errors fall through to the plain 401 page.
func (h *handler) loginRedirect(w http.ResponseWriter, r *http.Request, err error) bool {
	if h.o.OIDC == nil || !errors.Is(err, rag.ErrUnauthenticated) || r.Method != http.MethodGet {
		return false
	}
	to := loginURL(h.o.OIDC.nextFor(r))
	if isHTMX(r) {
		w.Header().Set("HX-Redirect", to)
		w.WriteHeader(http.StatusUnauthorized)
		return true
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
	return true
}

var errCSRF = errors.New("csrf token mismatch")

// checkCSRF verifies the double-submit token (cookie against form field) and
// refuses requests the browser marks cross-site.
func (h *handler) checkCSRF(r *http.Request) error {
	if s := r.Header.Get("Sec-Fetch-Site"); s != "" && s != "same-origin" && s != "none" {
		return errCSRF
	}
	c, err := r.Cookie(csrfCookie)
	if err != nil || c.Value == "" {
		return errCSRF
	}
	if err := r.ParseMultipartForm(maxFormMem); err != nil && !errors.Is(err, http.ErrNotMultipart) {
		return err
	}
	if subtle.ConstantTimeCompare([]byte(c.Value), []byte(r.PostFormValue("csrf"))) != 1 {
		return errCSRF
	}
	return nil
}

// csrfToken returns the request's token, issuing the cookie when absent.
func csrfToken(w http.ResponseWriter, r *http.Request) string {
	if c, err := r.Cookie(csrfCookie); err == nil && c.Value != "" {
		return c.Value
	}
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	tok := base64.RawURLEncoding.EncodeToString(b)
	http.SetCookie(w, &http.Cookie{Name: csrfCookie, Value: tok, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil})
	return tok
}

// fail renders a fixed message per class; the detail is only logged.
func (h *handler) fail(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, errChooseTenant) && r.Method == http.MethodGet {
		// A 200 full page: an htmx request replaces the body with it.
		h.render(w, r, http.StatusOK, "tenants.html", map[string]any{"Title": "Choose a tenant", "Retarget": true})
		return
	}
	var tooBig *http.MaxBytesError
	var code int
	var msg string
	switch {
	case errors.Is(err, errSignInUnavailable):
		code, msg = http.StatusServiceUnavailable, errSignInUnavailable.Error()
		w.Header().Set("Retry-After", retryAfter)
	case errors.Is(err, rag.ErrUnauthenticated):
		code, msg = http.StatusUnauthorized, "unauthenticated"
		var ref *rag.Refusal
		if errors.As(err, &ref) {
			msg = ref.Text // a login that is gone: the text says how to sign in
		}
	case errors.Is(err, errLogin):
		code, msg = http.StatusBadRequest, "login failed, try again"
	case errors.Is(err, errCSRF):
		code, msg = http.StatusForbidden, "request rejected: missing or wrong CSRF token"
	case errors.Is(err, rag.ErrForbidden):
		code, msg = http.StatusForbidden, "forbidden"
	case errors.Is(err, rag.ErrNotFound):
		code, msg = http.StatusNotFound, "not found"
	case errors.Is(err, rag.ErrExists):
		code, msg = http.StatusConflict, "already exists"
	case errors.Is(err, rag.ErrInvalid), errors.As(err, new(badRequest)):
		code, msg = http.StatusBadRequest, "invalid input"
	case errors.As(err, &tooBig):
		code, msg = http.StatusRequestEntityTooLarge, "upload too large"
	case errors.Is(err, rag.ErrNotImplemented):
		code, msg = http.StatusNotImplemented, "not implemented"
	case errors.Is(err, rag.ErrBusy):
		code, msg = http.StatusTooManyRequests, "too many searches in flight, try again shortly"
		w.Header().Set("Retry-After", retryAfter)
	case errors.Is(err, context.DeadlineExceeded):
		code, msg = http.StatusServiceUnavailable, "timed out, try again"
		w.Header().Set("Retry-After", retryAfter)
	default:
		code, msg = http.StatusInternalServerError, "internal error"
	}
	if code == http.StatusUnauthorized && h.o.Resource != nil {
		w.Header().Set("WWW-Authenticate", h.o.Resource.ChallengeFor(r))
	}
	if code == http.StatusInternalServerError {
		h.o.Log.Error("ui request failed", "error", err)
	}
	h.render(w, r, code, "error.html", map[string]any{"Title": "Error", "Message": msg})
}

type badRequest struct{ msg string }

func (e badRequest) Error() string { return e.msg }

// render executes the named page into a buffer first, so a template error
// cannot leave a half-written page.
func (h *handler) render(w http.ResponseWriter, r *http.Request, code int, name string, data map[string]any) {
	if _, ok := data["Subject"]; !ok {
		data["Subject"] = ""
	}
	data["Logout"] = h.o.OIDC != nil
	data["Nav"] = navSection(r.URL.Path)
	if h.o.OIDC != nil {
		data["Tenants"], data["Tenant"] = h.o.OIDC.picker(r)
		data["Next"] = h.o.OIDC.nextFor(r)
	}
	if _, ok := data["CSRF"]; !ok {
		data["CSRF"] = csrfToken(w, r)
	}
	retarget, _ := data["Retarget"].(bool)
	retargetHTMX(w, r, code, retarget)
	var buf bytes.Buffer
	if err := h.tmpl.ExecuteTemplate(&buf, name, data); err != nil {
		h.o.Log.Error("ui render failed", "page", name, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	_, _ = w.Write(buf.Bytes())
}

// navSection is the sidebar entry a path belongs to: a document page belongs
// to collections, a job page to jobs.
func navSection(path string) string {
	if strings.HasPrefix(path, "/documents/") || path == "/meta" {
		return "collections"
	}
	for _, s := range []string{"search", "collections", "graph", "jobs"} {
		if path == "/"+s || strings.HasPrefix(path, "/"+s+"/") {
			return s
		}
	}
	return ""
}

// retargetHTMX makes a full page answer to an htmx request replace the body.
// htmx swaps no 4xx or 5xx answer unless the layout's responseHandling says so
// (it does for 401, 403, 429 and 503), and without a target the whole layout would
// land inside a partial hx-target. Every page of those statuses goes through
// render, and so does a full page the caller marks with full (the
// choose-a-tenant page is a 200).
func retargetHTMX(w http.ResponseWriter, r *http.Request, code int, full bool) {
	if isHTMX(r) && (full || code == http.StatusUnauthorized || code == http.StatusForbidden || code == http.StatusTooManyRequests || code == http.StatusServiceUnavailable) {
		w.Header().Set("HX-Retarget", "body")
		w.Header().Set("HX-Reswap", "innerHTML")
	}
}

func isHTMX(r *http.Request) bool { return r.Header.Get("HX-Request") == "true" }

// Seg is a run of text, marked when it matched a query term.
type Seg struct {
	Text  string
	Match bool
}

// highlight splits text around case-insensitive matches of the query words.
// The result is plain strings: escaping is left to html/template, so no
// document content is ever treated as markup.
func highlight(text, query string) []Seg {
	var words []string
	for _, w := range strings.Fields(query) {
		if len(words) < 10 && len(w) <= 64 && !slices.Contains(words, w) {
			words = append(words, regexp.QuoteMeta(w))
		}
	}
	if len(words) == 0 {
		return []Seg{{Text: text}}
	}
	re, err := regexp.Compile("(?i)" + strings.Join(words, "|"))
	if err != nil {
		return []Seg{{Text: text}}
	}
	var out []Seg
	last := 0
	for _, m := range re.FindAllStringIndex(text, -1) {
		if m[1] == m[0] {
			continue
		}
		if m[0] > last {
			out = append(out, Seg{Text: text[last:m[0]]})
		}
		out = append(out, Seg{Text: text[m[0]:m[1]], Match: true})
		last = m[1]
	}
	if last < len(text) {
		out = append(out, Seg{Text: text[last:]})
	}
	return out
}

func (h *handler) collections(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	cols, err := h.o.Service.ListCollections(r.Context(), p)
	if err != nil {
		return err
	}
	h.render(w, r, http.StatusOK, "collections.html", map[string]any{"Title": "Collections", "Subject": p.Subject, "Collections": cols})
	return nil
}

var messages = map[string]string{"unchanged": "Nothing to do: the uploaded content is already stored."}

func (h *handler) collection(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	name := r.PathValue("c")
	cols, err := h.o.Service.ListCollections(r.Context(), p)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(cols, func(c rag.Collection) bool { return c.Name == name })
	if i < 0 {
		return rag.ErrNotFound
	}
	h.render(w, r, http.StatusOK, "collection.html", map[string]any{
		"Title": name, "Subject": p.Subject, "Collection": cols[i], "Msg": messages[r.URL.Query().Get("msg")],
	})
	return nil
}

func (h *handler) upload(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	req := rag.IngestRequest{Collection: r.PathValue("c")}
	if r.MultipartForm != nil {
		for _, fh := range r.MultipartForm.File["file"] {
			f, err := fh.Open()
			if err != nil {
				return err
			}
			var buf bytes.Buffer
			_, err = buf.ReadFrom(f)
			_ = f.Close()
			if err != nil {
				return err
			}
			req.Files = append(req.Files, rag.IngestFile{Path: fh.Filename, Content: buf.Bytes()})
		}
	}
	if len(req.Files) == 0 {
		return badRequest{"no files in the request"}
	}
	res, err := h.o.Service.Ingest(r.Context(), p, req)
	if err != nil {
		return err
	}
	dest := collectionURL(req.Collection) + "?msg=unchanged"
	switch len(res.JobIDs) {
	case 0:
	case 1:
		dest = jobURL(res.JobIDs[0])
	default:
		dest = "/jobs"
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
	return nil
}

func (h *handler) search(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	methods, err := methodsOf(q)
	if err != nil {
		return err
	}
	on := map[rag.SearchMethod]bool{}
	for _, m := range methods {
		on[m] = true
	}
	data := map[string]any{
		"Title": "Search", "Subject": p.Subject, "Query": q.Get("q"), "Collection": q.Get("collection"), "Methods": allMethods, "On": on,
	}
	cols, err := h.o.Service.ListCollections(r.Context(), p)
	if err != nil {
		return err
	}
	data["Collections"] = cols
	if query := strings.TrimSpace(q.Get("q")); query != "" {
		req := rag.SearchRequest{Query: query, Methods: methods, Limit: 20}
		if c := q.Get("collection"); c != "" {
			req.Collections = []string{c}
		}
		var note string
		req.Note = &note
		hits, err := h.o.Service.Search(r.Context(), p, req)
		if err != nil {
			return err
		}
		data["Note"] = note
		type hit struct {
			Collection, Path, Heading, URL string
			Score                          float64
			Snippet                        []Seg
			Via                            via
			Related, More                  []Related
		}
		views := make([]hit, 0, len(hits))
		for i, x := range hits {
			v, rel, more := hitRelated(hits, i)
			views = append(views, hit{x.Collection, x.Path, x.Chunk.HeadingPath, docURL(x.Collection, x.Path, string(x.Chunk.ID), x.Part.Number, query), x.Score, highlight(x.Snippet, query), v, rel, more})
		}
		gv := url.Values{"q": {query}, "method": methodStrings(methods)}
		if c := q.Get("collection"); c != "" {
			gv.Set("collection", c)
		}
		data["Searched"], data["Hits"], data["GraphURL"] = true, views, "/graph?"+gv.Encode()
	}
	if isHTMX(r) {
		h.render(w, r, http.StatusOK, "results", data)
		return nil
	}
	h.render(w, r, http.StatusOK, "search.html", data)
	return nil
}

func docURL(collection, path, chunk string, part int, query string) string {
	u := "/documents/" + url.PathEscape(collection) + "/" + escapePath(path)
	v := url.Values{}
	if chunk != "" {
		v.Set("chunk", chunk)
	}
	if part > 0 {
		v.Set("part", strconv.Itoa(part))
	}
	if query != "" {
		v.Set("q", query)
	}
	if len(v) > 0 {
		u += "?" + v.Encode()
	}
	if chunk != "" {
		u += "#hit"
	}
	return u
}

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}

type documentData struct {
	Doc     rag.Document
	Out, In []Related
	// Chunk is the matched chunk; with Part its Text and lines are those of
	// the part's share of it.
	Chunk *rag.Chunk
	Part  int
	Lines []srcLine
}

// buildDocument reads a document with its content, its related documents and,
// for a chunk of that document, the chunk and its marked bytes: those of part,
// else the whole chunk. A chunk of another document is ignored: the page never
// shows text outside the document it was asked for.
func (h *handler) buildDocument(ctx context.Context, p rag.Principal, ref rag.DocRef, chunkID string, part int) (documentData, error) {
	doc, err := h.o.Service.GetDocument(ctx, p, ref, rag.GetOptions{Content: true, Parts: true})
	if err != nil {
		return documentData{}, err
	}
	d := documentData{Doc: doc}
	if !doc.Deleted {
		links, err := h.o.Service.Links(ctx, p, ref)
		if err != nil {
			return d, err
		}
		d.Out, d.In = splitDirections(related(ref, links))
	}
	start, end := 0, 0
	if chunkID != "" {
		if c, err := h.o.Service.GetChunk(ctx, p, rag.ChunkID(chunkID)); err == nil && c.DocumentID == doc.ID {
			d.Chunk = &c
			start, end = c.StartByte, c.EndByte
			if part > 0 && part <= len(doc.PartSpans) {
				sp := doc.PartSpans[part-1]
				if from, to := max(sp.Start, start), min(sp.End, end, len(doc.Content)); from < to {
					start, end, d.Part = from, to, part
					c.Text = doc.Content[from:to]
					c.StartLine = 1 + strings.Count(doc.Content[:from], "\n")
					c.EndLine = c.StartLine + strings.Count(strings.TrimRight(c.Text, "\n"), "\n")
				}
			}
		}
	}
	d.Lines = sourceLines(doc.Content, start, end)
	return d, nil
}

func (h *handler) document(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	part, _ := strconv.Atoi(q.Get("part"))
	d, err := h.buildDocument(r.Context(), p, rag.DocRef{Collection: r.PathValue("c"), Path: r.PathValue("path")}, q.Get("chunk"), part)
	if err != nil {
		return err
	}
	data := map[string]any{"Title": d.Doc.Path, "Subject": p.Subject, "Doc": d.Doc, "LinksOut": d.Out, "LinksIn": d.In, "Lines": d.Lines, "Big": len(d.Lines) > bigSource}
	if len(d.Doc.FrontMatter) > 0 {
		b, _ := json.MarshalIndent(d.Doc.FrontMatter, "", "  ")
		data["Front"] = string(b)
	}
	if d.Chunk != nil {
		data["Chunk"], data["Passage"] = *d.Chunk, highlight(d.Chunk.Text, q.Get("q"))
		data["Part"], data["Parts"] = d.Part, len(d.Doc.PartSpans)
	}
	h.render(w, r, http.StatusOK, "document.html", data)
	return nil
}

func (h *handler) jobs(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	jobs, err := h.o.Service.ListJobs(r.Context(), p, rag.JobFilter{Limit: 50})
	if err != nil {
		return err
	}
	h.render(w, r, http.StatusOK, "jobs.html", map[string]any{"Title": "Jobs", "Subject": p.Subject, "Jobs": jobs})
	return nil
}

func (h *handler) job(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	j, err := h.o.Service.Job(r.Context(), p, rag.JobID(r.PathValue("id")))
	if err != nil {
		return err
	}
	active := j.Status == rag.JobQueued || j.Status == rag.JobRunning
	data := map[string]any{"Title": "Job", "Subject": p.Subject, "Job": j, "Active": active}
	name := "job.html"
	if isHTMX(r) {
		name = "jobbox"
	}
	h.render(w, r, http.StatusOK, name, data)
	return nil
}

const (
	// longLine is the length above which a line marks only its matched bytes.
	longLine = 2000
	// bigSource is the number of lines above which the browser renders only the
	// lines in view.
	bigSource = 2000
)

// srcLine is one numbered line of a document's markdown source; Hit marks the
// lines of the matched bytes.
type srcLine struct {
	N    int    `json:"n"`
	Text string `json:"text"`
	Hit  bool   `json:"hit"`
	// First is the line of the #hit anchor of a search result.
	First bool `json:"first,omitempty"`
	// Mark is the matched part of a long line, in UTF-16 units of Text.
	Mark *span `json:"mark,omitempty"`
	Segs []Seg `json:"-"` // Text around Mark
}

// sourceLines numbers the lines of content from 1 and marks those overlapping
// bytes start to end (end 0: none). A trailing newline adds no empty last line.
func sourceLines(content string, start, end int) []srcLine {
	if content == "" {
		return nil
	}
	lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	out := make([]srcLine, len(lines))
	off, anchor, marked := 0, -1, false
	for i, raw := range lines {
		t := strings.TrimSuffix(raw, "\r")
		l := srcLine{N: i + 1, Text: t, Hit: start < off+len(raw)+1 && end > off}
		if len(t) > longLine && l.Hit {
			lo, hi := max(start-off, 0), min(end-off, len(t))
			if l.Hit = lo < hi; l.Hit {
				l.Segs = []Seg{{Text: t[:lo]}, {Text: t[lo:hi], Match: true}, {Text: t[hi:]}}
				l.Mark = &spans(l.Segs)[0]
			}
		}
		if l.Hit && (anchor < 0 || l.Mark != nil && !marked) {
			anchor, marked = i, l.Mark != nil
		}
		out[i] = l
		off += len(raw) + 1
	}
	if anchor >= 0 {
		out[anchor].First = true
	}
	return out
}
