package postgres

import "github.com/szymonrychu/any-rag/internal/rag"

// KNNQuery exposes the index query text of a space for the plan test.
func KNNQuery(space rag.SpaceID, dims int) string { return knnIndexQuery(space, dims) }

// LexicalQuery exposes the lexical query text for the plan test.
func LexicalQuery() string { return lexicalQuery(andTsquery) }

// ListChunksQuery exposes the query text of ListChunks for the plan test.
func ListChunksQuery() string { return listChunksQuery() }

// FinalizeQuery exposes the embed finalizer UPDATE text for the plan test.
func FinalizeQuery(scoped bool) string { return finalizeQuery(scoped) }
