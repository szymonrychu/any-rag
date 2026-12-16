package web

import (
	"net/http"

	"github.com/szymonrychu/any-rag/internal/rag"
)

// NewWithPostPage is New plus a POST page that exists only to exercise the CSRF
// guard and the answer after a session ends.
func NewWithPostPage(o Options) http.Handler {
	return build(o, func(page pageRegistrar) {
		page("POST /_test/post", func(_ *handler, _ rag.Principal, w http.ResponseWriter, _ *http.Request) error {
			_, _ = w.Write([]byte("posted"))
			return nil
		})
	})
}
