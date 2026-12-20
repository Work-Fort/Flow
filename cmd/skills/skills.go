// SPDX-License-Identifier: Apache-2.0
package skills

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v3"
)

//go:embed embedded/*/SKILL.md
var embeddedFS embed.FS

// SkillSummary describes an embedded skill extracted from its SKILL.md frontmatter.
type SkillSummary struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	raw         string
}

type skillFrontmatter struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
}

// NewCmd returns the `flow skills` cobra command tree.
func NewCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "skills",
		Short: "List and display embedded Flow usage skills",
		Long: "Embedded skills document Flow CLI workflows, zero-trust access ticketing,\n" +
			"dual-forge Combine <-> GitHub SDLC pipelines, and Nexus job runs.",
		Example: "  flow skills list\n  flow skills show flow-cli\n  flow skills show flow-nexus-jobs",
	}

	var jsonOut bool
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List available embedded skills",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			skills, err := loadSkills()
			if err != nil {
				return err
			}
			if jsonOut {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(skills)
			}
			for _, s := range skills {
				fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\n", s.Name, s.Description)
			}
			return nil
		},
	}
	listCmd.Flags().BoolVar(&jsonOut, "json", false, "Emit JSON output")

	showCmd := &cobra.Command{
		Use:   "show <name>",
		Short: "Print a skill's full Markdown instructions",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			skills, err := loadSkills()
			if err != nil {
				return err
			}
			want := strings.TrimSpace(args[0])
			var names []string
			for _, s := range skills {
				names = append(names, s.Name)
				if s.Name == want {
					_, err := fmt.Fprint(cmd.OutOrStdout(), s.raw)
					return err
				}
			}
			return fmt.Errorf("unknown skill %q (available: %s)", want, strings.Join(names, ", "))
		},
	}

	cmd.AddCommand(listCmd, showCmd)
	return cmd
}

func loadSkills() ([]SkillSummary, error) {
	matches, err := fs.Glob(embeddedFS, "embedded/*/SKILL.md")
	if err != nil {
		return nil, fmt.Errorf("glob embedded skills: %w", err)
	}
	skills := make([]SkillSummary, 0, len(matches))
	for _, p := range matches {
		data, err := embeddedFS.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("read embedded skill %s: %w", p, err)
		}
		raw := string(data)
		fm, err := parseFrontmatter(raw)
		if err != nil {
			return nil, fmt.Errorf("parse frontmatter in %s: %w", p, err)
		}
		name := strings.TrimSpace(fm.Name)
		if name == "" {
			name = filepath.Base(filepath.Dir(p))
		}
		skills = append(skills, SkillSummary{
			Name:        name,
			Description: strings.TrimSpace(fm.Description),
			raw:         raw,
		})
	}
	sort.Slice(skills, func(i, j int) bool {
		return skills[i].Name < skills[j].Name
	})
	return skills, nil
}

func parseFrontmatter(raw string) (*skillFrontmatter, error) {
	trimmed := strings.TrimPrefix(raw, "\xef\xbb\xbf")
	lines := strings.SplitAfter(trimmed, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return nil, errors.New("missing opening YAML frontmatter delimiter ---")
	}
	var body strings.Builder
	closed := false
	for _, line := range lines[1:] {
		if strings.TrimSpace(line) == "---" {
			closed = true
			break
		}
		body.WriteString(line)
	}
	if !closed {
		return nil, errors.New("missing closing YAML frontmatter delimiter ---")
	}
	var fm skillFrontmatter
	if err := yaml.Unmarshal([]byte(body.String()), &fm); err != nil {
		return nil, err
	}
	return &fm, nil
}
