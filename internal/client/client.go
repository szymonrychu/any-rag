// Package client implements rag.Service by calling a remote any-rag instance
// over its /api/v1 HTTP API. The principal passed to every method is ignored:
// the remote derives the real one from the bearer token, so the client never
// decides authorization or picks a tenant.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/login"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/sync"
)

const (
	apiPrefix = "/api/v1"
	// DefaultPollInterval is how often ingest --wait re-reads its jobs.
	DefaultPollInterval = 250 * time.Millisecond
	// maxJSON bounds one JSON response body.
	maxJSON = 64 << 20
)

// Service is a rag.Service backed by a remote instance.
type Service struct {
	base  string // base URL without a trailing slash
	token string
	hc    *http.Client
	poll  time.Duration
	// tenant is the tenant selection sent as rag.TenantHeader; "" sends none.
	tenant string
	login  *login.Source
}

// WithTenant returns a copy that sends tenant as rag.TenantHeader on every
// request. It is a selection only: the remote validates it against the tenants
// the token grants. Nothing else of the local principal is sent.
func (s *Service) WithTenant(tenant string) rag.Service {
	c := *s
	c.tenant = tenant
	return &c
}

// Option customises New.
type Option func(*Service)

// WithHTTPClient replaces the HTTP client (tests, custom transports).
func WithHTTPClient(hc *http.Client) Option { return func(s *Service) { s.hc = hc } }

// WithLogin sends the token of the cached login, asked for per request, when
// the client has no static token.
func WithLogin(src *login.Source) Option { return func(s *Service) { s.login = src } }

// WithPollInterval sets how often a waiting ingest re-reads its jobs.
func WithPollInterval(d time.Duration) Option { return func(s *Service) { s.poll = d } }

// New builds a client for the instance at rawURL. A non-empty token is sent
// as a bearer token; it is refused over cleartext http to a non-loopback host.
// Errors wrap config.ErrInvalid.
func New(rawURL, token string, opts ...Option) (*Service, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("remote.url: want an http(s) URL with a host: %w", config.ErrInvalid)
	}
	if u.User != nil {
		return nil, fmt.Errorf("remote.url: userinfo is not allowed, use remote.token: %w", config.ErrInvalid)
	}
	if token != "" && u.Scheme == "http" && !loopback(u.Hostname()) {
		return nil, fmt.Errorf("remote.token: refusing to send a token over cleartext http to %s, use https: %w", u.Hostname(), config.ErrInvalid)
	}
	s := &Service{base: strings.TrimSuffix(u.String(), "/"), token: token, hc: defaultHTTPClient(), poll: DefaultPollInterval}
	for _, o := range opts {
		o(s)
	}
	// Never follow redirects: Go keeps Authorization on same-host redirects, so
	// an https remote redirecting to http would leak the token.
	hc := *s.hc
	if s.login != nil && token == "" {
		hc.Transport = &login.Transport{Source: s.login, Base: hc.Transport}
	}
	hc.CheckRedirect = func(req *http.Request, _ []*http.Request) error {
		return fmt.Errorf("remote redirected to %s: redirects are refused", req.URL.Redacted())
	}
	s.hc = &hc
	return s, nil
}

// connectTimeout bounds dialing and the TLS handshake. No overall
// Client.Timeout is set: Changes and Ingest stream.
const connectTimeout = 30 * time.Second

// headerTimeout bounds the wait for response headers. It is longer than
// connectTimeout because the server embeds a search query and applies large
// bundles before it answers.
const headerTimeout = 5 * time.Minute

func defaultHTTPClient() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = (&net.Dialer{Timeout: connectTimeout, KeepAlive: 30 * time.Second}).DialContext
	t.TLSHandshakeTimeout = connectTimeout
	t.ResponseHeaderTimeout = headerTimeout
	return &http.Client{Transport: t}
}

// Open is how the CLI turns a configured remote.url into a service. The
// returned principal is zero: the remote knows who the caller is. A token in
// remote.token is sent as it is; otherwise each request carries the token of
// 'any-rag login', refreshed when needed.
func Open(cfg *config.Config) (rag.Service, rag.Principal, error) {
	var opts []Option
	if c, err := login.DefaultCache(); err == nil { // no user config dir means no cache to read
		opts = append(opts, WithLogin(login.NewSource(c, cfg.Remote.URL, login.Params{Issuer: cfg.Auth.OIDC.Issuer, ClientID: cfg.Auth.OIDC.ClientID})))
	}
	s, err := New(cfg.Remote.URL, cfg.Remote.Token, opts...)
	if err != nil {
		return nil, rag.Principal{}, err
	}
	return s, rag.Principal{}, nil
}

// loginRequired is ErrLoginRequired as a refusal, so that every frontend shows
// its text as it is.
type loginRequired struct{}

func (loginRequired) Error() string { return login.ErrLoginRequired.Error() }
func (loginRequired) Unwrap() []error {
	return []error{login.ErrLoginRequired, rag.Refused(rag.ErrUnauthenticated, login.ErrLoginRequired.Error())}
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// escape escapes a slash-separated path segment by segment.
func escape(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}

// escapeValue escapes a meta value as one path segment: "/" becomes %2F, and
// the dot segments "." and ".." are written as %2E so the server mux does not
// clean the path or redirect.
func escapeValue(v string) string {
	switch v {
	case ".":
		return "%2E"
	case "..":
		return "%2E%2E"
	}
	return url.PathEscape(v)
}

// request sends one call and returns the open response of a 2xx answer; any
// other status is mapped to a service error and the body closed.
func (s *Service) request(ctx context.Context, method, path string, q url.Values, body io.Reader, ctype string) (*http.Response, error) {
	u := s.base + apiPrefix + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	if s.token != "" {
		req.Header.Set("Authorization", "Bearer "+s.token)
	}
	if s.tenant != "" {
		req.Header.Set(rag.TenantHeader, s.tenant)
	}
	resp, err := s.hc.Do(req)
	if errors.Is(err, login.ErrLoginRequired) {
		return nil, loginRequired{}
	}
	if err != nil {
		// url.Error carries the URL only, never headers.
		return nil, err
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}
	defer func() { _ = resp.Body.Close() }()
	var e struct {
		Error string `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&e)
	return nil, statusErr(resp.StatusCode, e.Error)
}

func statusErr(code int, msg string) error {
	if msg == "" {
		msg = http.StatusText(code)
	}
	switch code {
	case http.StatusUnauthorized:
		return rag.Unauthenticated{Reason: "the remote rejected the credentials (run 'any-rag login', or set remote.token or ANY_RAG_REMOTE__TOKEN)"}
	case http.StatusForbidden:
		return fmt.Errorf("%w: %s", rag.ErrForbidden, msg)
	case http.StatusNotFound:
		return fmt.Errorf("%w: %s", rag.ErrNotFound, msg)
	case http.StatusConflict:
		return fmt.Errorf("%w: %s", rag.ErrExists, msg)
	case http.StatusBadRequest:
		return fmt.Errorf("%w: %s", rag.ErrInvalid, msg)
	case http.StatusGone:
		return fmt.Errorf("%w: %s", rag.ErrCursorExpired, msg)
	case http.StatusNotImplemented:
		return fmt.Errorf("%w: %s", rag.ErrNotImplemented, msg)
	case http.StatusTooManyRequests:
		return fmt.Errorf("%w: %s", rag.ErrBusy, msg)
	case http.StatusServiceUnavailable:
		// Only the server's timed out answer; any other 503 stays as it is.
		if msg == "timed out, try again" {
			return fmt.Errorf("%w: %s", context.DeadlineExceeded, msg)
		}
	}
	return fmt.Errorf("remote returned %d: %s", code, msg)
}

// call sends a JSON (or empty) request and decodes a JSON answer into out
// (nil for none).
func (s *Service) call(ctx context.Context, method, path string, q url.Values, in, out any) error {
	var body io.Reader
	ctype := ""
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body, ctype = bytes.NewReader(b), "application/json"
	}
	resp, err := s.request(ctx, method, path, q, body, ctype)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if out == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, maxJSON)).Decode(out)
}

// ListCollections implements rag.Service.
func (s *Service) ListCollections(ctx context.Context, _ rag.Principal) (out []rag.Collection, err error) {
	return out, s.call(ctx, http.MethodGet, "/collections", nil, nil, &out)
}

// CreateCollection implements rag.Service.
func (s *Service) CreateCollection(ctx context.Context, _ rag.Principal, spec rag.CollectionSpec) (c rag.Collection, err error) {
	return c, s.call(ctx, http.MethodPost, "/collections", nil, spec, &c)
}

// DeleteCollection implements rag.Service.
func (s *Service) DeleteCollection(ctx context.Context, _ rag.Principal, name string) error {
	return s.call(ctx, http.MethodDelete, "/collections/"+url.PathEscape(name), nil, nil, nil)
}

// docPath is the route of a document. A path the server mux would rewrite
// (empty or dot segments) is sent as one escaped segment, so that the call
// reaches that document and not another.
func docPath(ref rag.DocRef) string {
	p := escape(ref.Path)
	if slices.ContainsFunc(strings.Split(ref.Path, "/"), func(s string) bool { return s == "" || s == "." || s == ".." }) {
		p = escapeValue(ref.Path)
	}
	return "/collections/" + url.PathEscape(ref.Collection) + "/documents/" + p
}

// GetDocument implements rag.Service.
func (s *Service) GetDocument(ctx context.Context, _ rag.Principal, ref rag.DocRef, opt rag.GetOptions) (d rag.Document, err error) {
	q := url.Values{}
	if opt.Content || opt.Parts {
		q.Set("content", "true")
	}
	if opt.Parts {
		q.Set("parts", "true")
	}
	return d, s.call(ctx, http.MethodGet, docPath(ref), q, nil, &d)
}

// DeleteDocument implements rag.Service.
func (s *Service) DeleteDocument(ctx context.Context, _ rag.Principal, ref rag.DocRef) error {
	return s.call(ctx, http.MethodDelete, docPath(ref), nil, nil, nil)
}

// GetChunk implements rag.Service.
func (s *Service) GetChunk(ctx context.Context, _ rag.Principal, id rag.ChunkID) (c rag.Chunk, err error) {
	return c, s.call(ctx, http.MethodGet, "/chunks/"+url.PathEscape(string(id)), nil, nil, &c)
}

// Search implements rag.Service.
func (s *Service) Search(ctx context.Context, _ rag.Principal, req rag.SearchRequest) (out []rag.SearchHit, err error) {
	b, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	resp, err := s.request(ctx, http.MethodPost, "/search", nil, bytes.NewReader(b), "application/json")
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if req.Note != nil {
		*req.Note = resp.Header.Get(rag.NoteHeader)
	}
	body := json.NewDecoder(io.LimitReader(resp.Body, maxJSON))
	if !req.Brief {
		return out, body.Decode(&out)
	}
	var brief []rag.BriefHit
	err = body.Decode(&brief)
	for _, h := range brief {
		out = append(out, rag.SearchHit{Chunk: rag.Chunk{ID: h.ID, HeadingPath: h.HeadingPath}, Collection: h.Collection, Path: h.Path, Score: h.Score, Snippet: h.Snippet, Part: rag.Part{Number: h.Part, Of: h.Parts}})
	}
	return out, err
}

// Job implements rag.Service.
func (s *Service) Job(ctx context.Context, _ rag.Principal, id rag.JobID) (j rag.Job, err error) {
	return j, s.call(ctx, http.MethodGet, "/jobs/"+url.PathEscape(string(id)), nil, nil, &j)
}

// ListJobs implements rag.Service.
func (s *Service) ListJobs(ctx context.Context, _ rag.Principal, f rag.JobFilter) (out []rag.Job, err error) {
	q := url.Values{}
	if f.Status != "" {
		q.Set("status", string(f.Status))
	}
	if f.Kind != "" {
		q.Set("kind", string(f.Kind))
	}
	if f.Limit > 0 {
		q.Set("limit", strconv.Itoa(f.Limit))
	}
	return out, s.call(ctx, http.MethodGet, "/jobs", q, nil, &out)
}

// Whoami implements rag.Service: the remote's view of the token's principal.
func (s *Service) Whoami(ctx context.Context, _ rag.Principal) (p rag.Principal, err error) {
	return p, s.call(ctx, http.MethodGet, "/whoami", nil, nil, &p)
}

// Ready implements rag.Service by asking the remote's readiness probe.
func (s *Service) Ready(ctx context.Context) error {
	// No Authorization header: /readyz is an unauthenticated route (always).
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+"/readyz", nil)
	if err != nil {
		return err
	}
	resp, err := s.hc.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("remote not ready: %d", resp.StatusCode)
	}
	return nil
}

// Ingest uploads the files as one multipart request. With req.Wait it then
// polls every returned job until it is done; a failed or dead job is an error.
func (s *Service) Ingest(ctx context.Context, p rag.Principal, req rag.IngestRequest) (res rag.IngestResult, err error) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if req.WarnMissing {
		if err := mw.WriteField("warn_missing", "true"); err != nil {
			return res, err
		}
	}
	for _, f := range req.Files {
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename="%s"`, strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(f.Path)))
		h.Set("Content-Type", "text/markdown")
		w, err := mw.CreatePart(h)
		if err != nil {
			return res, err
		}
		if _, err := w.Write(f.Content); err != nil {
			return res, err
		}
		for _, m := range []struct {
			field string
			kv    map[string]string
		}{{"meta", f.Meta}, {"internal_meta", f.InternalMeta}} {
			for k, v := range m.kv {
				if err := mw.WriteField(m.field, k+"="+v); err != nil {
					return res, err
				}
			}
		}
		for _, l := range f.Links {
			if err := mw.WriteField("link", l.To.Collection+"/"+l.To.Path); err != nil {
				return res, err
			}
			if err := mw.WriteField("relation", string(l.Relation)); err != nil {
				return res, err
			}
		}
	}
	if err := mw.Close(); err != nil {
		return res, err
	}
	resp, err := s.request(ctx, http.MethodPost, "/collections/"+url.PathEscape(req.Collection)+"/documents", nil, &buf, mw.FormDataContentType())
	if err != nil {
		return res, err
	}
	defer func() { _ = resp.Body.Close() }()
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxJSON)).Decode(&res); err != nil {
		return res, err
	}
	if req.Wait {
		for _, id := range res.JobIDs {
			if err := s.waitJob(ctx, p, id); err != nil {
				return res, err
			}
		}
	}
	return res, nil
}

func (s *Service) waitJob(ctx context.Context, p rag.Principal, id rag.JobID) error {
	for {
		j, err := s.Job(ctx, p, id)
		if err != nil {
			return err
		}
		switch j.Status {
		case rag.JobDone:
			return nil
		case rag.JobFailed, rag.JobDead:
			return fmt.Errorf("job %s %s: %s", id, j.Status, j.LastError)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(s.poll):
		}
	}
}

// Changes implements rag.Service: the remote's NDJSON feed, streamed.
func (s *Service) Changes(ctx context.Context, _ rag.Principal, req rag.ChangesRequest) (io.ReadCloser, error) {
	q := url.Values{"collection": {req.Collection}, "after": {strconv.FormatInt(req.After, 10)}}
	if req.Limit > 0 {
		q.Set("limit", strconv.Itoa(req.Limit))
	}
	if req.Full {
		q.Set("full", "true")
	}
	resp, err := s.request(ctx, http.MethodGet, "/sync/changes", q, nil, "")
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// Apply implements rag.Service: the records are streamed to the remote, which
// queues embedding itself (opt.Wait has no effect remotely).
func (s *Service) Apply(ctx context.Context, _ rag.Principal, recs io.ReadCloser, opt rag.ApplyOptions) (rep rag.ApplyReport, err error) {
	defer func() { err = errors.Join(err, recs.Close()) }()
	q := url.Values{"collection": {opt.Collection}}
	if opt.DryRun {
		q.Set("dry_run", "true")
	}
	if opt.Force {
		q.Set("force", "true")
	}
	resp, err := s.request(ctx, http.MethodPost, "/sync/apply", q, recs, "application/x-ndjson")
	if err != nil {
		return rep, err
	}
	defer func() { _ = resp.Body.Close() }()
	return rep, json.NewDecoder(io.LimitReader(resp.Body, maxJSON)).Decode(&rep)
}

func refParam(ref rag.DocRef) string { return ref.Collection + "/" + ref.Path }

// Link implements rag.Service.
func (s *Service) Link(ctx context.Context, _ rag.Principal, l rag.Link) error {
	return s.call(ctx, http.MethodPost, "/links", nil, l, nil)
}

// Unlink implements rag.Service.
func (s *Service) Unlink(ctx context.Context, _ rag.Principal, from, to rag.DocRef, relation rag.Relation) (n int, err error) {
	q := url.Values{"from": {refParam(from)}, "to": {refParam(to)}, "relation": {string(relation)}}
	var out struct {
		Removed int `json:"removed"`
	}
	err = s.call(ctx, http.MethodDelete, "/links", q, nil, &out)
	return out.Removed, err
}

// Links implements rag.Service.
func (s *Service) Links(ctx context.Context, _ rag.Principal, ref rag.DocRef) (out []rag.Link, err error) {
	return out, s.call(ctx, http.MethodGet, "/collections/"+url.PathEscape(ref.Collection)+"/links/"+escape(ref.Path), nil, nil, &out)
}

// Graph implements rag.Service.
func (s *Service) Graph(ctx context.Context, _ rag.Principal, req rag.GraphRequest) (g rag.Graph, err error) {
	q := url.Values{"collection": req.Collections}
	if req.Limit > 0 {
		q.Set("limit", strconv.Itoa(req.Limit))
	}
	return g, s.call(ctx, http.MethodGet, "/graph", q, nil, &g)
}

// Similar implements rag.Service.
func (s *Service) Similar(ctx context.Context, _ rag.Principal, req rag.SimilarRequest) (out []rag.SimilarLink, err error) {
	return out, s.call(ctx, http.MethodPost, "/graph/similar", nil, req, &out)
}

// AdminExport is local only: a full backup reads the database directly.
func (s *Service) AdminExport(context.Context, rag.Principal, io.Writer) (rag.BackupReport, error) {
	return rag.BackupReport{}, errLocalBackup
}

// AdminImport is local only, like AdminExport.
func (s *Service) AdminImport(context.Context, rag.Principal, io.Reader, bool) (rag.BackupReport, error) {
	return rag.BackupReport{}, errLocalBackup
}

var errLocalBackup = fmt.Errorf("full backup runs against the local database only, not through remote.url: %w", rag.ErrInvalid)

// ExportBundle writes the remote change feeds of the named collections (all
// readable when none is named) as one .tar.gz bundle.
func (s *Service) ExportBundle(ctx context.Context, p rag.Principal, w io.Writer, names []string) ([]string, error) {
	if len(names) == 0 {
		cols, err := s.ListCollections(ctx, p)
		if err != nil {
			return nil, err
		}
		for _, c := range cols {
			names = append(names, c.Name)
		}
	}
	bw := sync.NewBundleWriter(w)
	for _, name := range names {
		if err := s.addCollection(ctx, p, bw, name); err != nil {
			return nil, err
		}
	}
	if err := bw.Close(); err != nil {
		return nil, err
	}
	return names, nil
}

// addCollection spools one feed to a temp file (tar needs the entry size
// first), so memory stays bounded by one collection at a time on disk.
func (s *Service) addCollection(ctx context.Context, p rag.Principal, bw *sync.BundleWriter, name string) (err error) {
	rc, err := s.Changes(ctx, p, rag.ChangesRequest{Collection: name})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, rc.Close()) }()
	f, err := os.CreateTemp("", "any-rag-feed-*")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close(), os.Remove(f.Name())) }()
	size, err := io.Copy(f, rc)
	if err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return bw.Add(name, size, f)
}

// ImportBundle applies each file of a bundle on the remote.
func (s *Service) ImportBundle(ctx context.Context, p rag.Principal, r io.Reader, opt rag.ApplyOptions) (map[string]rag.ApplyReport, error) {
	reports := map[string]rag.ApplyReport{}
	err := sync.ReadBundle(r, func(name string, recs io.Reader) error {
		rep, err := s.Apply(ctx, p, io.NopCloser(recs), opt)
		reports[name] = rep
		return err
	})
	return reports, err
}

var _ rag.Service = (*Service)(nil)

// MetaFields implements rag.Service.
func (s *Service) MetaFields(ctx context.Context, _ rag.Principal) (out []rag.MetaField, err error) {
	return out, s.call(ctx, http.MethodGet, "/meta/fields", nil, nil, &out)
}

// SetMeta implements rag.Service.
func (s *Service) SetMeta(ctx context.Context, _ rag.Principal, c rag.MetaChange) (d rag.Document, err error) {
	body := struct {
		Set      map[string]string `json:"set,omitempty"`
		Unset    []string          `json:"unset,omitempty"`
		Internal bool              `json:"internal,omitempty"`
	}{c.Set, c.Unset, c.Internal}
	return d, s.call(ctx, http.MethodPatch, docPath(c.Ref), nil, body, &d)
}

// FindByMeta implements rag.Service.
func (s *Service) FindByMeta(ctx context.Context, _ rag.Principal, q rag.MetaQuery) (pg rag.MetaPage, err error) {
	scope := "meta"
	if q.Internal {
		scope = "internal"
	}
	path := "/meta/" + scope + "/" + url.PathEscape(q.Key)
	if q.Value != nil {
		if *q.Value == "" {
			return pg, fmt.Errorf("meta value is empty: %w", rag.ErrInvalid)
		}
		path += "/" + escapeValue(*q.Value)
	}
	v := url.Values{}
	if q.Cursor != "" {
		v.Set("cursor", q.Cursor)
	}
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	if !q.Brief {
		return pg, s.call(ctx, http.MethodGet, path, v, nil, &pg)
	}
	v.Set("brief", "true")
	var brief rag.BriefPage
	err = s.call(ctx, http.MethodGet, path, v, nil, &brief)
	pg.NextCursor = brief.NextCursor
	for _, d := range brief.Documents {
		doc := rag.Document{Collection: d.Collection, Path: d.Path, Status: d.Status}
		if d.Title != "" {
			doc.FrontMatter = map[string]any{"title": d.Title}
		}
		pg.Documents = append(pg.Documents, doc)
	}
	return pg, err
}
