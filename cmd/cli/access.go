// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Flow/internal/workflow"
	flowclient "github.com/Work-Fort/Flow/pkg/client"
)

func newAccessCmd() *cobra.Command {
	opts := &cliOptions{}
	cmd := &cobra.Command{
		Use:   "access",
		Short: "Submit and review zero-trust cross-repo access-request tickets",
	}
	opts.bindPersistentFlags(cmd)
	cmd.AddCommand(
		newAccessRequestCmd(opts),
		newAccessListCmd(opts),
		newAccessGetCmd(opts),
		newAccessDecisionCmd(opts, true),
		newAccessDecisionCmd(opts, false),
	)
	return cmd
}

func newAccessRequestCmd(opts *cliOptions) *cobra.Command {
	var (
		targetRepo        string
		scope             string
		principal         string
		ttlHours          int
		justification     string
		justificationFile string
		notifyChannel     string
		instanceID        string
		teamID            string
		projectID         string
		title             string
	)
	cmd := &cobra.Command{
		Use:   "request",
		Short: "Open an access-request ticket and submit it to the owner/Infra approval gate",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			reason, reasonSet, err := readTextInput(
				justification, justificationFile,
				c.Flags().Changed("justification"), c.Flags().Changed("justification-file"),
				c.InOrStdin(),
			)
			if err != nil {
				return err
			}
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}

			instID := strings.TrimSpace(instanceID)
			if instID == "" {
				instID, err = ensureAccessRequestInstance(c, client, teamID, projectID)
				if err != nil {
					return err
				}
			}

			resolvedTitle := strings.TrimSpace(title)
			if resolvedTitle == "" {
				resolvedTitle = fmt.Sprintf("Access request: %s (%s)", targetRepo, scope)
			}

			fields := map[string]any{
				"access_request": true,
				"target_repo":    targetRepo,
				"scope":          scope,
				"ttl_hours":      ttlHours,
			}
			if strings.TrimSpace(principal) != "" {
				fields["principal"] = strings.TrimSpace(principal)
				fields["requester"] = strings.TrimSpace(principal)
			}
			if reasonSet && strings.TrimSpace(reason) != "" {
				fields["justification"] = strings.TrimSpace(reason)
			}
			if strings.TrimSpace(notifyChannel) != "" {
				fields["notify_channel"] = strings.TrimSpace(notifyChannel)
			}

			var created workItemVM
			if _, err := client.DoJSON(c.Context(), http.MethodPost, "/v1/instances/"+url.PathEscape(instID)+"/items", map[string]any{
				"title":       resolvedTitle,
				"description": strings.TrimSpace(reason),
				"fields":      fields,
			}, &created); err != nil {
				return err
			}

			// Immediately advance Requested -> Owner/Infra Approval gate so reviewers see it waiting.
			var submitted workItemVM
			raw, err := client.DoJSON(c.Context(), http.MethodPost, "/v1/items/"+url.PathEscape(created.ID)+"/transition", map[string]any{
				"transition_id": "trn_ar_submit",
				"reason":        strings.TrimSpace(reason),
			}, &submitted)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "requested %s (step=%s repo=%s scope=%s)\n",
				submitted.ID, submitted.CurrentStepID, targetRepo, scope)
			return err
		},
	}
	cmd.Flags().StringVar(&targetRepo, "target-repo", "", "Target repository or resource (required)")
	cmd.Flags().StringVar(&scope, "scope", "write", "Requested scope (read, write, admin)")
	cmd.Flags().StringVar(&principal, "principal", "", "Requester principal (optional; inferred from caller auth when authenticated)")
	cmd.Flags().IntVar(&ttlHours, "ttl-hours", 24, "Requested access duration in hours")
	cmd.Flags().StringVar(&justification, "justification", "", "Reason for access request")
	cmd.Flags().StringVar(&justificationFile, "justification-file", "", "Read justification from file (or - for stdin)")
	cmd.Flags().StringVar(&notifyChannel, "notify-channel", "", "Optional chat channel for gate notifications")
	cmd.Flags().StringVar(&instanceID, "instance", "", "Existing access-request workflow instance ID")
	cmd.Flags().StringVar(&teamID, "team", "default", "Team ID when auto-creating an access-request instance")
	cmd.Flags().StringVar(&projectID, "project", "", "Optional project ID to bind a newly created instance")
	cmd.Flags().StringVar(&title, "title", "", "Optional custom ticket title")
	_ = cmd.MarkFlagRequired("target-repo")
	return cmd
}

func ensureAccessRequestInstance(c *cobra.Command, client *flowclient.APIClient, teamID, projectID string) (string, error) {
	var instances []instanceItem
	if _, err := client.DoJSON(c.Context(), http.MethodGet, "/v1/instances", nil, &instances); err != nil {
		return "", err
	}
	for _, inst := range instances {
		if inst.TemplateID == workflow.BuiltinAccessRequestTemplateID && inst.Status == "active" {
			return inst.ID, nil
		}
	}
	// Seed built-in templates first in case an older database hasn't run SeedBuiltinTemplates.
	_, _ = client.DoJSON(c.Context(), http.MethodPost, "/v1/templates/seed", nil, nil)

	payload := map[string]any{
		"template_id": workflow.BuiltinAccessRequestTemplateID,
		"team_id":     teamID,
		"name":        "access-requests",
	}
	if strings.TrimSpace(projectID) != "" {
		payload["project_id"] = strings.TrimSpace(projectID)
	}
	var created instanceItem
	if _, err := client.DoJSON(c.Context(), http.MethodPost, "/v1/instances", payload, &created); err != nil {
		return "", err
	}
	return created.ID, nil
}

func newAccessListCmd(opts *cliOptions) *cobra.Command {
	var stepID, instanceID string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List access-request tickets",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var instances []instanceItem
			if instanceID != "" {
				instances = []instanceItem{{ID: instanceID}}
			} else {
				var all []instanceItem
				if _, err := client.DoJSON(c.Context(), http.MethodGet, "/v1/instances", nil, &all); err != nil {
					return err
				}
				for _, inst := range all {
					if inst.TemplateID == workflow.BuiltinAccessRequestTemplateID {
						instances = append(instances, inst)
					}
				}
			}

			var collected []workItemVM
			for _, inst := range instances {
				reqPath := "/v1/instances/" + url.PathEscape(inst.ID) + "/items"
				if stepID != "" {
					reqPath += "?step_id=" + url.QueryEscape(stepID)
				}
				var items []workItemVM
				if _, err := client.DoJSON(c.Context(), http.MethodGet, reqPath, nil, &items); err != nil {
					return err
				}
				collected = append(collected, items...)
			}
			if opts.JSON {
				return writeJSONValue(c.OutOrStdout(), collected)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintln(tw, "ID\tSTEP\tTITLE")
			for _, it := range collected {
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\n", it.ID, it.CurrentStepID, oneLine(it.Title, 60))
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&instanceID, "instance", "", "Filter to a specific access-request instance ID")
	cmd.Flags().StringVar(&stepID, "step", "", "Filter by step ID (e.g. stp_ar_approval)")
	return cmd
}

func newAccessGetCmd(opts *cliOptions) *cobra.Command {
	return newItemsGetCmd(opts)
}

func newAccessDecisionCmd(opts *cliOptions, approve bool) *cobra.Command {
	return newGateDecisionCmd(opts, approve, false)
}
