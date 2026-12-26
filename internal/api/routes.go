package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/szymonrychu/any-rag/internal/rag"
)

type route struct {
	pattern string // "METHOD /path" as registered on the mux
	h       http.HandlerFunc
	needs   need
}

// need names what a route is registered on.
type need int

const (
	always       need = iota
	needService       // the server has a Service
	needResource      // token authentication is on (Options.Resource)
)

// Routes lists the registered routes ("METHOD /path"), health included; the
// OpenAPI contract test walks it.
func Routes() []string {
	var out []string
	for _, rt := range (&Server{}).routes() {
		out = append(out, rt.pattern)
	}
	return out
}

type apiHandler func(s *Server, p rag.Principal, w http.ResponseWriter, r *http.Request) error

// routes is the single list of routes: health, readiness, resource metadata
// and the /api/v1 set.
func (s *Server) routes() []route {
	api := func(pattern string, h apiHandler) route { return route{pattern, s.handle(h), needService} }
	return []route{
		{"GET /healthz", s.healthz, always},
		{"GET /readyz", s.readyz, always},
		{"GET " + MetadataPath, s.resourceMetadata, needResource},
		api("GET /api/v1/collections", (*Server).listCollections),
		api("POST /api/v1/collections", (*Server).createCollection),
		api("DELETE /api/v1/collections/{c}", (*Server).deleteCollection),
		api("POST /api/v1/collections/{c}/documents", (*Server).upload),
		api("GET /api/v1/collections/{c}/documents/{path...}", (*Server).getDocument),
		api("PATCH /api/v1/collections/{c}/documents/{path...}", (*Server).patchMeta),
		api("DELETE /api/v1/collections/{c}/documents/{path...}", (*Server).deleteDocument),
		api("GET /api/v1/meta/fields", (*Server).metaFields),
		api("GET /api/v1/meta/{scope}/{key}", (*Server).findByMeta),
		api("GET /api/v1/meta/{scope}/{key}/{value...}", (*Server).findByMeta),
		api("GET /api/v1/collections/{c}/links/{path...}", (*Server).links),
		api("POST /api/v1/links", (*Server).link),
		api("DELETE /api/v1/links", (*Server).unlink),
		api("GET /api/v1/graph", (*Server).graph),
		api("POST /api/v1/graph/similar", (*Server).similar),
		api("GET /api/v1/chunks/{id}", (*Server).getChunk),
		api("POST /api/v1/search", (*Server).search),
		api("GET /api/v1/jobs", (*Server).listJobs),
		api("GET /api/v1/jobs/{id}", (*Server).getJob),
		api("GET /api/v1/sync/changes", (*Server).changes),
		api("POST /api/v1/sync/apply", (*Server).apply),
		api("GET /api/v1/whoami", (*Server).whoami),
		{"GET /api/v1/tenants", s.tenants, needService},
	}
}

// handle authenticates, runs h and maps its error to a status.
func (s *Server) handle(h apiHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, err := s.o.Auth(r)
		if err == nil {
			r.Body = http.MaxBytesReader(w, r.Body, s.o.MaxUpload)
			err = h(s, p, w, r)
		}
		if err != nil {
			s.fail(w, r, err)
		}
	}
}

type badRequest struct{ msg string }

func (e badRequest) Error() string { return e.msg }

// retryAfter is the Retry-After in seconds of a 429 and a 503.
const retryAfter = "5"

// fail maps err to a status and a JSON error body. Statuses other than 400
// carry a fixed message: store and engine errors wrap ids, paths and SQL text
// that must not reach clients, so the detail is only logged. A 400 echoes the
// message of our own input validation (badRequest).
func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	s.failFor(w, r, err, s.o.Resource)
}

// failFor is fail with a 401 naming the metadata of res.
func (s *Server) failFor(w http.ResponseWriter, r *http.Request, err error, res *ProtectedResource) {
	Fail(w, r, err, res, s.o.Log)
}

func Invalid(msg string) error { return badRequest{msg} }

func Fail(w http.ResponseWriter, r *http.Request, err error, res *ProtectedResource, log *slog.Logger) {
	var br badRequest
	var mf *rag.MetaFieldError
	var tooBig *http.MaxBytesError
	var code int
	var msg string
	switch {
	case errors.Is(err, rag.ErrUnauthenticated):
		code, msg = http.StatusUnauthorized, "unauthenticated"
	case errors.Is(err, rag.ErrForbidden):
		code, msg = http.StatusForbidden, "forbidden"
	case errors.Is(err, rag.ErrNotFound):
		code, msg = http.StatusNotFound, "not found"
	case errors.Is(err, rag.ErrExists):
		code, msg = http.StatusConflict, "already exists"
	case errors.As(err, &mf):
		code, msg = http.StatusBadRequest, mf.Msg
	case errors.Is(err, rag.ErrInvalid):
		code, msg = http.StatusBadRequest, "invalid input"
	case errors.Is(err, rag.ErrCursorExpired):
		code, msg = http.StatusGone, "sync cursor expired: resync in full"
	case errors.Is(err, rag.ErrNotImplemented):
		code, msg = http.StatusNotImplemented, "not implemented"
	case errors.As(err, &tooBig):
		code, msg = http.StatusRequestEntityTooLarge, "request body too large"
	case errors.As(err, &br):
		code, msg = http.StatusBadRequest, br.msg
	case errors.Is(err, rag.ErrBusy):
		code, msg = http.StatusTooManyRequests, "too many searches in flight, try again shortly"
		w.Header().Set("Retry-After", retryAfter)
	case errors.Is(err, context.DeadlineExceeded):
		code, msg = http.StatusServiceUnavailable, "timed out, try again"
		w.Header().Set("Retry-After", retryAfter)
	default:
		code, msg = http.StatusInternalServerError, "internal error"
	}
	switch code {
	case http.StatusUnauthorized:
		if res != nil {
			w.Header().Set("WWW-Authenticate", res.ChallengeFor(r))
		}
		// Routine (every expired token) and the error text may carry token
		// or claim values: Debug, and only the fixed reason category.
		reason := "unauthenticated"
		var ue rag.Unauthenticated
		if errors.As(err, &ue) {
			reason = ue.Reason
		}
		log.Debug("request unauthenticated", "reason", reason)
	case http.StatusInternalServerError:
		log.Error("request failed", "error", err)
	default:
		log.Info("request rejected", "status", code, "error", err)
	}
	writeJSON(w, code, map[string]string{"error": msg})
}

// nonNil turns a nil slice into an empty one so it encodes as [] not null.
func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return err
		}
		return badRequest{"invalid JSON body: " + err.Error()}
	}
	return nil
}

func (s *Server) listCollections(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	cols, err := s.o.Service.ListCollections(r.Context(), p)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, nonNil(cols))
	return nil
}

func (s *Server) createCollection(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	var spec rag.CollectionSpec
	if err := decode(r, &spec); err != nil {
		return err
	}
	if spec.Name == "" {
		return badRequest{"name is required"}
	}
	c, err := s.o.Service.CreateCollection(r.Context(), p, spec)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, c)
	return nil
}

func (s *Server) deleteCollection(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	if err := s.o.Service.DeleteCollection(r.Context(), p, r.PathValue("c")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// upload accepts one Markdown body (the document path in the path query
// parameter) or multipart/form-data with one file part per document (the part
// file name is the path). It never waits for embedding: 202 with the job ids.
func (s *Server) upload(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	req := rag.IngestRequest{Collection: r.PathValue("c")}
	mt, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mt == "multipart/form-data" {
		mr := multipart.NewReader(r.Body, params["boundary"])
		for {
			part, err := mr.NextPart()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return badRequest{"invalid multipart body: " + err.Error()}
			}
			// Part.FileName strips directories; the document path keeps them.
			_, disp, _ := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
			name := disp["filename"]
			if name == "" {
				if part.FormName() == "warn_missing" {
					b, err := io.ReadAll(io.LimitReader(part, 16))
					if err != nil {
						return err
					}
					req.WarnMissing = string(b) == "true"
					continue
				}
				// A link or relation field belongs to the file part before it.
				if err := addLinkField(&req, part.FormName(), part); err != nil {
					return err
				}
				continue
			}
			content, err := io.ReadAll(part)
			if err != nil {
				return err
			}
			req.Files = append(req.Files, rag.IngestFile{Path: name, Content: content})
		}
	} else {
		path := r.URL.Query().Get("path")
		if path == "" {
			return badRequest{"path query parameter is required for a single-document upload"}
		}
		content, err := io.ReadAll(r.Body)
		if err != nil {
			return err
		}
		req.Files = []rag.IngestFile{{Path: path, Content: content}}
	}
	if len(req.Files) == 0 {
		return badRequest{"no files in the request"}
	}
	q := r.URL.Query()
	for i := range req.Files {
		for _, target := range q["link"] {
			to, err := parseRef("link", target)
			if err != nil {
				return err
			}
			req.Files[i].Links = append(req.Files[i].Links, rag.Link{To: to, Relation: rag.Relation(q.Get("relation"))})
		}
	}
	res, err := s.o.Service.Ingest(r.Context(), p, req)
	if err != nil {
		return err
	}
	res.JobIDs = nonNil(res.JobIDs)
	writeJSON(w, http.StatusAccepted, res)
	return nil
}

// addLinkField handles a non-file multipart field of the last file: "link"
// starts a link to <collection>/<path>, "relation" sets the relation of the
// link before it.
func addLinkField(req *rag.IngestRequest, name string, part io.Reader) error {
	if name == "meta" || name == "internal_meta" {
		return addMetaField(req, name, part)
	}
	if name != "link" && name != "relation" {
		return nil
	}
	if len(req.Files) == 0 {
		return badRequest{name + " field must follow a file part"}
	}
	b, err := io.ReadAll(io.LimitReader(part, 4096))
	if err != nil {
		return err
	}
	f := &req.Files[len(req.Files)-1]
	if name == "link" {
		to, err := parseRef("link", string(b))
		if err != nil {
			return err
		}
		f.Links = append(f.Links, rag.Link{To: to})
		return nil
	}
	if len(f.Links) == 0 {
		return badRequest{"relation field must follow a link field"}
	}
	f.Links[len(f.Links)-1].Relation = rag.Relation(b)
	return nil
}

// addMetaField handles a "meta" or "internal_meta" multipart field ("key=value")
// of the last file.
func addMetaField(req *rag.IngestRequest, name string, part io.Reader) error {
	if len(req.Files) == 0 {
		return badRequest{name + " field must follow a file part"}
	}
	b, err := io.ReadAll(io.LimitReader(part, rag.MetaMaxValueBytes+rag.MetaMaxKeyLen+2))
	if err != nil {
		return err
	}
	k, v, ok := strings.Cut(string(b), "=")
	if !ok {
		return badRequest{name + " field must be key=value"}
	}
	f := &req.Files[len(req.Files)-1]
	m := &f.Meta
	if name == "internal_meta" {
		m = &f.InternalMeta
	}
	if *m == nil {
		*m = map[string]string{}
	}
	(*m)[k] = v
	return nil
}

// parseRef splits "<collection>/<path>" at the first slash.
func parseRef(name, s string) (rag.DocRef, error) {
	c, p, ok := strings.Cut(s, "/")
	if !ok || c == "" || p == "" {
		return rag.DocRef{}, badRequest{name + " must be <collection>/<path>"}
	}
	return rag.DocRef{Collection: c, Path: p}, nil
}

func (s *Server) link(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	var l rag.Link
	if err := decode(r, &l); err != nil {
		return err
	}
	if l.Relation != "" && !l.Relation.Valid() {
		return badRequest{fmt.Sprintf("unknown relation %q", l.Relation)}
	}
	if err := s.o.Service.Link(r.Context(), p, l); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) unlink(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	from, err := parseRef("from", q.Get("from"))
	if err != nil {
		return err
	}
	to, err := parseRef("to", q.Get("to"))
	if err != nil {
		return err
	}
	rel := rag.Relation(q.Get("relation"))
	if rel != "" && !rel.Valid() {
		return badRequest{fmt.Sprintf("unknown relation %q", rel)}
	}
	n, err := s.o.Service.Unlink(r.Context(), p, from, to, rel)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]int{"removed": n})
	return nil
}

func (s *Server) links(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	ls, err := s.o.Service.Links(r.Context(), p, ref(r))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, nonNil(ls))
	return nil
}

func (s *Server) graph(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	req := rag.GraphRequest{Collections: q["collection"]}
	var err error
	if req.Limit, err = intParam(q, "limit", 1); err != nil {
		return err
	}
	g, err := s.o.Service.Graph(r.Context(), p, req)
	if err != nil {
		return err
	}
	g.Nodes, g.Edges = nonNil(g.Nodes), nonNil(g.Edges)
	writeJSON(w, http.StatusOK, g)
	return nil
}

func (s *Server) similar(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	var req rag.SimilarRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	out, err := s.o.Service.Similar(r.Context(), p, req)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, nonNil(out))
	return nil
}

func ref(r *http.Request) rag.DocRef {
	return rag.DocRef{Collection: r.PathValue("c"), Path: r.PathValue("path")}
}

func (s *Server) getDocument(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	var opts rag.GetOptions
	for name, dst := range map[string]*bool{"content": &opts.Content, "parts": &opts.Parts} {
		if v := r.URL.Query().Get(name); v != "" {
			var err error
			if *dst, err = strconv.ParseBool(v); err != nil {
				return badRequest{fmt.Sprintf("%s must be a boolean, got %q", name, v)}
			}
		}
	}
	d, err := s.o.Service.GetDocument(r.Context(), p, ref(r), opts)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, d)
	return nil
}

// patchMeta sets and unsets keys of the document's meta (internal_meta with
// "internal": true).
func (s *Server) patchMeta(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Set      map[string]string `json:"set"`
		Unset    []string          `json:"unset"`
		Internal bool              `json:"internal"`
	}
	if err := decode(r, &body); err != nil {
		return err
	}
	if err := rag.ValidateMetaChange(body.Set, body.Unset); err != nil {
		return badRequest{err.Error()}
	}
	d, err := s.o.Service.SetMeta(r.Context(), p, rag.MetaChange{Ref: ref(r), Set: body.Set, Unset: body.Unset, Internal: body.Internal})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, d)
	return nil
}

// metaFields returns the internal_meta field definitions.
func (s *Server) metaFields(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	fs, err := s.o.Service.MetaFields(r.Context(), p)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, nonNil(fs))
	return nil
}

// findByMeta pages the readable documents holding the key (and the value,
// when the path has one) in scope meta or internal.
func (s *Server) findByMeta(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	q := rag.MetaQuery{Key: r.PathValue("key"), Cursor: r.URL.Query().Get("cursor")}
	switch scope := r.PathValue("scope"); scope {
	case "meta":
	case "internal":
		q.Internal = true
	default:
		return badRequest{fmt.Sprintf("scope must be meta or internal, not %q", scope)}
	}
	if v := r.PathValue("value"); v != "" {
		q.Value = &v
	}
	var err error
	if q.Limit, err = intParam(r.URL.Query(), "limit", 1); err != nil {
		return err
	}
	pg, err := s.o.Service.FindByMeta(r.Context(), p, q)
	if err != nil {
		return err
	}
	pg.Documents = nonNil(pg.Documents)
	if r.URL.Query().Get("brief") == "true" {
		writeJSON(w, http.StatusOK, pg.Brief())
		return nil
	}
	writeJSON(w, http.StatusOK, pg)
	return nil
}

func (s *Server) deleteDocument(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	if err := s.o.Service.DeleteDocument(r.Context(), p, ref(r)); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) getChunk(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	c, err := s.o.Service.GetChunk(r.Context(), p, rag.ChunkID(r.PathValue("id")))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, c)
	return nil
}

func DecodeSearch(r *http.Request) (rag.SearchRequest, error) {
	var req rag.SearchRequest
	if err := decode(r, &req); err != nil {
		return req, err
	}
	if strings.TrimSpace(req.Query) == "" && len(req.Queries) == 0 {
		return req, badRequest{"query or queries is required"}
	}
	for _, m := range req.Methods {
		if !m.Valid() {
			return req, badRequest{fmt.Sprintf("unknown method %q", m)}
		}
	}
	return req, nil
}

func (s *Server) search(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	req, err := DecodeSearch(r)
	if err != nil {
		return err
	}
	var note string
	req.Note = &note
	hits, err := s.o.Service.Search(r.Context(), p, req)
	if err != nil {
		return err
	}
	if note != "" {
		w.Header().Set(rag.NoteHeader, note)
	}
	if req.Brief {
		writeJSON(w, http.StatusOK, rag.BriefHits(hits))
		return nil
	}
	writeJSON(w, http.StatusOK, nonNil(hits))
	return nil
}

func (s *Server) listJobs(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	f := rag.JobFilter{Status: rag.JobStatus(q.Get("status")), Kind: rag.JobKind(q.Get("kind"))}
	if f.Status != "" && !f.Status.Valid() {
		return badRequest{fmt.Sprintf("unknown status %q", f.Status)}
	}
	var err error
	if f.Limit, err = intParam(q, "limit", 1); err != nil {
		return err
	}
	jobs, err := s.o.Service.ListJobs(r.Context(), p, f)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, nonNil(jobs))
	return nil
}

func (s *Server) getJob(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	j, err := s.o.Service.Job(r.Context(), p, rag.JobID(r.PathValue("id")))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, j)
	return nil
}

func (s *Server) changes(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	req := rag.ChangesRequest{Collection: q.Get("collection")}
	if req.Collection == "" {
		return badRequest{"collection is required"}
	}
	var err error
	if req.After, err = intParam[int64](q, "after", 0); err != nil {
		return err
	}
	if req.Limit, err = intParam(q, "limit", 1); err != nil {
		return err
	}
	req.Full = q.Get("full") == "true"
	rc, err := s.o.Service.Changes(r.Context(), p, req)
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()
	w.Header().Set("Content-Type", "application/x-ndjson")
	if _, err := io.Copy(w, rc); err != nil {
		// Headers are sent already: the status cannot change, only be logged.
		s.o.Log.Error("streaming change feed failed", "error", err)
	}
	return nil
}

func (s *Server) apply(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	opt := rag.ApplyOptions{Collection: q.Get("collection"), DryRun: q.Get("dry_run") == "true", Force: q.Get("force") == "true"}
	if opt.Collection == "" {
		return badRequest{"collection is required"}
	}
	rep, err := s.o.Service.Apply(r.Context(), p, r.Body, opt)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, rep)
	return nil
}

func (s *Server) whoami(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	who, err := s.o.Service.Whoami(r.Context(), p)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, who)
	return nil
}

func (s *Server) tenants(w http.ResponseWriter, r *http.Request) {
	list := s.o.Tenants
	if list == nil {
		list = func(r *http.Request) ([]string, string, error) {
			p, err := s.o.Auth(r)
			return []string{string(p.TenantID)}, "", err
		}
	}
	tenants, def, err := list(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if tenants == nil {
		tenants = []string{}
	}
	writeJSON(w, http.StatusOK, struct {
		Tenants []string `json:"tenants"`
		Default string   `json:"default"`
	}{tenants, def})
}

// intParam reads an optional integer query parameter of at least min (0 when absent).
func intParam[T int | int64](q url.Values, name string, min T) (T, error) {
	v := q.Get(name)
	if v == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || T(n) < min {
		return 0, badRequest{fmt.Sprintf("%s must be an integer of at least %d", name, min)}
	}
	return T(n), nil
}
