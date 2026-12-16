package login

import (
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/szymonrychu/any-rag/internal/config"
)

// Transport sends the bearer token of Source with every request. On a 401 to
// a request that carried one it asks the Source for a newer token and sends
// the request once more, when its body can be replayed. It never repeats
// twice and never changes the caller's request.
type Transport struct {
	Source *Source
	Base   http.RoundTripper // nil: http.DefaultTransport
}

// RoundTrip implements http.RoundTripper.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.Base
	if base == nil {
		base = http.DefaultTransport
	}
	fail := func(err error) (*http.Response, error) {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	tok, err := t.Source.Token(req.Context())
	if err != nil {
		return fail(err)
	}
	if tok == "" {
		return base.RoundTrip(req)
	}
	if req.URL.Scheme == "http" && !config.Loopback(req.URL.Hostname()) {
		return fail(fmt.Errorf("refusing to send a token over cleartext http to %s, use https: %w", req.URL.Hostname(), config.ErrInvalid))
	}
	resp, err := base.RoundTrip(withBearer(req, tok))
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		return resp, err
	}
	if req.Body != nil && req.Body != http.NoBody && req.GetBody == nil {
		return resp, nil // the body is gone, so the request cannot be repeated
	}
	newer, err := t.Source.Newer(req.Context(), tok)
	if errors.Is(err, ErrLoginRequired) {
		_ = resp.Body.Close()
		return nil, err
	}
	if err != nil || newer == "" || newer == tok {
		return resp, nil
	}
	retry := withBearer(req, newer)
	if req.GetBody != nil {
		if retry.Body, err = req.GetBody(); err != nil {
			return resp, nil
		}
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	_ = resp.Body.Close()
	return base.RoundTrip(retry)
}

func withBearer(req *http.Request, tok string) *http.Request {
	r := req.Clone(req.Context())
	r.Header.Set("Authorization", "Bearer "+tok)
	return r
}
