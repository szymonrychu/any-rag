package oidcsession

import (
	"context"
	"net/http"
	"sync"
)

type holderKey struct{}

// holder keeps the resolution of one request: the app asks for the session
// several times, and a refresh must not run for each of them.
type holder struct {
	mu   sync.Mutex
	done bool
	s    Session
	err  error
}

// Middleware makes Current resolve once per request. The inner handler gets a
// copy of the request, and a ServeMux sets Pattern on that copy only; it is
// copied back so that an outer handler (metrics, logging) still sees the route.
func (m *Manager) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inner := r.WithContext(context.WithValue(r.Context(), holderKey{}, &holder{}))
		next.ServeHTTP(w, inner)
		r.Pattern = inner.Pattern
	})
}

// Current is the session of a request: ErrNoSession, ErrEnded or ErrUnavailable
// (see their text) or an error of the Store, which is not a missing session.
func (m *Manager) Current(r *http.Request) (Session, error) {
	h, ok := r.Context().Value(holderKey{}).(*holder)
	if !ok {
		return m.current(r)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.done {
		h.s, h.err = m.current(r)
		h.done = true
	}
	return h.s, h.err
}

// forget drops the memoised resolution after the request changed the session.
func (m *Manager) forget(r *http.Request) {
	if h, ok := r.Context().Value(holderKey{}).(*holder); ok {
		h.mu.Lock()
		h.done = false
		h.mu.Unlock()
	}
}

func (m *Manager) current(r *http.Request) (Session, error) {
	id := m.handle(r)
	if id == "" {
		return Session{}, ErrNoSession
	}
	return m.resolve(r.Context(), id)
}
