// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"bufio"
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
		Short: "Flow config as code: export the live configuration, plan and apply changes",
		Long: `Flow config as code (pkg/config).

Projects, vocabularies, workflow templates, instances and the policy are
declared in YAML or JSON files and identified by key. "export" writes the live
configuration in that form; "plan" compares files with the live configuration
and lists the creates, updates and deletes that would make it match. Both are
read-only. "apply" carries the plan out and marks what it writes as deployed
from config files; hand edits of such objects need policy:operate.`,
	}
	opts.bindPersistentFlags(cmd)
	cmd.AddCommand(newConfigExportCmd(opts), newConfigPlanCmd(opts), newConfigApplyCmd(opts))
	return cmd
}

func printExportWarnings(c *cobra.Command, res *flowconfig.ExportResult) {
	for _, w := range res.Warnings {
		_, _ = fmt.Fprintln(c.ErrOrStderr(), "warning: "+w)
	}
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
		strict              bool
	)
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Write the live configuration as declarative YAML or JSON",
		Long: `Write the live configuration (projects, vocabularies, templates except
built-ins, instances and the policy) as a config file, with IDs resolved to
keys. The output loads back with "flow config plan", which then shows no
changes. By default the policy is left out, with a warning, if the caller may
not read it (policy:read); --include-policy makes that an error and
--skip-policy never reads it. --json is the same as --format json.

A reference that can't be resolved to a key (an instance of a project that is
gone or that you may not read, a template that refers to another template's
step) is written as its raw ID, with a warning, and listed under "unresolved"
in the output. An object that can't be read is left out, with a warning, and
listed under "skipped". The rest is written either way. "flow config plan"
neither changes an unresolved reference nor deletes a skipped object.

Exit status: 0, also with such warnings, or 1 on errors. With --strict: 1 when
anything was unresolved or skipped; the output is still written.`,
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
			printExportWarnings(c, res)
			data, err := flowconfig.Marshal(res.Config, f)
			if err != nil {
				return err
			}
			if out == "" || out == "-" {
				_, err = c.OutOrStdout().Write(data)
			} else {
				if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
					return err
				}
				err = os.WriteFile(out, data, 0o644)
			}
			if err != nil {
				return err
			}
			if strict && res.Incomplete() {
				return &ExitCodeError{Code: 1, Msg: fmt.Sprintf("the export is incomplete: %d unresolved reference(s), %d object(s) left out (see the warnings)",
					len(res.Config.Unresolved), len(res.Config.Skipped))}
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&out, "out", "o", "", "Write to this file instead of stdout")
	cmd.Flags().StringVar(&format, "format", "yaml", "Output format: yaml or json")
	cmd.Flags().BoolVar(&includePol, "include-policy", false, "Fail if the policy can't be read instead of leaving it out")
	cmd.Flags().BoolVar(&skipPol, "skip-policy", false, "Don't read or export the policy")
	cmd.Flags().BoolVar(&strict, "strict", false, "Exit 1 if a reference could not be resolved or an object was left out")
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

A declared object whose live state can't be read in full is listed as not
compared. Objects under "skipped" in the files are never deleted, and
references under "unresolved" are left as they are.

Exit status: 0 on success (with or without changes), 1 on errors or when a
declared object could not be compared. With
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
			printExportWarnings(c, live)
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
			if n := len(plan.NotCompared); n > 0 {
				return &ExitCodeError{Code: 1, Msg: fmt.Sprintf("the plan is incomplete: %d declared object(s) could not be compared", n)}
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

func newConfigApplyCmd(opts *cliOptions) *cobra.Command {
	var (
		files                       []string
		colorMode                   string
		allowDeletes, allowDestruct bool
		includePol, skipPol         bool
		yes                         bool
	)
	cmd := &cobra.Command{
		Use:   "apply -f <file-or-dir> [-f ...]",
		Short: "Make the live configuration match config files",
		Long: `Load config files, plan them against the live configuration (as "flow
config plan" does), print the plan and carry it out: creates and updates in
dependency order (vocabularies, templates, projects, instances, policy), then
deletes in reverse order. Apply stops at the first error and reports what it
applied.

Nothing is written unless the plan is confirmed: type "yes" at the prompt, or
pass --yes (--auto-approve) for scripts. --json needs --yes.

Refused before anything is written:
  - deletes, unless --allow-deletes (or --allow-destructive);
  - updates that remove steps, transitions, hooks, integration configs,
    vocabulary events, policy groups or rules, unless --allow-destructive;
  - removing a step that holds work items, or deleting an instance that has
    work items (never allowed);
  - changing an instance's template, project or team;
  - creates and updates that would write an unresolved ID;
  - declared objects whose live state can't be read in full.

Flow marks every object apply writes, and every declared object that already
matches, as deployed from config files. Writes need policy:operate; hand
edits of marked objects need it too, and show as drift in the next plan. The
policy is applied when the files declare it (--skip-policy leaves it alone)
and is replaced in one revision, which needs policy:super_admin if it changes
who is a super admin.

Exit status: 0 on success (also with nothing to change), 1 on errors or when
the plan is refused or not confirmed.`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			if len(files) == 0 {
				return errors.New("at least one -f/--file is required")
			}
			if includePol && skipPol {
				return errors.New("--include-policy and --skip-policy are mutually exclusive")
			}
			if opts.JSON && !yes {
				return errors.New("--json needs --yes: there is no prompt in JSON mode")
			}
			desired, err := flowconfig.Load(files...)
			if err != nil {
				return err
			}
			if skipPol {
				desired.Policy = nil
			}
			if includePol && desired.Policy == nil {
				return errors.New("--include-policy: the files declare no policy")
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
			printExportWarnings(c, live)
			plan, err := flowconfig.Plan(desired, live.Config)
			if err != nil {
				return err
			}
			out := c.OutOrStdout()
			color := false
			if !opts.JSON {
				if color, err = useColor(colorMode, out); err != nil {
					return err
				}
				if err := plan.WriteText(out, flowconfig.TextOptions{Color: color}); err != nil {
					return err
				}
			}
			if !plan.Empty() && !yes {
				_, _ = fmt.Fprint(out, "\nApply these changes? Only 'yes' is accepted: ")
				answer, _ := bufio.NewReader(c.InOrStdin()).ReadString('\n')
				if strings.TrimSpace(answer) != "yes" {
					return &ExitCodeError{Code: 1, Msg: "apply cancelled: nothing was changed"}
				}
			}
			res, applyErr := flowconfig.Apply(c.Context(), client, plan, flowconfig.ApplyOptions{
				AllowDeletes: allowDeletes, AllowDestructive: allowDestruct,
			})
			if opts.JSON {
				type jsonOut struct {
					Plan   *flowconfig.PlanResult  `json:"plan"`
					Result *flowconfig.ApplyResult `json:"result"`
					Error  string                  `json:"error,omitempty"`
				}
				o := jsonOut{Plan: plan, Result: res}
				if applyErr != nil {
					o.Error = applyErr.Error()
				}
				if err := writeJSONValue(out, o); err != nil {
					return err
				}
				if applyErr != nil {
					return &ExitCodeError{Code: 1}
				}
				return nil
			}
			writeApplyResult(out, res, color)
			if applyErr != nil {
				return applyErr
			}
			return nil
		},
	}
	cmd.Flags().StringArrayVarP(&files, "file", "f", nil, "Config file or directory (repeatable)")
	cmd.Flags().StringVar(&colorMode, "color", "auto", "Color the text output: auto, always or never")
	cmd.Flags().BoolVar(&allowDeletes, "allow-deletes", false, "Allow deleting objects the files no longer declare")
	cmd.Flags().BoolVar(&allowDestruct, "allow-destructive", false, "Allow deletes and updates that remove sub-objects (steps, transitions, hooks, events, groups, rules)")
	cmd.Flags().BoolVar(&includePol, "include-policy", false, "Fail unless the files declare the policy")
	cmd.Flags().BoolVar(&skipPol, "skip-policy", false, "Leave the policy alone even if the files declare it")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "Apply without asking for confirmation")
	cmd.Flags().BoolVar(&yes, "auto-approve", false, "Same as --yes")
	return cmd
}

func writeApplyResult(w io.Writer, res *flowconfig.ApplyResult, color bool) {
	if res == nil {
		return
	}
	paint := func(code, s string) string {
		if !color {
			return s
		}
		return "\x1b[" + code + "m" + s + "\x1b[0m"
	}
	if len(res.Applied) > 0 || res.Failed != nil {
		_, _ = fmt.Fprintln(w)
	}
	for _, a := range res.Applied {
		id := ""
		if a.ID != "" {
			id = " (" + a.ID + ")"
		}
		_, _ = fmt.Fprintf(w, "%s %s %s %q%s\n", paint("32", "applied:"), a.Op, a.Kind, a.Key, id)
	}
	if f := res.Failed; f != nil {
		_, _ = fmt.Fprintf(w, "%s %s %s %q: %s\n", paint("31", "failed:"), f.Op, f.Kind, f.Key, f.Error)
	}
	if res.Failed == nil {
		_, _ = fmt.Fprintf(w, "\nApply complete: %d applied, %d marked as deployed from config files.\n", len(res.Applied), len(res.Marked))
	} else {
		_, _ = fmt.Fprintf(w, "\nApply stopped: %d applied before the failure; the rest was not attempted.\n", len(res.Applied))
	}
}
