// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/spf13/cobra"
)

type projectVM struct {
	ID            string    `json:"id"`
	Key           string    `json:"key"`
	Name          string    `json:"name"`
	Description   string    `json:"description,omitempty"`
	TemplateID    string    `json:"template_id,omitempty"`
	ChannelName   string    `json:"channel_name"`
	VocabularyID  string    `json:"vocabulary_id"`
	RetentionDays *int      `json:"retention_days,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
}

func newProjectsCmd() *cobra.Command {
	opts := &cliOptions{}
	cmd := &cobra.Command{
		Use:   "projects",
		Short: "Inspect Flow projects, their work items, storage and audit logs, and set the audit retention",
	}
	opts.bindPersistentFlags(cmd)
	cmd.AddCommand(
		newProjectsListCmd(opts),
		newProjectsGetCmd(opts),
		newProjectsUpdateCmd(opts),
		newProjectsStorageCmd(opts),
		newProjectsWorkItemsCmd(opts),
		newProjectsAuditCmd(opts),
	)
	return cmd
}

func newProjectsListCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List Flow projects",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var items []projectVM
			raw, err := client.DoJSON(c.Context(), http.MethodGet, "/v1/projects", nil, &items)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintln(tw, "ID\tKEY\tNAME\tTEMPLATE\tCHANNEL\tRETENTION_DAYS")
			for _, p := range items {
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", p.ID, p.Key, p.Name, p.TemplateID, p.ChannelName, retentionText(p.RetentionDays))
			}
			return tw.Flush()
		},
	}
}

func newProjectsGetCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "get <project-id-or-key>",
		Short: "Get project details",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var p projectVM
			raw, err := client.DoJSON(c.Context(), http.MethodGet, "/v1/projects/"+url.PathEscape(args[0]), nil, &p)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			return printProject(c.OutOrStdout(), &p)
		},
	}
}

func printProject(w io.Writer, p *projectVM) error {
	tw := newTabWriter(w)
	_, _ = fmt.Fprintf(tw, "ID\t%s\nKEY\t%s\nNAME\t%s\nTEMPLATE\t%s\nCHANNEL\t%s\nRETENTION_DAYS\t%s\n", p.ID, p.Key, p.Name, p.TemplateID, p.ChannelName, retentionText(p.RetentionDays))
	return tw.Flush()
}

func newProjectsWorkItemsCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "work-items <project-id-or-key>",
		Short: "List work items belonging to a project",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var items []workItemVM
			raw, err := client.DoJSON(c.Context(), http.MethodGet, "/v1/projects/"+url.PathEscape(args[0])+"/work-items", nil, &items)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintln(tw, "ID\tSTEP\tPRIORITY\tTITLE")
			for _, it := range items {
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", it.ID, it.CurrentStepID, it.Priority, oneLine(it.Title, 60))
			}
			return tw.Flush()
		},
	}
}

func newProjectsAuditCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "audit <project-id-or-key>",
		Short: "Show audit events for a project",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var out struct {
				Events []struct {
					ID         string    `json:"id"`
					OccurredAt time.Time `json:"occurred_at"`
					Type       string    `json:"type"`
					AgentID    string    `json:"agent_id"`
					WorkflowID string    `json:"workflow_id,omitempty"`
				} `json:"events"`
			}
			raw, err := client.DoJSON(c.Context(), http.MethodGet, "/v1/projects/"+url.PathEscape(args[0])+"/audit", nil, &out)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintln(tw, "TIME\tTYPE\tAGENT\tWORKFLOW")
			for _, ev := range out.Events {
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", ev.OccurredAt.Format(time.RFC3339), ev.Type, ev.AgentID, ev.WorkflowID)
			}
			return tw.Flush()
		},
	}
}
