package postgres

import "github.com/szymonrychu/any-rag/internal/rag"

// KNNQuery exposes the index query text of a space for the plan test.
func KNNQuery(space rag.SpaceID, dims int) string { return knnIndexQuery(space, dims) }
