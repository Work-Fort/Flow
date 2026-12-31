// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"time"

	"github.com/spf13/cobra"
	"github.com/tailscale/hujson"

	flowclient "github.com/Work-Fort/Flow/pkg/client"
)

// call sends one request to the daemon and pretty-prints the JSON reply.
type call func(c *cobra.Command, method, path string, query url.Values, body any) error

// remoteCommands returns the commands that manage the live daemon policy.
func remoteCommands() []*cobra.Command {
	opts := &flowclient.Options{}
	do := func(c *cobra.Command, method, path string, query url.Values, body any) error {
		opts.Resolve(c)
		client, err := opts.NewAPIClient(30 * time.Second)
		if err != nil {
			return err
		}
		if len(query) > 0 {
			path += "?" + query.Encode()
		}
		raw, err := client.DoJSON(c.Context(), method, path, body, nil)
		if err != nil {
			return err
		}
		return printJSON(c.OutOrStdout(), raw)
	}
	cmds := []*cobra.Command{
		newShowCmd(do), newEvalCmd(do), newImportCmd(do), newRevisionsCmd(do),
		newRollbackCmd(do), newGroupsCmd(do), newRulesCmd(do), newSetupGrantsCmd(opts),
	}
	// Flags go on the daemon commands only, so offline "check" stays clean.
	for _, c := range cmds {
		flowclient.RegisterPersistentFlags(c, opts)
	}
	return cmds
}

func printJSON(w io.Writer, raw []byte) error {
	var out bytes.Buffer
	if err := json.Indent(&out, bytes.TrimSpace(raw), "", "  "); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	out.WriteByte('\n')
	_, err := w.Write(out.Bytes())
	return err
}

// writeFlags are the options shared by commands that change the policy.
type writeFlags struct {
	comment  string
	expected int64
}

func (f *writeFlags) register(c *cobra.Command) {
	c.Flags().StringVar(&f.comment, "comment", "", "Comment recorded on the new revision")
	c.Flags().Int64Var(&f.expected, "expected-revision", 0, "Fail unless this is the latest revision")
}

func (f *writeFlags) query(c *cobra.Command) url.Values {
	q := url.Values{}
	if f.comment != "" {
		q.Set("comment", f.comment)
	}
	if c.Flags().Changed("expected-revision") {
		q.Set("expected_revision", strconv.FormatInt(f.expected, 10))
	}
	return q
}

func (f *writeFlags) body(c *cobra.Command, body map[string]any) map[string]any {
	if f.comment != "" {
		body["comment"] = f.comment
	}
	if c.Flags().Changed("expected-revision") {
		body["expected_revision"] = f.expected
	}
	return body
}

func newShowCmd(do call) *cobra.Command {
	return &cobra.Command{
		Use:   "show",
		Short: "Show the active daemon policy",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			return do(c, http.MethodGet, "/v1/policy", nil, nil)
		},
	}
}

func newEvalCmd(do call) *cobra.Command {
	var subject, username, project, instance, callerProject string
	var groups []string
	cmd := &cobra.Command{
		Use:   "eval <capability>",
		Short: "Dry-run an authorization check against the active policy",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			return do(c, http.MethodPost, "/v1/policy/check", nil, map[string]any{
				"capability": args[0], "subject": subject, "username": username,
				"groups": groups, "target_project": project, "target_instance": instance, "caller_project": callerProject,
			})
		},
	}
	cmd.Flags().StringVar(&subject, "subject", "", "Caller subject")
	cmd.Flags().StringVar(&username, "username", "", "Caller username")
	cmd.Flags().StringSliceVar(&groups, "group", nil, "Caller token group (repeatable)")
	cmd.Flags().StringVar(&project, "project", "", "Target project (ID or name)")
	cmd.Flags().StringVar(&instance, "instance", "", "Target workflow instance (ID or key); its project is the target")
	cmd.Flags().StringVar(&callerProject, "caller-project", "", "Caller's own project (ID or name)")
	return cmd
}

func newImportCmd(do call) *cobra.Command {
	var f writeFlags
	cmd := &cobra.Command{
		Use:   "import <policy-file>",
		Short: "Import a HuJSON policy into the daemon database",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			data, err := os.ReadFile(args[0])
			if err != nil {
				return fmt.Errorf("read policy file: %w", err)
			}
			std, err := hujson.Standardize(data)
			if err != nil {
				return fmt.Errorf("standardize hujson: %w", err)
			}
			return do(c, http.MethodPost, "/v1/policy/import", f.query(c), json.RawMessage(std))
		},
	}
	f.register(cmd)
	return cmd
}

func newRevisionsCmd(do call) *cobra.Command {
	var limit, offset int
	cmd := &cobra.Command{
		Use:   "revisions [revision]",
		Short: "List policy revisions, or show one",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if len(args) == 1 {
				return do(c, http.MethodGet, "/v1/policy/revisions/"+url.PathEscape(args[0]), nil, nil)
			}
			q := url.Values{"limit": {strconv.Itoa(limit)}, "offset": {strconv.Itoa(offset)}}
			return do(c, http.MethodGet, "/v1/policy/revisions", q, nil)
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 50, "Maximum revisions to list")
	cmd.Flags().IntVar(&offset, "offset", 0, "Revisions to skip")
	return cmd
}

func newRollbackCmd(do call) *cobra.Command {
	var f writeFlags
	cmd := &cobra.Command{
		Use:   "rollback <revision>",
		Short: "Re-commit an earlier revision as the newest one",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			rev, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return fmt.Errorf("invalid revision %q", args[0])
			}
			return do(c, http.MethodPost, "/v1/policy/rollback", nil, f.body(c, map[string]any{"revision": rev}))
		},
	}
	f.register(cmd)
	return cmd
}

func newGroupsCmd(do call) *cobra.Command {
	cmd := &cobra.Command{Use: "groups", Short: "Manage policy groups"}
	var add, remove writeFlags
	addCmd := &cobra.Command{
		Use:   "add-member <group> <principal>...",
		Short: "Add principals to a group, creating it if needed",
		Args:  cobra.MinimumNArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			return do(c, http.MethodPost, "/v1/policy/groups/"+url.PathEscape(args[0])+"/members", nil,
				add.body(c, map[string]any{"principals": args[1:]}))
		},
	}
	add.register(addCmd)
	removeCmd := &cobra.Command{
		Use:   "remove-member <group> <principal>",
		Short: "Remove a principal from a group",
		Args:  cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			path := "/v1/policy/groups/" + url.PathEscape(args[0]) + "/members/" + url.PathEscape(args[1])
			return do(c, http.MethodDelete, path, remove.query(c), nil)
		},
	}
	remove.register(removeCmd)
	cmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List groups and members",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			return do(c, http.MethodGet, "/v1/policy/groups", nil, nil)
		},
	}, addCmd, removeCmd)
	return cmd
}

// ruleFlags holds the editable fields of a rule.
type ruleFlags struct {
	id, project, description            string
	instances, principals, capabilities []string
}

func (r *ruleFlags) register(c *cobra.Command) {
	c.Flags().StringVar(&r.project, "project", "", "Project name or name pattern, project ID (exact), \"self\" or \"*\"")
	c.Flags().StringSliceVar(&r.instances, "instance", nil, "Limit the rule to this workflow instance of the project, by ID or key (repeatable; \"\" removes the limit)")
	c.Flags().StringSliceVar(&r.principals, "principal", nil, "Principal or group:<name> (repeatable)")
	c.Flags().StringSliceVar(&r.capabilities, "capability", nil, "Capability (repeatable)")
	c.Flags().StringVar(&r.description, "description", "", "Rule description")
}

// changed returns only the fields set on the command line.
func (r *ruleFlags) changed(c *cobra.Command) map[string]any {
	body := map[string]any{}
	if c.Flags().Changed("instance") {
		// Not null: that would leave the instances as they are.
		body["instances"] = append([]string{}, r.instances...)
	}
	for flag, field := range map[string]struct {
		key   string
		value any
	}{
		"project":     {"project", r.project},
		"principal":   {"principals", r.principals},
		"capability":  {"capabilities", r.capabilities},
		"description": {"description", r.description},
	} {
		if c.Flags().Changed(flag) {
			body[field.key] = field.value
		}
	}
	return body
}

func newRulesCmd(do call) *cobra.Command {
	cmd := &cobra.Command{Use: "rules", Short: "Manage Flow policy rules"}

	var addRule ruleFlags
	var addWrite, updateWrite, deleteWrite writeFlags
	addCmd := &cobra.Command{
		Use:   "add",
		Short: "Add a rule",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			body := addRule.changed(c)
			if addRule.id != "" {
				body["id"] = addRule.id
			}
			return do(c, http.MethodPost, "/v1/policy/rules", nil, addWrite.body(c, body))
		},
	}
	addRule.register(addCmd)
	addCmd.Flags().StringVar(&addRule.id, "id", "", "Rule ID (generated when omitted)")
	addWrite.register(addCmd)

	var updateRule ruleFlags
	updateCmd := &cobra.Command{
		Use:   "update <rule-id>",
		Short: "Change fields of a rule",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			return do(c, http.MethodPatch, "/v1/policy/rules/"+url.PathEscape(args[0]), nil,
				updateWrite.body(c, updateRule.changed(c)))
		},
	}
	updateRule.register(updateCmd)
	updateWrite.register(updateCmd)

	deleteCmd := &cobra.Command{
		Use:   "delete <rule-id>",
		Short: "Delete a rule",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			return do(c, http.MethodDelete, "/v1/policy/rules/"+url.PathEscape(args[0]), deleteWrite.query(c), nil)
		},
	}
	deleteWrite.register(deleteCmd)

	cmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List rules",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			return do(c, http.MethodGet, "/v1/policy/rules", nil, nil)
		},
	}, addCmd, updateCmd, deleteCmd)
	return cmd
}
