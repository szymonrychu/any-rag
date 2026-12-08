package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/skills"
)

// renderSkills renders the enabled skills with the field definitions of svc,
// which a remote client takes from the server.
func renderSkills(ctx context.Context, cfg *config.Config, svc rag.Service, p rag.Principal) ([]skills.Skill, error) {
	fields, err := svc.MetaFields(ctx, p)
	if err != nil {
		return nil, err
	}
	return skills.Render(cfg.Skills, fields)
}

// instructions is the MCP instructions text: the rendered skills, or "" when
// skills.instructions is off or rendering fails (the failure is returned).
func instructions(ctx context.Context, cfg *config.Config, svc rag.Service, p rag.Principal) (string, error) {
	if !cfg.Skills.Instructions {
		return "", nil
	}
	ss, err := renderSkills(ctx, cfg, svc, p)
	if err != nil {
		return "", err
	}
	return skills.Instructions(ss), nil
}

// withConfigService is withService for an already loaded config.
func withConfigService(cmd *cobra.Command, cfg *config.Config, f func(ctx context.Context, svc rag.Service, p rag.Principal) error) (err error) {
	svc, p, closeFn, err := openWith(cmd, cfg)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, closeFn()) }()
	return f(cmd.Context(), svc, p)
}

func newSkillsCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "skills", Short: "Show and install the agent skills"}
	selected := func(ss []skills.Skill, names []string) ([]skills.Skill, error) {
		if len(names) == 0 {
			return ss, nil
		}
		var out []skills.Skill
		for _, n := range names {
			found := false
			for _, s := range ss {
				if s.Name == n {
					out, found = append(out, s), true
				}
			}
			if !found {
				return nil, usagef("no enabled skill named %q", n)
			}
		}
		return out, nil
	}
	show := &cobra.Command{
		Use:   "show [name...]",
		Short: "Print the rendered skills (all enabled ones without a name)",
		RunE: func(cmd *cobra.Command, names []string) error {
			cfg, err := loadConfig(cmd)
			if err != nil {
				return err
			}
			return withConfigService(cmd, cfg, func(ctx context.Context, svc rag.Service, p rag.Principal) error {
				ss, err := renderSkills(ctx, cfg, svc, p)
				if err != nil {
					return err
				}
				if ss, err = selected(ss, names); err != nil {
					return err
				}
				return printResult(cmd, ss, func(w io.Writer) error {
					var parts []string
					for _, s := range ss {
						parts = append(parts, skills.File(s))
					}
					_, err := io.WriteString(w, strings.Join(parts, "\n"))
					return err
				})
			})
		},
	}
	install := &cobra.Command{
		Use:   "install [name...]",
		Short: "Write the skills as <dir>/<name>/SKILL.md (default .claude/skills in the current directory)",
		Long: "Write each enabled skill (or the named ones) to <dir>/<name>/SKILL.md. The default dir is .claude/skills under the current directory; --user uses ~/.claude/skills; --dir picks any directory, for other harnesses.\n\n" +
			"A SKILL.md that install wrote earlier is overwritten; any other file is left unchanged and reported.",
		RunE: func(cmd *cobra.Command, names []string) error {
			user, _ := cmd.Flags().GetBool("user")
			dir, _ := cmd.Flags().GetString("dir")
			if user && dir != "" {
				return usagef("--user and --dir are mutually exclusive")
			}
			switch {
			case user:
				home, err := os.UserHomeDir()
				if err != nil {
					return err
				}
				dir = filepath.Join(home, ".claude", "skills")
			case dir == "":
				dir = filepath.Join(".claude", "skills")
			}
			cfg, err := loadConfig(cmd)
			if err != nil {
				return err
			}
			return withConfigService(cmd, cfg, func(ctx context.Context, svc rag.Service, p rag.Principal) error {
				ss, err := renderSkills(ctx, cfg, svc, p)
				if err != nil {
					return err
				}
				if ss, err = selected(ss, names); err != nil {
					return err
				}
				written, err := skills.Install(dir, ss)
				for _, w := range written {
					_, _ = fmt.Fprintln(cmd.OutOrStdout(), w)
				}
				return err
			})
		},
	}
	install.Flags().String("dir", "", "directory that receives <name>/SKILL.md")
	install.Flags().Bool("user", false, "install into ~/.claude/skills")
	cmd.AddCommand(show, install)
	return cmd
}
