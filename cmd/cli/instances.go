// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Flow/internal/domain"
)

type instanceItem struct {
	ID                 string                `json:"id"`
	Key                string                `json:"key"`
	TemplateID         string                `json:"template_id"`
	TemplateVersion    int                   `json:"template_version"`
	TeamID             string                `json:"team_id"`
	Lead               string                `json:"lead,omitempty"`
	ProjectID          string                `json:"project_id,omitempty"`
	Name               string                `json:"name"`
	Status             string                `json:"status"`
	IntegrationConfigs []integrationConfigVM `json:"integration_configs,omitempty"`
	CreatedAt          time.Time             `json:"created_at"`
	UpdatedAt          time.Time             `json:"updated_at"`
	MaxWIP             int                   `json:"max_wip,omitempty"`
	Protected          bool                  `json:"protected,omitempty"`
	TagCounts          []domain.TagCount     `json:"tag_counts,omitempty"`
	Warnings           []string              `json:"warnings,omitempty"`
}

type integrationConfigVM struct {
	ID          string          `json:"id,omitempty"`
	InstanceID  string          `json:"instance_id,omitempty"`
	AdapterType string          `json:"adapter_type"`
	Config      json.RawMessage `json:"config"`
}

func newInstancesCmd() *cobra.Command {
	opts := &cliOptions{}
	cmd := &cobra.Command{
		Use:   "instances",
		Short: "Manage Flow workflow instances",
	}
	opts.bindPersistentFlags(cmd)
	cmd.AddCommand(
		newInstancesListCmd(opts),
		newInstancesGetCmd(opts),
		newInstancesCreateCmd(opts),
		newInstancesUpdateCmd(opts),
		newInstancesRuleRunsCmd(opts),
	)
	return cmd
}

func newInstancesListCmd(opts *cliOptions) *cobra.Command {
	var teamID string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List workflow instances",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			path := "/v1/instances"
			if teamID != "" {
				q := url.Values{}
				q.Set("team_id", teamID)
				path += "?" + q.Encode()
			}
			var items []instanceItem
			raw, err := client.DoJSON(c.Context(), http.MethodGet, path, nil, &items)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintln(tw, "ID\tKEY\tNAME\tTEMPLATE\tTEAM\tPROJECT\tSTATUS")
			for _, inst := range items {
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
					inst.ID, inst.Key, inst.Name, inst.TemplateID, inst.TeamID, inst.ProjectID, inst.Status)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&teamID, "team", "", "Filter by team ID")
	return cmd
}

func newInstancesGetCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "get <instance-id-or-key>",
		Short: "Show workflow instance details",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var inst instanceItem
			raw, err := client.DoJSON(c.Context(), http.MethodGet, "/v1/instances/"+url.PathEscape(args[0]), nil, &inst)
			if err != nil {
				return err
			}
			printWarnings(c, inst.Warnings)
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintf(tw, "ID\t%s\nKEY\t%s\nNAME\t%s\nTEMPLATE\t%s\nTEAM\t%s\nLEAD\t%s\nPROJECT\t%s\nSTATUS\t%s\nCONFIGS\t%d\n",
				inst.ID, inst.Key, inst.Name, inst.TemplateID, inst.TeamID, inst.Lead, inst.ProjectID, inst.Status, len(inst.IntegrationConfigs))
			if inst.MaxWIP > 0 {
				_, _ = fmt.Fprintf(tw, "MAX_WIP\t%d\n", inst.MaxWIP)
			}
			if inst.Protected {
				_, _ = fmt.Fprintln(tw, "PROTECTED\ttrue")
			}
			if len(inst.TagCounts) > 0 {
				tags := make([]string, len(inst.TagCounts))
				for i, t := range inst.TagCounts {
					tags[i] = fmt.Sprintf("%s (%d)", t.Tag, t.Count)
				}
				_, _ = fmt.Fprintf(tw, "TAGS\t%s\n", strings.Join(tags, ", "))
			}
			return tw.Flush()
		},
	}
}

// The examples in the help of instances create and update. They are checked
// by TestInstancesHelpExamples.
const (
	instanceConfigsExample = `[{"adapter_type":"chat","config":{"channel":"builds"}},
    {"adapter_type":"nexus","config":{"owner":"app-team","job":{"build":{
      "profile":"go-release","repo":"app","ref":"{{field.ref}}"}}}}]`
	instanceRulesExample = `[{"key":"auto-start","on":"item.created",
    "do":[{"transition":{"item":"source","transition":"start"}}]}]`
)

const instanceSkillsHint = `To run Nexus jobs (builds, renders) with an instance, see
"flow skills show flow-nexus-jobs"; for rules, "flow skills show flow-cli".`

// addRulesFlags registers --rules / --rules-file on cmd.
func addRulesFlags(cmd *cobra.Command, inline, file *string, usage string) {
	cmd.Flags().StringVar(inline, "rules", "", usage)
	cmd.Flags().StringVar(file, "rules-file", "", "Read the rules JSON array from file (or - for stdin)")
}

// readRules reads --rules / --rules-file. set is false when neither flag was
// given. The rules are passed through verbatim; the server validates them.
func readRules(c *cobra.Command, inline, file string) ([]json.RawMessage, bool, error) {
	raw, set, err := readJSONInput(inline, file, c.Flags().Changed("rules"), c.Flags().Changed("rules-file"), c.InOrStdin())
	if err != nil {
		return nil, false, fmt.Errorf("rules: %w", err)
	}
	if !set {
		return nil, false, nil
	}
	var rules []json.RawMessage
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &rules); err != nil {
			return nil, false, fmt.Errorf("parse rules JSON array: %w", err)
		}
	}
	if rules == nil {
		return nil, false, errors.New("rules: empty value (use [] for no rules)")
	}
	return rules, true, nil
}

// oneStdin refuses more than one "-" among the named file flags: stdin can
// only be read once.
func oneStdin(c *cobra.Command, flags ...string) error {
	first := ""
	for _, name := range flags {
		f := c.Flags().Lookup(name)
		if f == nil || !f.Changed || strings.TrimSpace(f.Value.String()) != "-" {
			continue
		}
		if first != "" {
			return fmt.Errorf("--%s and --%s cannot both read stdin", first, name)
		}
		first = name
	}
	return nil
}

// addProtectedFlag registers --protected on cmd.
func addProtectedFlag(cmd *cobra.Command, protected *bool) {
	cmd.Flags().BoolVar(protected, "protected", false, "Let only policy:operate change it (setting or clearing this needs that too)")
}

func newInstancesCreateCmd(opts *cliOptions) *cobra.Command {
	var templateID, teamID, lead, projectID, name, key, cfgInline, cfgFile, uiInline, uiFile, rulesInline, rulesFile, workerTimeout string
	var maxWIP int
	var protected bool
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a workflow instance",
		Long: `Create a workflow instance.

--configs takes a JSON array of integration configs, each with an adapter_type
(such as chat, nexus, runtime, combine or github) and its config object.
--rules takes a JSON array of instance rules: when a trigger happens, Flow runs
the rule's actions.

` + instanceSkillsHint,
		Example: `  flow instances create --template nexus-build --team <team-id> --name app-builds \
    --configs '` + instanceConfigsExample + `' \
    --rules '` + instanceRulesExample + `'

  flow instances create --template nexus-build --team <team-id> --name app-builds \
    --configs-file configs.json --rules-file rules.json`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			if err := oneStdin(c, "configs-file", "rules-file", "ui-config-file"); err != nil {
				return err
			}
			payload := map[string]any{
				"template_id": templateID,
				"team_id":     teamID,
				"name":        name,
			}
			if lead != "" {
				payload["lead"] = lead
			}
			if projectID != "" {
				payload["project_id"] = projectID
			}
			if key != "" {
				payload["key"] = key
			}
			if c.Flags().Changed("max-wip") {
				payload["max_wip"] = maxWIP
			}
			if c.Flags().Changed("protected") {
				payload["protected"] = protected
			}
			cfgsRaw, set, err := readJSONInput(cfgInline, cfgFile, c.Flags().Changed("configs"), c.Flags().Changed("configs-file"), c.InOrStdin())
			if err != nil {
				return err
			}
			var cfgs []integrationConfigVM
			if set && len(cfgsRaw) > 0 {
				if err := json.Unmarshal(cfgsRaw, &cfgs); err != nil {
					return fmt.Errorf("parse configs JSON array: %w", err)
				}
				payload["integration_configs"] = cfgs
			}
			if c.Flags().Changed("worker-timeout") {
				if cfgs, err = withWorkerTimeout(cfgs, workerTimeout); err != nil {
					return err
				}
				payload["integration_configs"] = cfgs
			}
			rules, rulesSet, err := readRules(c, rulesInline, rulesFile)
			if err != nil {
				return err
			}
			if rulesSet {
				payload["rules"] = rules
			}
			uiCfg, uiSet, err := readUIConfig(c, uiInline, uiFile)
			if err != nil {
				return err
			}
			if uiSet {
				payload["ui_config"] = uiCfg
			}
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var inst instanceItem
			raw, err := client.DoJSON(c.Context(), http.MethodPost, "/v1/instances", payload, &inst)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "created %s (%s)\n", inst.ID, inst.Name)
			return err
		},
	}
	cmd.Flags().StringVar(&templateID, "template", "", "Template ID or key (required)")
	cmd.Flags().StringVar(&teamID, "team", "", "Team ID (required)")
	cmd.Flags().StringVar(&lead, "lead", "", "Hive agent ID of the agent to wake when an item enters a gate or review step")
	cmd.Flags().StringVar(&projectID, "project", "", "Project ID or key (optional)")
	cmd.Flags().StringVar(&name, "name", "", "Instance name (required)")
	cmd.Flags().StringVar(&key, "key", "", "Stable instance key (derived from the name if omitted)")
	cmd.Flags().StringVar(&cfgInline, "configs", "", "JSON array of integration_configs")
	cmd.Flags().StringVar(&cfgFile, "configs-file", "", "Path to JSON array of integration_configs (or - for stdin)")
	addRulesFlags(cmd, &rulesInline, &rulesFile, "JSON array of instance rules")
	cmd.Flags().IntVar(&maxWIP, "max-wip", 0, "How many items may be active (past the first step and not at a final one) at once (0 is no limit)")
	cmd.Flags().StringVar(&workerTimeout, "worker-timeout", "", instanceWorkerTimeoutHelp)
	addProtectedFlag(cmd, &protected)
	addUIConfigFlags(cmd, &uiInline, &uiFile)
	_ = cmd.MarkFlagRequired("template")
	_ = cmd.MarkFlagRequired("team")
	_ = cmd.MarkFlagRequired("name")
	return cmd
}

func newInstancesUpdateCmd(opts *cliOptions) *cobra.Command {
	var teamID, projectID, name, key, lead, status, cfgInline, cfgFile, uiInline, uiFile, rulesInline, rulesFile, workerTimeout string
	var maxWIP int
	var protected bool
	cmd := &cobra.Command{
		Use:   "update <instance-id-or-key>",
		Short: "Update a workflow instance",
		Long: `Update a workflow instance. What you leave out stays as it is.

--configs and --rules each replace the whole list: a config or rule that is not
in the new list is removed. Start from the current lists, which
"flow instances get <instance> --json" prints as integration_configs and rules.
--rules '[]' removes all rules.

--team and --project move the instance with its items; --project '' takes it out
of its project. A new project needs instance:write there too. Flow refuses the
move, and lists the items, while open items are in milestones of the old team or
project.

` + instanceSkillsHint,
		Example: `  flow instances update app-builds --rules '` + instanceRulesExample + `'

  flow instances update app-builds --configs '` + instanceConfigsExample + `'

  flow instances update app-builds --rules-file - < rules.json

  flow instances update app-builds --worker-timeout 4h

  flow instances update app-builds --team <team-id> --project <project>`,
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if err := oneStdin(c, "configs-file", "rules-file", "ui-config-file"); err != nil {
				return err
			}
			payload := map[string]any{}
			if c.Flags().Changed("team") {
				payload["team_id"] = teamID
			}
			if c.Flags().Changed("project") {
				payload["project_id"] = projectID
			}
			if c.Flags().Changed("lead") {
				payload["lead"] = lead
			}
			if name != "" {
				payload["name"] = name
			}
			if status != "" {
				payload["status"] = status
			}
			if key != "" {
				payload["key"] = key
			}
			if c.Flags().Changed("max-wip") {
				payload["max_wip"] = maxWIP
			}
			if c.Flags().Changed("protected") {
				payload["protected"] = protected
			}
			cfgsRaw, set, err := readJSONInput(cfgInline, cfgFile, c.Flags().Changed("configs"), c.Flags().Changed("configs-file"), c.InOrStdin())
			if err != nil {
				return err
			}
			var cfgs []integrationConfigVM
			if set && len(cfgsRaw) > 0 {
				if err := json.Unmarshal(cfgsRaw, &cfgs); err != nil {
					return fmt.Errorf("parse configs JSON array: %w", err)
				}
				payload["integration_configs"] = cfgs
			}
			rules, rulesSet, err := readRules(c, rulesInline, rulesFile)
			if err != nil {
				return err
			}
			if rulesSet {
				payload["rules"] = rules
			}
			uiCfg, uiSet, err := readUIConfig(c, uiInline, uiFile)
			if err != nil {
				return err
			}
			if uiSet {
				payload["ui_config"] = uiCfg
			}
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			if c.Flags().Changed("worker-timeout") {
				if payload["integration_configs"] == nil {
					var cur instanceItem
					if _, err := client.DoJSON(c.Context(), http.MethodGet, "/v1/instances/"+url.PathEscape(args[0]), nil, &cur); err != nil {
						return err
					}
					cfgs = cur.IntegrationConfigs
				}
				if cfgs, err = withWorkerTimeout(cfgs, workerTimeout); err != nil {
					return err
				}
				payload["integration_configs"] = cfgs
			}
			var inst instanceItem
			raw, err := client.DoJSON(c.Context(), http.MethodPatch, "/v1/instances/"+url.PathEscape(args[0]), payload, &inst)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "updated %s (%s)\n", inst.ID, inst.Status)
			return err
		},
	}
	cmd.Flags().StringVar(&teamID, "team", "", "Team ID to move the instance to")
	cmd.Flags().StringVar(&projectID, "project", "", "Project ID or key to move the instance to (empty takes it out of its project)")
	cmd.Flags().StringVar(&name, "name", "", "Instance name")
	cmd.Flags().StringVar(&key, "key", "", "New stable instance key")
	cmd.Flags().StringVar(&lead, "lead", "", "Hive agent ID of the agent to wake when an item enters a gate or review step (empty removes it)")
	cmd.Flags().StringVar(&status, "status", "", "Status (active, paused, completed, archived)")
	cmd.Flags().StringVar(&cfgInline, "configs", "", "JSON array of integration_configs; replaces all of them")
	cmd.Flags().StringVar(&cfgFile, "configs-file", "", "Path to JSON array of integration_configs (or - for stdin)")
	addRulesFlags(cmd, &rulesInline, &rulesFile, "JSON array of instance rules; replaces all rules ([] removes them)")
	cmd.Flags().IntVar(&maxWIP, "max-wip", 0, "How many items may be active (past the first step and not at a final one) at once (0 is no limit)")
	cmd.Flags().StringVar(&workerTimeout, "worker-timeout", "", instanceWorkerTimeoutHelp)
	addProtectedFlag(cmd, &protected)
	addUIConfigFlags(cmd, &uiInline, &uiFile)
	return cmd
}
