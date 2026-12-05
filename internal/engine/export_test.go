package engine

import "github.com/szymonrychu/any-rag/internal/store"

// WithStoreWrapper lets a test intercept the engine's store calls.
func WithStoreWrapper(f func(store.Store) store.Store) Option {
	return func(o *options) { o.wrapStore = f }
}
