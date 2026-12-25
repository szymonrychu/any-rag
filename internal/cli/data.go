package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/szymonrychu/any-rag/internal/rag"
)

// withService opens the service for one command run and closes it after.
func withService(cmd *cobra.Command, f func(ctx context.Context, svc rag.Service, p rag.Principal) error) (err error) {
	svc, p, closeFn, err := openService(cmd)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, closeFn()) }()
	return f(cmd.Context(), svc, p)
}

// result is what a data command produces: the value for -o json and its text
// rendering.
type result struct {
	v    any
	text func(w io.Writer) error
}

// line renders v as one formatted text line.
func line(v any, format string, a ...any) (result, error) {
	return result{v, func(w io.Writer) error { _, err := fmt.Fprintf(w, format, a...); return err }}, nil
}

// serve runs f against the service and prints its result in the chosen format.
func serve(cmd *cobra.Command, f func(ctx context.Context, svc rag.Service, p rag.Principal) (result, error)) error {
	return withService(cmd, func(ctx context.Context, svc rag.Service, p rag.Principal) error {
		r, err := f(ctx, svc, p)
		if err != nil {
			return err
		}
		return printResult(cmd, r.v, r.text)
	})
}

func usagef(format string, a ...any) error { return &UsageError{Err: fmt.Errorf(format, a...)} }

// splitRef parses "<collection>/<path>"; the path keeps any further slashes.
func splitRef(s string) (rag.DocRef, error) {
	c, p, ok := strings.Cut(s, "/")
	if !ok || c == "" || p == "" {
		return rag.DocRef{}, usagef("%q: want <collection>/<path>", s)
	}
	return rag.DocRef{Collection: c, Path: p}, nil
}

func newCollectionsCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "collections", Short: "List, create and delete collections"}
	create := &cobra.Command{
		Use:   "create <name>",
		Short: "Create a collection bound to a configured embedder",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			emb, _ := cmd.Flags().GetString("embedder")
			lang, _ := cmd.Flags().GetString("fts-language")
			if emb == "" {
				return usagef("--embedder is required")
			}
			return serve(cmd, func(ctx context.Context, svc rag.Service, p rag.Principal) (result, error) {
				c, err := svc.CreateCollection(ctx, p, rag.CollectionSpec{Name: args[0], Embedder: emb, FTSLanguage: lang})
				if err != nil {
					return result{}, err
				}
				return line(c, "created %s\n", c.Name)
			})
		},
	}
	create.Flags().String("embedder", "", "name of a configured embedder (required)")
	create.Flags().String("fts-language", "", "full-text search language (default simple)")
	cmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List collections",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return serve(cmd, func(ctx context.Context, svc rag.Service, p rag.Principal) (result, error) {
				cols, err := svc.ListCollections(ctx, p)
				if err != nil {
					return result{}, err
				}
				return result{cols, func(w io.Writer) error {
					for _, c := range cols {
						if _, err := fmt.Fprintf(w, "%s\t%s\n", c.Name, c.FTSLanguage); err != nil {
							return err
						}
					}
					return nil
				}}, nil
			})
		},
	}, create, &cobra.Command{
		Use:   "delete <name>",
		Short: "Delete a collection and its documents",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return serve(cmd, func(ctx context.Context, svc rag.Service, p rag.Principal) (result, error) {
				if err := svc.DeleteCollection(ctx, p, args[0]); err != nil {
					return result{}, err
				}
				return line(map[string]string{"deleted": args[0]}, "deleted %s\n", args[0])
			})
		},
	})
	return cmd
}

func newSearchCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "search <query>",
		Short: "Search chunks and print ranked hits with citations",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cols, _ := cmd.Flags().GetStringSlice("collection")
			k, _ := cmd.Flags().GetInt("k")
			methods, _ := cmd.Flags().GetStringSlice("methods")
			var ms []rag.SearchMethod
			for _, m := range methods {
				if !rag.SearchMethod(m).Valid() {
					return usagef("--methods: %q is not vector, lexical or graph", m)
				}
				ms = append(ms, rag.SearchMethod(m))
			}
			if strings.TrimSpace(strings.Join(args, " ")) == "" {
				return usagef("the search query is empty")
			}
			n, _ := cmd.Flags().GetInt("context")
			brief, _ := cmd.Flags().GetBool("brief")
			var note string
			req := rag.SearchRequest{Query: strings.Join(args, " "), Collections: cols, Limit: k, Methods: ms, Context: n, Brief: brief, Note: &note}
			return serve(cmd, func(ctx context.Context, svc rag.Service, p rag.Principal) (result, error) {
				hits, err := svc.Search(ctx, p, req)
				if err != nil {
					return result{}, err
				}
				if note != "" {
					if _, err := fmt.Fprintln(cmd.ErrOrStderr(), "note: "+note); err != nil {
						return result{}, err
					}
				}
				if brief {
					short := rag.BriefHits(hits)
					return result{short, func(w io.Writer) error {
						for _, h := range short {
							if _, err := fmt.Fprintf(w, "%.4f\t%s/%s\t%s\t%s\n", h.Score, h.Collection, h.Path,
								h.HeadingPath, strings.Join(strings.Fields(h.Snippet), " ")); err != nil {
								return err
							}
						}
						return nil
					}}, nil
				}
				return result{hits, func(w io.Writer) error {
					for _, h := range hits {
						if _, err := fmt.Fprintf(w, "%.4f\t%s/%s:%d-%d\t%s\n", h.Score, h.Collection, h.Path,
							h.Chunk.StartLine, h.Chunk.EndLine, strings.Join(strings.Fields(h.Snippet), " ")); err != nil {
							return err
						}
					}
					return nil
				}}, nil
			})
		},
	}
	cmd.Flags().StringSlice("collection", nil, "collection to search (repeatable; default all readable)")
	cmd.Flags().Int("k", 10, "maximum hits")
	cmd.Flags().StringSlice("methods", []string{"vector", "lexical", "graph"}, "ranked lists to fuse: vector, lexical, graph")
	cmd.Flags().Int("context", 0, "neighbouring chunks on each side of a hit, 0 to 3 (JSON output only)")
	cmd.Flags().Bool("brief", false, "only citation, score, heading and a short snippet of each hit")
	return cmd
}

func newGetCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "get <collection>/<path> | --chunk <id>",
		Short: "Show a document's metadata or one chunk",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			chunk, _ := cmd.Flags().GetString("chunk")
			if (chunk == "") == (len(args) == 0) {
				return usagef("give either <collection>/<path> or --chunk <id>")
			}
			if chunk != "" {
				return serve(cmd, func(ctx context.Context, svc rag.Service, p rag.Principal) (result, error) {
					c, err := svc.GetChunk(ctx, p, rag.ChunkID(chunk))
					if err != nil {
						return result{}, err
					}
					return line(c, "%s\nlines %d-%d\n\n%s\n", c.HeadingPath, c.StartLine, c.EndLine, c.Text)
				})
			}
			ref, err := splitRef(args[0])
			if err != nil {
				return err
			}
			return serve(cmd, func(ctx context.Context, svc rag.Service, p rag.Principal) (result, error) {
				content, _ := cmd.Flags().GetBool("content")
				d, err := svc.GetDocument(ctx, p, ref, rag.GetOptions{Content: content})
				if err != nil {
					return result{}, err
				}
				const stamp = "2006-01-02T15:04:05Z07:00"
				body := ""
				if d.Content != "" {
					body = "\n" + d.Content
				}
				return line(d, "%s/%s\nstatus: %s\nversion: %d\nsize: %d\nhash: %s\nupdated: %s\n%s%s%s%s",
					d.Collection, d.Path, statusOf(d), d.Version, d.SizeBytes, d.ContentHash, d.UpdatedAt.Format(stamp), deletedLine(d, stamp),
					metaLine("meta", d.Meta), metaLine("internal_meta", d.InternalMeta), body)
			})
		},
	}
	cmd.Flags().String("chunk", "", "chunk id to show instead of a document")
	cmd.Flags().Bool("content", false, "also print the document's markdown after the metadata")
	return cmd
}

func newDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "delete <collection>/<path>",
		Short: "Delete a document",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ref, err := splitRef(args[0])
			if err != nil {
				return err
			}
			return serve(cmd, func(ctx context.Context, svc rag.Service, p rag.Principal) (result, error) {
				if err := svc.DeleteDocument(ctx, p, ref); err != nil {
					return result{}, err
				}
				return line(ref, "deleted %s/%s\n", ref.Collection, ref.Path)
			})
		},
	}
}

// jobStatusNames lists the valid --status values, derived from rag.JobStatuses.
func jobStatusNames() string {
	names := make([]string, len(rag.JobStatuses))
	for i, s := range rag.JobStatuses {
		names[i] = string(s)
	}
	return strings.Join(names, ", ")
}

func newJobsCmd() *cobra.Command {
	list := &cobra.Command{
		Use:   "list",
		Short: "List queue jobs",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			status, _ := cmd.Flags().GetString("status")
			kind, _ := cmd.Flags().GetString("kind")
			limit, _ := cmd.Flags().GetInt("limit")
			if status != "" && !rag.JobStatus(status).Valid() {
				return usagef("--status: %q is not one of %s", status, jobStatusNames())
			}
			return serve(cmd, func(ctx context.Context, svc rag.Service, p rag.Principal) (result, error) {
				jobs, err := svc.ListJobs(ctx, p, rag.JobFilter{Status: rag.JobStatus(status), Kind: rag.JobKind(kind), Limit: limit})
				if err != nil {
					return result{}, err
				}
				return result{jobs, func(w io.Writer) error {
					for _, j := range jobs {
						if err := printJob(w, j); err != nil {
							return err
						}
					}
					return nil
				}}, nil
			})
		},
	}
	list.Flags().String("status", "", "only jobs in this status ("+jobStatusNames()+")")
	list.Flags().String("kind", "", "only jobs of this kind")
	list.Flags().Int("limit", 0, "maximum jobs (0 for the default)")
	cmd := &cobra.Command{Use: "jobs", Short: "Inspect queue jobs"}
	cmd.AddCommand(list, &cobra.Command{
		Use:   "get <id>",
		Short: "Show one job",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return serve(cmd, func(ctx context.Context, svc rag.Service, p rag.Principal) (result, error) {
				j, err := svc.Job(ctx, p, rag.JobID(args[0]))
				if err != nil {
					return result{}, err
				}
				return result{j, func(w io.Writer) error { return printJob(w, j) }}, nil
			})
		},
	})
	return cmd
}

func printJob(w io.Writer, j rag.Job) error {
	_, err := fmt.Fprintf(w, "%s\t%s\t%s\tattempts=%d\t%s\n", j.ID, j.Kind, j.Status, j.Attempts, j.LastError)
	return err
}

// statusOf is the status line of a document: a tombstone reads "deleted".
func statusOf(d rag.Document) string {
	if d.Deleted {
		return "deleted"
	}
	return string(d.Status)
}

// deletedLine is the extra line of a tombstone; a tombstone's update time is
// the deletion time.
func deletedLine(d rag.Document, stamp string) string {
	if !d.Deleted {
		return ""
	}
	return "deleted_at: " + d.UpdatedAt.Format(stamp) + "\n"
}
