package web

import (
	"net/http"

	"github.com/szymonrychu/any-rag/internal/rag"
)

// NewWithPostPage is New plus a few POST pages that exist only to exercise the
// CSRF guard and the resend after a session ends.
func NewWithPostPage(o Options) http.Handler {
	return build(o, func(page pageRegistrar) {
		page("POST /_test/post", func(_ *handler, _ rag.Principal, w http.ResponseWriter, _ *http.Request) error {
			_, _ = w.Write([]byte("posted"))
			return nil
		})
		// POST /_test/seen answers what the handler sees of the resend field.
		page("POST /_test/seen", func(_ *handler, _ rag.Principal, w http.ResponseWriter, r *http.Request) error {
			_, _ = w.Write([]byte("seen:" + r.PostFormValue("_resend") + r.FormValue("_resend")))
			return nil
		})
		// POST /_test/echo answers the exact bytes of the form field body_json.
		page("POST /_test/echo", func(_ *handler, _ rag.Principal, w http.ResponseWriter, r *http.Request) error {
			_, _ = w.Write([]byte(r.PostFormValue("body_json")))
			return nil
		})
	})
}
