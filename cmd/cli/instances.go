// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/spf13/cobra"
)

type instanceItem struct {
	ID                 string                `json:"id"`
	Key                string                `json:"key"`
	TemplateID         string                `json:"template_id"`
	TemplateVersion    int                   `json:"template_version"`
	TeamID             string                `json:"team_id"`
	ProjectID          string                `json:"project_id,omitempty"`
	Name               string                `json:"name"`
	Status             string                `json:"status"`
	IntegrationConfigs []integrationConfigVM `json:"integration_configs,omitempty"`
	CreatedAt          time.Time             `json:"created_at"`
	UpdatedAt          time.Time             `json:"updated_at"`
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
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintf(tw, "ID\t%s\nKEY\t%s\nNAME\t%s\nTEMPLATE\t%s\nTEAM\t%s\nPROJECT\t%s\nSTATUS\t%s\nCONFIGS\t%d\n",
				inst.ID, inst.Key, inst.Name, inst.TemplateID, inst.TeamID, inst.ProjectID, inst.Status, len(inst.IntegrationConfigs))
			return tw.Flush()
		},
	}
}

func newInstancesCreateCmd(opts *cliOptions) *cobra.Command {
	var templateID, teamID, projectID, name, key, cfgInline, cfgFile, uiInline, uiFile string
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a workflow instance",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			payload := map[string]any{
				"template_id": templateID,
				"team_id":     teamID,
				"name":        name,
			}
			if projectID != "" {
				payload["project_id"] = projectID
			}
			if key != "" {
				payload["key"] = key
			}
			cfgsRaw, set, err := readJSONInput(cfgInline, cfgFile, c.Flags().Changed("configs"), c.Flags().Changed("configs-file"), c.InOrStdin())
			if err != nil {
				return err
			}
			if set && len(cfgsRaw) > 0 {
				var cfgs []integrationConfigVM
				if err := json.Unmarshal(cfgsRaw, &cfgs); err != nil {
					return fmt.Errorf("parse configs JSON array: %w", err)
				}
				payload["integration_configs"] = cfgs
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
	cmd.Flags().StringVar(&projectID, "project", "", "Project ID or key (optional)")
	cmd.Flags().StringVar(&name, "name", "", "Instance name (required)")
	cmd.Flags().StringVar(&key, "key", "", "Stable instance key (derived from the name if omitted)")
	cmd.Flags().StringVar(&cfgInline, "configs", "", "JSON array of integration_configs")
	cmd.Flags().StringVar(&cfgFile, "configs-file", "", "Path to JSON array of integration_configs (or - for stdin)")
	addUIConfigFlags(cmd, &uiInline, &uiFile)
	_ = cmd.MarkFlagRequired("template")
	_ = cmd.MarkFlagRequired("team")
	_ = cmd.MarkFlagRequired("name")
	return cmd
}

func newInstancesUpdateCmd(opts *cliOptions) *cobra.Command {
	var name, key, status, cfgInline, cfgFile, uiInline, uiFile string
	cmd := &cobra.Command{
		Use:   "update <instance-id-or-key>",
		Short: "Update a workflow instance",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			payload := map[string]any{}
			if name != "" {
				payload["name"] = name
			}
			if status != "" {
				payload["status"] = status
			}
			if key != "" {
				payload["key"] = key
			}
			cfgsRaw, set, err := readJSONInput(cfgInline, cfgFile, c.Flags().Changed("configs"), c.Flags().Changed("configs-file"), c.InOrStdin())
			if err != nil {
				return err
			}
			if set && len(cfgsRaw) > 0 {
				var cfgs []integrationConfigVM
				if err := json.Unmarshal(cfgsRaw, &cfgs); err != nil {
					return fmt.Errorf("parse configs JSON array: %w", err)
				}
				payload["integration_configs"] = cfgs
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
	cmd.Flags().StringVar(&name, "name", "", "Instance name")
	cmd.Flags().StringVar(&key, "key", "", "New stable instance key")
	cmd.Flags().StringVar(&status, "status", "", "Status (active, paused, completed, archived)")
	cmd.Flags().StringVar(&cfgInline, "configs", "", "JSON array of replacement integration_configs")
	cmd.Flags().StringVar(&cfgFile, "configs-file", "", "Path to JSON array of integration_configs (or - for stdin)")
	addUIConfigFlags(cmd, &uiInline, &uiFile)
	return cmd
}
