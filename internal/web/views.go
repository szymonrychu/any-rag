package web

import (
	"log/slog"
	"net/http"

	"github.com/szymonrychu/any-rag/internal/api"
	"github.com/szymonrychu/any-rag/internal/rag"
)

func NewViews(o Options) http.Handler {
	if o.MaxUpload <= 0 {
		o.MaxUpload = api.DefaultMaxUpload
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	h := &handler{o: o}
	mux := http.NewServeMux()
	mux.HandleFunc("/", h.view(func(*handler, rag.Principal, http.ResponseWriter, *http.Request) error { return rag.ErrNotFound }))
	return mux
}

func (h *handler) view(f pageFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, err := h.o.Auth(r)
		if err == nil {
			r.Body = http.MaxBytesReader(w, r.Body, h.o.MaxUpload)
			err = f(h, p, w, r)
		}
		if err != nil {
			api.Fail(w, r, err, h.o.Resource, h.o.Log)
		}
	}
}
