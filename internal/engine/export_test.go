package engine

import (
	"context"
	"time"

	"github.com/szymonrychu/any-rag/internal/store"
)

// WithStoreWrapper lets a test intercept the engine's store calls.
func WithStoreWrapper(f func(store.Store) store.Store) Option {
	return func(o *options) { o.wrapStore = f }
}

// WithProbeSleep replaces the wait between probes of a failing embedder.
func WithProbeSleep(f func(context.Context, time.Duration) error) Option {
	return func(o *options) { o.sleep = f }
}
