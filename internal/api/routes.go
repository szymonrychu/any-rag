package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
		api("DELETE /api/v1/collections/{c}/documents/{path...}", (*Server).deleteDocument),
		api("GET /api/v1/chunks/{id}", (*Server).getChunk),
		api("POST /api/v1/search", (*Server).search),
		api("GET /api/v1/jobs", (*Server).listJobs),
		api("GET /api/v1/jobs/{id}", (*Server).getJob),
		api("GET /api/v1/sync/changes", (*Server).changes),
		api("POST /api/v1/sync/apply", (*Server).apply),
		api("GET /api/v1/whoami", (*Server).whoami),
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
			s.fail(w, err)
		}
	}
}

type badRequest struct{ msg string }

func (e badRequest) Error() string { return e.msg }

// fail maps err to a status and a JSON error body. Statuses other than 400
// carry a fixed message: store and engine errors wrap ids, paths and SQL text
// that must not reach clients, so the detail is only logged. A 400 echoes the
// message of our own input validation (badRequest).
func (s *Server) fail(w http.ResponseWriter, err error) {
	var br badRequest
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
	default:
		code, msg = http.StatusInternalServerError, "internal error"
	}
	switch code {
	case http.StatusUnauthorized:
		if s.o.Resource != nil {
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+s.o.Resource.MetadataURL()+`"`)
		}
		// Routine (every expired token) and the error text may carry token
		// or claim values: Debug, and only the fixed reason category.
		reason := "unauthenticated"
		var ue rag.Unauthenticated
		if errors.As(err, &ue) {
			reason = ue.Reason
		}
		s.o.Log.Debug("request unauthenticated", "reason", reason)
	case http.StatusInternalServerError:
		s.o.Log.Error("request failed", "error", err)
	default:
		s.o.Log.Info("request rejected", "status", code, "error", err)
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
	res, err := s.o.Service.Ingest(r.Context(), p, req)
	if err != nil {
		return err
	}
	res.JobIDs = nonNil(res.JobIDs)
	writeJSON(w, http.StatusAccepted, res)
	return nil
}

func ref(r *http.Request) rag.DocRef {
	return rag.DocRef{Collection: r.PathValue("c"), Path: r.PathValue("path")}
}

func (s *Server) getDocument(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	d, err := s.o.Service.GetDocument(r.Context(), p, ref(r))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, d)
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

func (s *Server) search(p rag.Principal, w http.ResponseWriter, r *http.Request) error {
	var req rag.SearchRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	if strings.TrimSpace(req.Query) == "" && len(req.Queries) == 0 {
		return badRequest{"query or queries is required"}
	}
	if req.Mode != "" && !req.Mode.Valid() {
		return badRequest{fmt.Sprintf("unknown mode %q", req.Mode)}
	}
	hits, err := s.o.Service.Search(r.Context(), p, req)
	if err != nil {
		return err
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
