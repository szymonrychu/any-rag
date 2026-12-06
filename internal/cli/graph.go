package cli

import (
	"context"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/szymonrychu/any-rag/internal/rag"
)

const relationHelp = "relates_to (default), builds_on, derived_from, contradicts, supersedes or see_also"

// relationFlag reads --relation and rejects an unknown one as a usage error.
func relationFlag(cmd *cobra.Command) (rag.Relation, error) {
	s, _ := cmd.Flags().GetString("relation")
	if r := rag.Relation(s); r != "" && !r.Valid() {
		return "", usagef("--relation: %q is not %s", s, relationHelp)
	}
	return rag.Relation(s), nil
}

func linkLine(l rag.Link) string {
	return fmt.Sprintf("%s/%s -[%s]-> %s/%s\t%s\n", l.From.Collection, l.From.Path, l.Relation, l.To.Collection, l.To.Path, l.Origin)
}

func newLinkCmds() []*cobra.Command {
	pair := func(use, short string, run func(ctx context.Context, svc rag.Service, p rag.Principal, from, to rag.DocRef, rel rag.Relation) (result, error)) *cobra.Command {
		cmd := &cobra.Command{
			Use:   use + " <collection>/<path> <collection>/<path>",
			Short: short,
			Args:  cobra.ExactArgs(2),
			RunE: func(cmd *cobra.Command, args []string) error {
				from, err := splitRef(args[0])
				if err != nil {
					return err
				}
				to, err := splitRef(args[1])
				if err != nil {
					return err
				}
				rel, err := relationFlag(cmd)
				if err != nil {
					return err
				}
				return serve(cmd, func(ctx context.Context, svc rag.Service, p rag.Principal) (result, error) {
					return run(ctx, svc, p, from, to, rel)
				})
			},
		}
		cmd.Flags().String("relation", "", "relation: "+relationHelp)
		return cmd
	}
	link := pair("link", "Link the first document to the second, which must exist", func(ctx context.Context, svc rag.Service, p rag.Principal, from, to rag.DocRef, rel rag.Relation) (result, error) {
		l := rag.Link{From: from, To: to, Relation: rel}
		if err := svc.Link(ctx, p, l); err != nil {
			return result{}, err
		}
		if l.Relation == "" {
			l.Relation = rag.RelationRelatesTo
		}
		return line(l, "linked %s", linkLine(l))
	})
	unlink := pair("unlink", "Remove the links from the first document to the second (all relations unless --relation)", func(ctx context.Context, svc rag.Service, p rag.Principal, from, to rag.DocRef, rel rag.Relation) (result, error) {
		n, err := svc.Unlink(ctx, p, from, to, rel)
		if err != nil {
			return result{}, err
		}
		return line(map[string]int{"removed": n}, "removed %d links\n", n)
	})
	links := &cobra.Command{
		Use:   "links <collection>/<path>",
		Short: "List the readable links of a document, both directions",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ref, err := splitRef(args[0])
			if err != nil {
				return err
			}
			return serve(cmd, func(ctx context.Context, svc rag.Service, p rag.Principal) (result, error) {
				ls, err := svc.Links(ctx, p, ref)
				if err != nil {
					return result{}, err
				}
				return result{ls, func(w io.Writer) error { return writeLinks(w, ls) }}, nil
			})
		},
	}
	graph := &cobra.Command{
		Use:   "graph",
		Short: "Show the most linked documents and the links among them",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cols, _ := cmd.Flags().GetStringSlice("collection")
			limit, _ := cmd.Flags().GetInt("limit")
			return serve(cmd, func(ctx context.Context, svc rag.Service, p rag.Principal) (result, error) {
				g, err := svc.Graph(ctx, p, rag.GraphRequest{Collections: cols, Limit: limit})
				if err != nil {
					return result{}, err
				}
				return result{g, func(w io.Writer) error {
					for _, n := range g.Nodes {
						if _, err := fmt.Fprintf(w, "%d\t%s/%s\n", n.Degree, n.Collection, n.Path); err != nil {
							return err
						}
					}
					return writeLinks(w, g.Edges)
				}}, nil
			})
		},
	}
	graph.Flags().StringSlice("collection", nil, "collection to include (repeatable; default all readable)")
	graph.Flags().Int("limit", 50, "maximum documents, at most 200")
	return []*cobra.Command{link, unlink, links, graph}
}

func writeLinks(w io.Writer, ls []rag.Link) error {
	for _, l := range ls {
		if _, err := io.WriteString(w, linkLine(l)); err != nil {
			return err
		}
	}
	return nil
}
