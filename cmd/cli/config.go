// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	flowconfig "github.com/Work-Fort/Flow/pkg/config"
)

// ExitCodeError makes the process exit with Code. An empty Msg prints
// nothing.
type ExitCodeError struct {
	Code int
	Msg  string
}

func (e *ExitCodeError) Error() string { return e.Msg }

// ExitCode returns the process exit code.
func (e *ExitCodeError) ExitCode() int { return e.Code }

func newConfigCmd() *cobra.Command {
	opts := &cliOptions{}
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Flow config as code: export the live configuration and plan changes (read-only)",
		Long: `Flow config as code (pkg/config).

Projects, vocabularies, workflow templates, instances and the policy are
declared in YAML or JSON files and identified by key. "export" writes the live
configuration in that form; "plan" compares files with the live configuration
and lists the creates, updates and deletes that would make it match. Both are
read-only: they never write to Flow.`,
	}
	opts.bindPersistentFlags(cmd)
	cmd.AddCommand(newConfigExportCmd(opts), newConfigPlanCmd(opts))
	return cmd
}

func policyMode(include, skip bool) (flowconfig.PolicyMode, error) {
	switch {
	case include && skip:
		return 0, errors.New("--include-policy and --skip-policy are mutually exclusive")
	case include:
		return flowconfig.PolicyInclude, nil
	case skip:
		return flowconfig.PolicySkip, nil
	}
	return flowconfig.PolicyAuto, nil
}

func newConfigExportCmd(opts *cliOptions) *cobra.Command {
	var (
		out, format         string
		includePol, skipPol bool
	)
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Write the live configuration as declarative YAML or JSON",
		Long: `Write the live configuration (projects, vocabularies, templates except
built-ins, instances and the policy) as a config file, with IDs resolved to
keys. The output loads back with "flow config plan", which then shows no
changes. By default the policy is left out, with a warning, if the caller may
not read it (policy:read); --include-policy makes that an error and
--skip-policy never reads it. --json is the same as --format json.`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			if opts.JSON && !c.Flags().Changed("format") {
				format = "json"
			}
			f, err := flowconfig.ParseFormat(format)
			if err != nil {
				return err
			}
			mode, err := policyMode(includePol, skipPol)
			if err != nil {
				return err
			}
			client, err := opts.apiClientTimeout(c, 60*time.Second)
			if err != nil {
				return err
			}
			res, err := flowconfig.Export(c.Context(), client, flowconfig.ExportOptions{Policy: mode})
			if err != nil {
				return err
			}
			for _, w := range res.Warnings {
				_, _ = fmt.Fprintln(c.ErrOrStderr(), "warning: "+w)
			}
			data, err := flowconfig.Marshal(res.Config, f)
			if err != nil {
				return err
			}
			if out == "" || out == "-" {
				_, err = c.OutOrStdout().Write(data)
				return err
			}
			if dir := filepath.Dir(out); dir != "" {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					return err
				}
			}
			return os.WriteFile(out, data, 0o644)
		},
	}
	cmd.Flags().StringVarP(&out, "out", "o", "", "Write to this file instead of stdout")
	cmd.Flags().StringVar(&format, "format", "yaml", "Output format: yaml or json")
	cmd.Flags().BoolVar(&includePol, "include-policy", false, "Fail if the policy can't be read instead of leaving it out")
	cmd.Flags().BoolVar(&skipPol, "skip-policy", false, "Don't read or export the policy")
	return cmd
}

func newConfigPlanCmd(opts *cliOptions) *cobra.Command {
	var (
		files            []string
		colorMode        string
		detailedExitCode bool
	)
	cmd := &cobra.Command{
		Use:   "plan -f <file-or-dir> [-f ...]",
		Short: "Show what would change to make the live configuration match config files",
		Long: `Load config files (YAML or JSON; directories are read recursively) and
compare them with the live configuration by key. Prints one line per object
to create (+), update (~) or delete (-), the field changes of updates, and a
summary; destructive actions (deletes, removed steps, transitions, hooks,
events, groups or rules) are marked. --json prints the plan as JSON.

The policy is compared only when the files declare it; reading it needs
policy:read. Read-only: nothing is written to Flow.

Exit status: 0 on success (with or without changes), 1 on errors. With
--detailed-exitcode: 0 when there are no changes, 2 when there are.`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			if len(files) == 0 {
				return errors.New("at least one -f/--file is required")
			}
			desired, err := flowconfig.Load(files...)
			if err != nil {
				return err
			}
			mode := flowconfig.PolicySkip
			if desired.Policy != nil {
				mode = flowconfig.PolicyInclude
			}
			client, err := opts.apiClientTimeout(c, 60*time.Second)
			if err != nil {
				return err
			}
			live, err := flowconfig.Export(c.Context(), client, flowconfig.ExportOptions{Policy: mode})
			if err != nil {
				return err
			}
			plan, err := flowconfig.Plan(desired, live.Config)
			if err != nil {
				return err
			}
			if opts.JSON {
				err = writeJSONValue(c.OutOrStdout(), plan)
			} else {
				color, cerr := useColor(colorMode, c.OutOrStdout())
				if cerr != nil {
					return cerr
				}
				err = plan.WriteText(c.OutOrStdout(), flowconfig.TextOptions{Color: color})
			}
			if err != nil {
				return err
			}
			if detailedExitCode && !plan.Empty() {
				return &ExitCodeError{Code: 2}
			}
			return nil
		},
	}
	cmd.Flags().StringArrayVarP(&files, "file", "f", nil, "Config file or directory (repeatable)")
	cmd.Flags().StringVar(&colorMode, "color", "auto", "Color the text output: auto, always or never")
	cmd.Flags().BoolVar(&detailedExitCode, "detailed-exitcode", false, "Exit 2 when the plan has changes, 0 when it has none")
	return cmd
}

func useColor(mode string, w io.Writer) (bool, error) {
	switch strings.ToLower(mode) {
	case "always":
		return true, nil
	case "never":
		return false, nil
	case "auto", "":
		if os.Getenv("NO_COLOR") != "" {
			return false, nil
		}
		f, ok := w.(*os.File)
		if !ok {
			return false, nil
		}
		info, err := f.Stat()
		return err == nil && info.Mode()&os.ModeCharDevice != 0, nil
	}
	return false, fmt.Errorf("--color must be auto, always or never, not %q", mode)
}
