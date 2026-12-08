package cli

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/szymonrychu/any-rag/internal/rag"
)

func newIngestCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "ingest <path|glob|-> ...",
		Short: "Ingest markdown files, directories or globs; \"-\" reads one document from stdin",
		Long: `Ingest markdown into a collection. A directory is walked for .md and .markdown
files and documents are named by their path below it; a file is named by its
base name; a glob is expanded here (so quoting it works on every OS) and
documents are named by their path below the glob's fixed directory prefix.
"-" reads stdin as the document named by --path.

Ingest only adds and updates documents. Removing a file and re-running ingest
leaves its document in the database; remove it with "any-rag delete".`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			col, _ := cmd.Flags().GetString("collection")
			wait, _ := cmd.Flags().GetBool("wait")
			stdinPath, _ := cmd.Flags().GetString("path")
			if col == "" {
				return usagef("--collection is required")
			}
			links, err := linkFlags(cmd)
			if err != nil {
				return err
			}
			meta, internalMeta, err := metaFlags(cmd)
			if err != nil {
				return err
			}
			files, err := collectFiles(args, stdinPath, cmd.InOrStdin())
			if err != nil {
				return err
			}
			for i := range files {
				files[i].Links = links
				files[i].Meta, files[i].InternalMeta = meta, internalMeta
			}
			if len(files) == 0 {
				return usagef("no markdown files match %s", strings.Join(args, " "))
			}
			return serve(cmd, func(ctx context.Context, svc rag.Service, p rag.Principal) (result, error) {
				res, err := svc.Ingest(ctx, p, rag.IngestRequest{Collection: col, Files: files, Wait: wait, WarnMissing: true})
				if err != nil {
					return result{}, err
				}
				for _, w := range res.Warnings {
					_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s\n", w)
				}
				out := struct {
					Files     int         `json:"files"`
					JobIDs    []rag.JobID `json:"job_ids"`
					Unchanged []string    `json:"unchanged,omitempty"`
					Warnings  []string    `json:"warnings,omitempty"`
				}{len(files), res.JobIDs, res.Unchanged, res.Warnings}
				return result{out, func(w io.Writer) error {
					if _, err := fmt.Fprintf(w, "ingested %d files into %s, %d jobs\n", len(files), col, len(res.JobIDs)); err != nil {
						return err
					}
					for _, u := range res.Unchanged {
						if _, err := fmt.Fprintf(w, "unchanged %s\n", u); err != nil {
							return err
						}
					}
					return nil
				}}, nil
			})
		},
	}
	cmd.Flags().String("collection", "", "target collection (required)")
	cmd.Flags().Bool("wait", true, "wait until the documents are embedded (--wait=false only queues them)")
	cmd.Flags().StringArray("link", nil, "link every ingested document to this existing <collection>/<path> (repeatable)")
	cmd.Flags().String("relation", "", "relation of the --link links: "+relationHelp)
	cmd.Flags().StringArray("meta", nil, "set meta key=value on every ingested document (repeatable)")
	cmd.Flags().StringArray("internal-meta", nil, "set internal_meta key=value on every ingested document (repeatable)")
	cmd.Flags().String("path", "stdin.md", "document path used for stdin (-)")
	return cmd
}

// collectFiles expands every argument into ingest files, de-duplicated by
// document path (the first one wins), in a stable order.
func collectFiles(args []string, stdinPath string, stdin io.Reader) ([]rag.IngestFile, error) {
	var files []rag.IngestFile
	seen := map[string]bool{}
	add := func(path string, content []byte) {
		if !seen[path] {
			seen[path] = true
			files = append(files, rag.IngestFile{Path: path, Content: content})
		}
	}
	for _, a := range args {
		if a == "-" {
			b, err := io.ReadAll(stdin)
			if err != nil {
				return nil, err
			}
			add(stdinPath, b)
			continue
		}
		roots, base, err := expand(a)
		if err != nil {
			return nil, err
		}
		for _, r := range roots {
			if err := readTree(r, base, add); err != nil {
				return nil, err
			}
		}
	}
	return files, nil
}

// expand resolves one argument to existing paths and the directory document
// paths are relative to ("" means the base name of each file).
func expand(arg string) (paths []string, base string, err error) {
	if fi, err := os.Stat(arg); err == nil {
		if fi.IsDir() {
			return []string{arg}, arg, nil
		}
		return []string{arg}, "", nil
	}
	if !strings.ContainsAny(arg, "*?[") {
		return nil, "", usagef("%s: no such file or directory", arg)
	}
	paths, err = filepath.Glob(arg)
	if err != nil {
		return nil, "", usagef("%s: %v", arg, err)
	}
	sort.Strings(paths)
	// The fixed prefix: the directory part before the first wildcard.
	prefix := arg[:strings.IndexAny(arg, "*?[")]
	seps := "/"
	if filepath.Separator != '/' {
		seps += string(filepath.Separator)
	}
	if i := strings.LastIndexAny(prefix, seps); i >= 0 {
		return paths, prefix[:i+1], nil
	}
	return paths, "", nil
}

func readTree(root, base string, add func(string, []byte)) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		// Files named directly are taken as they are; files found by walking a
		// directory only when they look like markdown.
		if p != root {
			if ext := strings.ToLower(filepath.Ext(p)); ext != ".md" && ext != ".markdown" {
				return nil
			}
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		name := filepath.Base(p)
		if base != "" {
			rel, err := filepath.Rel(base, p)
			if err != nil {
				return err
			}
			name = rel
		}
		add(filepath.ToSlash(name), b)
		return nil
	})
}

// linkFlags builds the ingest links of --link and --relation.
func linkFlags(cmd *cobra.Command) ([]rag.Link, error) {
	targets, _ := cmd.Flags().GetStringArray("link")
	rel, err := relationFlag(cmd)
	if err != nil {
		return nil, err
	}
	var links []rag.Link
	for _, t := range targets {
		to, err := splitRef(t)
		if err != nil {
			return nil, err
		}
		links = append(links, rag.Link{To: to, Relation: rel})
	}
	return links, nil
}

// metaFlags reads --meta and --internal-meta and validates them.
func metaFlags(cmd *cobra.Command) (meta, internal map[string]string, err error) {
	if meta, err = metaFlag(cmd, "meta"); err != nil {
		return nil, nil, err
	}
	if internal, err = metaFlag(cmd, "internal-meta"); err != nil {
		return nil, nil, err
	}
	return meta, internal, nil
}

// metaFlag parses and validates one repeatable key=value flag.
func metaFlag(cmd *cobra.Command, name string) (map[string]string, error) {
	pairs, _ := cmd.Flags().GetStringArray(name)
	m, err := parseMeta(pairs)
	if err != nil {
		return nil, err
	}
	if err := rag.ValidateMetaSet(m); err != nil {
		return nil, usagef("--%s: %v", name, err)
	}
	return m, nil
}
