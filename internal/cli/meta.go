package cli

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/szymonrychu/any-rag/internal/rag"
)

// parseMeta turns "key=value" arguments into a map; the value may be empty
// or contain further "=".
func parseMeta(pairs []string) (map[string]string, error) {
	if len(pairs) == 0 {
		return nil, nil
	}
	m := make(map[string]string, len(pairs))
	for _, kv := range pairs {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return nil, usagef("%q: want key=value", kv)
		}
		m[k] = v
	}
	return m, nil
}

// metaLine renders a meta map as "label: k=v k=v" in key order ("" when empty).
func metaLine(label string, m map[string]string) string {
	if len(m) == 0 {
		return ""
	}
	parts := make([]string, 0, len(m))
	for _, k := range slices.Sorted(maps.Keys(m)) {
		parts = append(parts, k+"="+m[k])
	}
	return label + ": " + strings.Join(parts, " ") + "\n"
}

func newMetaCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "meta", Short: "Set, unset and find document meta (and internal meta)"}
	change := func(use, short string, minArgs int) *cobra.Command {
		return &cobra.Command{Use: use, Short: short, Args: func(_ *cobra.Command, args []string) error {
			if len(args) < minArgs {
				return usagef("want at least %d arguments, got %d", minArgs, len(args))
			}
			return nil
		}}
	}
	set := change("set <collection>/<path> key=value ...", "Set meta keys of a document (needs a write group)", 2)
	unset := change("unset <collection>/<path> key ...", "Remove meta keys of a document (needs a write group)", 2)
	apply := func(cmd *cobra.Command, args []string, unsetting bool) error {
		ref, err := splitRef(args[0])
		if err != nil {
			return err
		}
		internal, _ := cmd.Flags().GetBool("internal")
		c := rag.MetaChange{Ref: ref, Internal: internal}
		if unsetting {
			c.Unset = args[1:]
		} else if c.Set, err = parseMeta(args[1:]); err != nil {
			return err
		}
		if err := rag.ValidateMetaChange(c.Set, c.Unset); err != nil {
			return usagef("%v", err)
		}
		return serve(cmd, func(ctx context.Context, svc rag.Service, p rag.Principal) (result, error) {
			d, err := svc.SetMeta(ctx, p, c)
			if err != nil {
				return result{}, err
			}
			return line(d, "%s/%s\n%s%s", d.Collection, d.Path, metaLine("meta", d.Meta), metaLine("internal_meta", d.InternalMeta))
		})
	}
	set.RunE = func(cmd *cobra.Command, args []string) error { return apply(cmd, args, false) }
	unset.RunE = func(cmd *cobra.Command, args []string) error { return apply(cmd, args, true) }
	for _, c := range []*cobra.Command{set, unset} {
		c.Flags().Bool("internal", false, "change internal_meta (owned by an integration) instead of meta")
	}
	find := &cobra.Command{
		Use:   "find <key> [value]",
		Short: "List the readable documents holding a meta key, optionally with an exact value",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			internal, _ := cmd.Flags().GetBool("internal")
			limit, _ := cmd.Flags().GetInt("limit")
			cursor, _ := cmd.Flags().GetString("cursor")
			brief, _ := cmd.Flags().GetBool("brief")
			q := rag.MetaQuery{Key: args[0], Internal: internal, Cursor: cursor, Limit: limit, Brief: brief}
			if len(args) == 2 {
				q.Value = &args[1]
			}
			return serve(cmd, func(ctx context.Context, svc rag.Service, p rag.Principal) (result, error) {
				pg, err := svc.FindByMeta(ctx, p, q)
				if err != nil {
					return result{}, err
				}
				pg.Documents = nonNil(pg.Documents)
				var v any = pg
				if brief {
					v = pg.Brief()
				}
				return result{v, func(w io.Writer) error {
					for _, d := range pg.Documents {
						row := d.Collection + "/" + d.Path
						if brief {
							row += "\t" + d.Title() + "\t" + string(d.Status)
						}
						if _, err := fmt.Fprintln(w, row); err != nil {
							return err
						}
					}
					if pg.NextCursor != "" {
						_, err := fmt.Fprintf(w, "next cursor: %s\n", pg.NextCursor)
						return err
					}
					return nil
				}}, nil
			})
		},
	}
	find.Flags().Bool("internal", false, "look in internal_meta instead of meta")
	find.Flags().Int("limit", 0, "page size (0 for the default)")
	find.Flags().String("cursor", "", "next cursor of the previous page")
	find.Flags().Bool("brief", false, "only collection, path, title and status of each document")
	fields := &cobra.Command{
		Use:   "fields",
		Short: "List the internal_meta field definitions of the config or the remote instance",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return serve(cmd, func(ctx context.Context, svc rag.Service, p rag.Principal) (result, error) {
				fs, err := svc.MetaFields(ctx, p)
				if err != nil {
					return result{}, err
				}
				fs = nonNil(fs)
				return result{fs, func(w io.Writer) error {
					_, err := io.WriteString(w, rag.DescribeMetaFields(fs))
					return err
				}}, nil
			})
		},
	}
	cmd.AddCommand(set, unset, find, fields)
	return cmd
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
