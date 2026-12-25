// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/spf13/cobra"
)

type healthReport struct {
	Status string `json:"status"`
	Checks []struct {
		Name     string `json:"name"`
		Severity string `json:"severity"`
		Message  string `json:"message,omitempty"`
	} `json:"checks"`
}

func newHealthCmd() *cobra.Command {
	opts := &cliOptions{}
	cmd := &cobra.Command{
		Use:   "health",
		Short: "Check Flow daemon health (/v1/health)",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var rep healthReport
			raw, err := client.DoJSON(c.Context(), http.MethodGet, "/v1/health", nil, &rep)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintf(tw, "STATUS\t%s\n", rep.Status)
			for _, chk := range rep.Checks {
				_, _ = fmt.Fprintf(tw, "CHECK\t%s (%s) %s\n", chk.Name, chk.Severity, chk.Message)
			}
			return tw.Flush()
		},
	}
	opts.bindPersistentFlags(cmd)
	return cmd
}

type templateItem struct {
	ID          string    `json:"id"`
	Key         string    `json:"key"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Version     int       `json:"version"`
	Protected   bool      `json:"protected,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type templateDetail struct {
	templateItem
	Steps []struct {
		ID   string `json:"id"`
		Key  string `json:"key"`
		Name string `json:"name"`
		Type string `json:"type"`
	} `json:"steps"`
	Transitions []struct {
		ID         string `json:"id"`
		Key        string `json:"key"`
		Name       string `json:"name"`
		FromStepID string `json:"from_step_id"`
		ToStepID   string `json:"to_step_id"`
	} `json:"transitions"`
}

func newTemplatesCmd() *cobra.Command {
	opts := &cliOptions{}
	cmd := &cobra.Command{
		Use:   "templates",
		Short: "Manage Flow workflow templates",
	}
	opts.bindPersistentFlags(cmd)
	cmd.AddCommand(
		newTemplatesListCmd(opts),
		newTemplatesGetCmd(opts),
		newTemplatesCreateCmd(opts),
		newTemplatesUpdateCmd(opts),
		newTemplatesDeleteCmd(opts),
		newTemplatesSeedCmd(opts),
	)
	return cmd
}

func newTemplatesListCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List workflow templates",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var items []templateItem
			raw, err := client.DoJSON(c.Context(), http.MethodGet, "/v1/templates", nil, &items)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintln(tw, "ID\tKEY\tNAME\tVERSION\tDESCRIPTION")
			for _, t := range items {
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\n", t.ID, t.Key, t.Name, t.Version, oneLine(t.Description, 60))
			}
			return tw.Flush()
		},
	}
}

func newTemplatesGetCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "get <template-id-or-key>",
		Short: "Show workflow template details",
		Long: `Show workflow template details. --json prints the steps, transitions and
integration hooks too.

For a template whose hooks run Nexus jobs (adapter nexus, action submit_job),
such as nexus-build, "flow skills show flow-nexus-jobs" explains how to set up
an instance and run a job.`,
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var item templateDetail
			raw, err := client.DoJSON(c.Context(), http.MethodGet, "/v1/templates/"+url.PathEscape(args[0]), nil, &item)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintf(tw, "ID\t%s\nKEY\t%s\nNAME\t%s\nVERSION\t%d\nSTEPS\t%d\nTRANSITIONS\t%d\n",
				item.ID, item.Key, item.Name, item.Version, len(item.Steps), len(item.Transitions))
			if item.Protected {
				_, _ = fmt.Fprintln(tw, "PROTECTED\ttrue")
			}
			return tw.Flush()
		},
	}
}

func newTemplatesCreateCmd(opts *cliOptions) *cobra.Command {
	var name, key, desc, uiInline, uiFile string
	var protected bool
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create an empty workflow template",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			payload := map[string]any{
				"name":        name,
				"description": desc,
			}
			if key != "" {
				payload["key"] = key
			}
			if protected {
				payload["protected"] = true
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
			var out templateDetail
			raw, err := client.DoJSON(c.Context(), http.MethodPost, "/v1/templates", payload, &out)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "created %s (%s)\n", out.ID, out.Name)
			return err
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "Template name (required)")
	cmd.Flags().StringVar(&key, "key", "", "Stable template key (derived from the name if omitted)")
	cmd.Flags().StringVar(&desc, "description", "", "Template description")
	addProtectedFlag(cmd, &protected)
	addUIConfigFlags(cmd, &uiInline, &uiFile)
	_ = cmd.MarkFlagRequired("name")
	return cmd
}

func newTemplatesUpdateCmd(opts *cliOptions) *cobra.Command {
	var bodyInline, bodyFile, uiInline, uiFile string
	var protected bool
	cmd := &cobra.Command{
		Use:   "update <template-id-or-key>",
		Short: "Patch a workflow template using JSON payload (--body or --body-file -), --ui-config and/or --protected",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			body, set, err := readJSONInput(bodyInline, bodyFile, c.Flags().Changed("body"), c.Flags().Changed("body-file"), c.InOrStdin())
			if err != nil {
				return err
			}
			uiCfg, uiSet, err := readUIConfig(c, uiInline, uiFile)
			if err != nil {
				return err
			}
			markSet := c.Flags().Changed("protected")
			if (!set || len(body) == 0) && !uiSet && !markSet {
				return fmt.Errorf("specify --body, --body-file or --ui-config with a JSON patch, or --protected")
			}
			payload := map[string]json.RawMessage{}
			if len(body) > 0 {
				if err := json.Unmarshal(body, &payload); err != nil {
					return fmt.Errorf("parse body: must be a JSON object: %w", err)
				}
			}
			if uiSet {
				payload["ui_config"] = uiCfg
			}
			if markSet {
				payload["protected"] = json.RawMessage(strconv.FormatBool(protected))
			}
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var out templateDetail
			raw, err := client.DoJSON(c.Context(), http.MethodPatch, "/v1/templates/"+url.PathEscape(args[0]), payload, &out)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "updated %s (%s v%d)\n", out.ID, out.Name, out.Version)
			return err
		},
	}
	cmd.Flags().StringVar(&bodyInline, "body", "", "JSON patch payload")
	cmd.Flags().StringVar(&bodyFile, "body-file", "", "Path to JSON patch file (or - for stdin)")
	addProtectedFlag(cmd, &protected)
	addUIConfigFlags(cmd, &uiInline, &uiFile)
	return cmd
}

func newTemplatesDeleteCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "delete <template-id-or-key>",
		Short: "Delete a workflow template",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			if _, err := client.DoJSON(c.Context(), http.MethodDelete, "/v1/templates/"+url.PathEscape(args[0]), nil, nil); err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONValue(c.OutOrStdout(), map[string]string{"deleted": args[0]})
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "deleted %s\n", args[0])
			return err
		},
	}
}

func newTemplatesSeedCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "seed",
		Short: "Idempotently seed built-in Flow templates (access-request, dual-forge-sdlc)",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var items []templateItem
			raw, err := client.DoJSON(c.Context(), http.MethodPost, "/v1/templates/seed", nil, &items)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintln(tw, "ID\tNAME\tVERSION")
			for _, t := range items {
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%d\n", t.ID, t.Name, t.Version)
			}
			return tw.Flush()
		},
	}
}
