package engine

import "github.com/szymonrychu/any-rag/internal/store"

// WithStoreWrapper lets a test intercept the engine's store calls.
func WithStoreWrapper(f func(store.Store) store.Store) Option {
	return func(o *options) { o.wrapStore = f }
}

// SetSyncPage sets how many feed entries one push or pull page carries for the test.
func SetSyncPage(t interface{ Cleanup(func()) }, n int) {
	old := syncPage
	syncPage = n
	t.Cleanup(func() { syncPage = old })
}
