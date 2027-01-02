// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/spf13/cobra"
)

// itemSearchFlags maps flags to GET /v1/items query parameters.
var itemSearchFlags = []struct{ flag, param, usage string }{
	{"q", "q", "Match a work item ID (exact or prefix), title or description"},
	{"assignee", "assignee", "Comma-separated: me, unassigned, or a principal or username"},
	{"action-kind", "action_kind", "assigned or approval (implies --needs-my-action)"},
	{"due-within", "due_within", "With --needs-my-action: only items due within this time, such as 24h, overdue ones and ones without a due date included"},
	{"project", "project_id", "Comma-separated project IDs or keys"},
	{"instance", "instance_id", "Comma-separated instance IDs or keys"},
	{"template", "template_id", "Comma-separated template IDs or keys"},
	{"priority", "priority", "Comma-separated: critical, high, normal, low"},
	{"tag", "tag", "Comma-separated tags; an item must have all of them"},
	{"state", "state", "open, closed or all (default open with --needs-my-action, else all)"},
	{"step-type", "step_type", "task or gate"},
	{"step", "step_id", "Comma-separated step IDs or keys"},
	{"sort", "sort", "updated_desc (default), priority_desc, created_desc or due_asc"},
	{"pr-repo", "pr_repo", "Comma-separated repositories of the linked PR (forge owner/name or Combine repo)"},
	{"pr-number", "pr_number", "Comma-separated numbers of the linked PR"},
	{"subject-kind", "subject_kind", "Only items at a gate whose approval subject has this kind"},
}

func newItemsSearchCmd(opts *cliOptions) *cobra.Command {
	values := make([]string, len(itemSearchFlags))
	var needsMyAction, hasPR bool
	var limit, offset int
	var subjectAction, include []string
	cmd := &cobra.Command{
		Use:     "search",
		Aliases: []string{"inbox"},
		Short:   "Search work items across the projects you may read (--needs-my-action for your inbox)",
		Args:    cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			q := url.Values{}
			for i, f := range itemSearchFlags {
				if values[i] != "" {
					q.Set(f.param, values[i])
				}
			}
			for _, a := range subjectAction {
				q.Add("subject_action", a)
			}
			for _, part := range include {
				q.Add("include", part)
			}
			if needsMyAction || c.CalledAs() == "inbox" {
				q.Set("needs_my_action", "true")
			}
			if hasPR {
				q.Set("has_pr", "true")
			}
			if c.Flags().Changed("limit") {
				q.Set("limit", strconv.Itoa(limit))
			}
			if c.Flags().Changed("offset") {
				q.Set("offset", strconv.Itoa(offset))
			}
			reqPath := "/v1/items"
			if enc := q.Encode(); enc != "" {
				reqPath += "?" + enc
			}
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			raw, err := client.DoJSON(c.Context(), http.MethodGet, reqPath, nil, nil)
			if err != nil {
				return err
			}
			// items is left out when there are none.
			var res flowv1.SearchWorkItemsResponse
			if err := wire.Unmarshal(raw, &res); err != nil {
				return fmt.Errorf("the answer is not a SearchWorkItemsResponse: %w", err)
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintln(tw, "ID\tPRIORITY\tSTATUS\tACTION\tASSIGNED\tINSTANCE\tTAGS\tTITLE")
			for _, it := range res.GetItems() {
				status := it.GetStatus()
				if status == "" {
					status = it.GetCurrentStepId()
				}
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
					it.GetId(), it.GetPriority(), status, it.GetActionKind(), it.GetAssignedAgentId(), it.GetInstanceName(), strings.Join(it.GetTags(), ","), it.GetTitle())
			}
			if err := tw.Flush(); err != nil {
				return err
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "%d of %d items\n", len(res.GetItems()), res.GetTotal())
			return err
		},
	}
	for i, f := range itemSearchFlags {
		cmd.Flags().StringVar(&values[i], f.flag, "", f.usage)
	}
	cmd.Flags().StringArrayVar(&subjectAction, "subject-action", nil, "Only items at a gate whose approval subject has this action input, as key:value (repeat to require several)")
	cmd.Flags().StringArrayVar(&include, "include", nil, "Part to add to each item with --json: subject (repeatable)")
	cmd.Flags().BoolVar(&needsMyAction, "needs-my-action", false, "Only open items assigned to you or waiting for your approval")
	cmd.Flags().BoolVar(&hasPR, "has-pr", false, "Only items linked to a pull request or Combine branch")
	cmd.Flags().IntVar(&limit, "limit", 15, "Maximum number of items (at most 200)")
	cmd.Flags().IntVar(&offset, "offset", 0, "Number of matching items to skip")
	return cmd
}
