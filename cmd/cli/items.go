// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/workflow"
	flowclient "github.com/Work-Fort/Flow/pkg/client"
)

type externalLinkVM struct {
	ID          string `json:"id"`
	WorkItemID  string `json:"work_item_id"`
	ServiceType string `json:"service_type"`
	Adapter     string `json:"adapter"`
	ExternalID  string `json:"external_id"`
	URL         string `json:"url,omitempty"`
}

type workItemVM struct {
	ID              string           `json:"id"`
	InstanceID      string           `json:"instance_id"`
	Title           string           `json:"title"`
	Description     string           `json:"description"`
	CurrentStepID   string           `json:"current_step_id"`
	AssignedAgentID string           `json:"assigned_agent_id,omitempty"`
	Priority        string           `json:"priority"`
	Fields          json.RawMessage  `json:"fields,omitempty"`
	ApprovedCommit  string           `json:"approved_commit,omitempty"`
	Tags            []string         `json:"tags,omitempty"`
	ExternalLinks   []externalLinkVM `json:"external_links,omitempty"`
	MilestoneID     string           `json:"milestone_id,omitempty"`
	Bucket          string           `json:"bucket,omitempty"`
	Rank            int64            `json:"rank"`
	Horizon         string           `json:"horizon,omitempty"`
	BlockedBy       []string         `json:"blocked_by,omitempty"`
	Warnings        []string         `json:"warnings,omitempty"`
	CreatedAt       time.Time        `json:"created_at"`
	UpdatedAt       time.Time        `json:"updated_at"`
}

type historyVM struct {
	ID           string    `json:"id"`
	WorkItemID   string    `json:"work_item_id"`
	FromStepID   string    `json:"from_step_id"`
	ToStepID     string    `json:"to_step_id"`
	TransitionID string    `json:"transition_id"`
	TriggeredBy  string    `json:"triggered_by"`
	OnBehalfOf   string    `json:"on_behalf_of,omitempty"`
	Reason       string    `json:"reason,omitempty"`
	Report       string    `json:"report,omitempty"`
	Timestamp    time.Time `json:"timestamp"`
}

type approvalVM struct {
	ID         string    `json:"id"`
	WorkItemID string    `json:"work_item_id"`
	StepID     string    `json:"step_id"`
	AgentID    string    `json:"agent_id"`
	OnBehalfOf string    `json:"on_behalf_of,omitempty"`
	Decision   string    `json:"decision"`
	Comment    string    `json:"comment,omitempty"`
	Timestamp  time.Time `json:"timestamp"`
}

func newItemsCmd() *cobra.Command {
	opts := &cliOptions{}
	cmd := &cobra.Command{
		Use:   "items",
		Short: "Manage Flow work items, transitions, links, and PR sync",
		Long: `Manage Flow work items, transitions, links, and PR sync.

To record that an item waits for another one, use --depends-on with "create"
or "update". It links the two items, which
"link --adapter flow --type blocked_by|blocks|related|required_approval --external-id <wi_id>"
does too. "get" shows what an item depends on and its open blockers.`,
		Example: `  # wi_1 waits until wi_2 is done
  flow items update wi_1 --depends-on wi_2
  # the same as
  flow items link wi_1 --adapter flow --type blocked_by --external-id wi_2`,
	}
	opts.bindPersistentFlags(cmd)
	cmd.AddCommand(
		newItemsListCmd(opts),
		newItemsSearchCmd(opts),
		newItemsGetCmd(opts),
		newItemsCreateCmd(opts),
		newItemsUpdateCmd(opts),
		newItemsTransitionCmd(opts),
		newItemsHistoryCmd(opts),
		newItemsApprovalsCmd(opts),
		newItemsGateCmd(opts),
		newItemsGateCardCmd(opts),
		newItemsGateCardsCmd(opts),
		newItemsCommentCmd(opts),
		newItemsCommentsCmd(opts),
		newItemsReactCmd(opts),
		newItemsAttachCmd(opts),
		newItemsAttachmentsCmd(opts),
		newItemsAttachmentCmd(opts),
		newItemsLinksCmd(opts),
		newItemsLinkCmd(opts),
		newItemsUnlinkCmd(opts),
		newItemsSyncCmd(opts),
		newItemsUpdatePRCmd(opts),
		newItemsClosePRCmd(opts),
		newItemsAdoptPRCmd(opts),
		newItemsWorkerCmd(opts),
		newItemsTracesCmd(opts),
	)
	return cmd
}

func newItemsListCmd(opts *cliOptions) *cobra.Command {
	var stepID, agentID, priority string
	var tags []string
	var plan planFlags
	cmd := &cobra.Command{
		Use:   "list <instance-id-or-key>",
		Short: "List work items for an instance in stack order (active milestones, cutline, planned, unassigned, icebox)",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			reqPath := "/v1/instances/" + url.PathEscape(args[0]) + "/items"
			q := url.Values{}
			if stepID != "" {
				q.Set("step_id", stepID)
			}
			if agentID != "" {
				q.Set("agent_id", agentID)
			}
			if priority != "" {
				q.Set("priority", priority)
			}
			for _, tag := range tags {
				q.Add("tag", tag)
			}
			if err := plan.listQuery(q); err != nil {
				return err
			}
			if enc := q.Encode(); enc != "" {
				reqPath += "?" + enc
			}
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var items []workItemVM
			raw, err := client.DoJSON(c.Context(), http.MethodGet, reqPath, nil, &items)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			return writeItemTable(c, items)
		},
	}
	cmd.Flags().StringVar(&stepID, "step", "", "Filter by step ID")
	cmd.Flags().StringVar(&agentID, "agent", "", "Filter by assigned agent ID")
	cmd.Flags().StringVar(&priority, "priority", "", "Filter by priority")
	cmd.Flags().StringSliceVar(&tags, "tag", nil, "Only items with this tag; several (repeated or separated by commas) mean all of them")
	plan.bindList(cmd)
	return cmd
}

func newItemsGateCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "gate <item-id>",
		Short: "Show what an approval at a work item's gate is for, and whether you may approve or reject",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var body json.RawMessage
			raw, err := client.DoJSON(c.Context(), http.MethodGet, "/v1/items/"+url.PathEscape(args[0])+"/gate", nil, &body)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			var gate flowv1.ItemGate
			if err := wire.Unmarshal(body, &gate); err != nil {
				return fmt.Errorf("decode gate: %w", err)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintf(tw, "CAN APPROVE\t%t\nCAN REJECT\t%t\n", gate.GetCanApprove(), gate.GetCanReject())
			if gate.GetRequireSignature() {
				_, _ = fmt.Fprintf(tw, "SIGNATURE\trequired: this gate refuses decisions made with this CLI\n")
			}
			if s := gate.GetSubject(); s != nil {
				_, _ = fmt.Fprintf(tw, "KIND\t%s\nREF\t%s\n", s.GetKind(), s.GetRef())
				for _, d := range s.GetDetails() {
					_, _ = fmt.Fprintf(tw, "%s\t%s\n", strings.ToUpper(d.GetLabel()), d.GetValue())
				}
				_, _ = fmt.Fprintf(tw, "SUBJECT DIGEST\t%s\n", s.GetDigest())
			}
			return tw.Flush()
		},
	}
}

func newItemsGetCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "get <item-id>",
		Short: "Get work item details",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var it workItemVM
			raw, err := client.DoJSON(c.Context(), http.MethodGet, "/v1/items/"+url.PathEscape(args[0]), nil, &it)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintf(tw, "ID\t%s\nINSTANCE\t%s\nSTEP\t%s\nPRIORITY\t%s\nASSIGNED\t%s\nTITLE\t%s\nLINKS\t%d\n",
				it.ID, it.InstanceID, it.CurrentStepID, it.Priority, it.AssignedAgentID, it.Title, len(it.ExternalLinks))
			if len(it.Tags) > 0 {
				_, _ = fmt.Fprintf(tw, "TAGS\t%s\n", strings.Join(it.Tags, ", "))
			}
			if len(it.BlockedBy) > 0 {
				_, _ = fmt.Fprintf(tw, "BLOCKED_BY\t%s\n", strings.Join(it.BlockedBy, ", "))
			}
			if flag := reviewFlagSummary(it.Fields); flag != "" {
				_, _ = fmt.Fprintf(tw, "REVIEW_FLAGS\t%s\n", flag)
			}
			if err := tw.Flush(); err != nil {
				return err
			}
			for _, l := range it.ExternalLinks {
				if l.Adapter != domain.RuleLinkAdapter || l.ServiceType != domain.LinkTypeBlockedBy {
					continue
				}
				// An item the caller may not read is named without details.
				line, dep := "Depends on: "+l.ExternalID, workItemVM{}
				if _, err := client.DoJSON(c.Context(), http.MethodGet, "/v1/items/"+url.PathEscape(l.ExternalID), nil, &dep); err == nil {
					line += fmt.Sprintf(" (%s, %s)", oneLine(dep.Title, 200), dep.CurrentStepID)
				}
				if _, err := fmt.Fprintln(c.OutOrStdout(), line); err != nil {
					return err
				}
			}
			return nil
		},
	}
}

// reviewFlagSummary is the summary of the review_flags field that Flow sets at
// a hand-in, empty if there is none.
func reviewFlagSummary(fields json.RawMessage) string {
	var f struct {
		ReviewFlags struct {
			Summary string `json:"summary"`
		} `json:"review_flags"`
	}
	if json.Unmarshal(fields, &f) != nil {
		return ""
	}
	return oneLine(f.ReviewFlags.Summary, 200)
}

func newItemsCreateCmd(opts *cliOptions) *cobra.Command {
	var title, desc, descFile, agentID, priority, fieldsInline, fieldsFile, idempotencyKey string
	var dependsOn, tags []string
	var plan planFlags
	cmd := &cobra.Command{
		Use:   "create <instance-id-or-key>",
		Short: "Create a work item in an instance",
		Long: `Create a work item in an instance.

Keep the title plain: no commit prefix such as "fix(acp):", no notes in
brackets, no dates. Use --tag for labels, and --fields '{"due_at":"..."}' for a
due date.

--fields takes a JSON object. In an instance that runs Nexus jobs, the fields
its job names as {{field.NAME}} must be strings: write "90", not 90. See
"flow skills show flow-nexus-jobs".`,
		Example: `  flow items create app-builds --title "Build v1.2.0" --fields '{"ref":"v1.2.0"}'
  flow items create app-sdlc --title "Use the new API" --depends-on wi_1,wi_2
  flow items create app-sdlc --title "Explain sign-in errors" --tag docs --tag security`,
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			resolvedDesc, descSet, err := readTextInput(desc, descFile, c.Flags().Changed("description"), c.Flags().Changed("description-file"), c.InOrStdin())
			if err != nil {
				return err
			}
			fieldsRaw, fieldsSet, err := readJSONInput(fieldsInline, fieldsFile, c.Flags().Changed("fields"), c.Flags().Changed("fields-file"), c.InOrStdin())
			if err != nil {
				return err
			}
			payload := map[string]any{"title": title}
			if descSet {
				payload["description"] = resolvedDesc
			}
			if agentID != "" {
				payload["assigned_agent_id"] = agentID
			}
			if priority != "" {
				payload["priority"] = priority
			}
			if fieldsSet && len(fieldsRaw) > 0 {
				payload["fields"] = fieldsRaw
			}
			if len(tags) > 0 {
				payload["tags"] = tags
			}
			if ids := domain.SplitItemIDs(dependsOn); len(ids) > 0 {
				payload["depends_on"] = ids
			}
			if c.Flags().Changed("idempotency-key") {
				if idempotencyKey == "" {
					return errors.New("--idempotency-key must not be empty")
				}
				payload["idempotency_key"] = idempotencyKey
			}
			if err := plan.placePayload(c, payload); err != nil {
				return err
			}
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var out workItemVM
			raw, err := client.DoJSON(c.Context(), http.MethodPost, "/v1/instances/"+url.PathEscape(args[0])+"/items", payload, &out)
			if err != nil {
				return err
			}
			printWarnings(c, out.Warnings)
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "created %s (%s)\n", out.ID, out.CurrentStepID)
			return err
		},
	}
	cmd.Flags().StringVar(&title, "title", "", "Work item title (required)")
	cmd.Flags().StringVar(&desc, "description", "", "Work item description")
	cmd.Flags().StringVar(&descFile, "description-file", "", "Read description from file (or - for stdin)")
	cmd.Flags().StringVar(&agentID, "agent-id", "", "Assigned agent ID")
	cmd.Flags().StringVar(&priority, "priority", "normal", "Priority (critical, high, normal, low)")
	cmd.Flags().StringVar(&fieldsInline, "fields", "", "JSON object of structured fields")
	cmd.Flags().StringVar(&fieldsFile, "fields-file", "", "Read JSON fields from file (or - for stdin)")
	cmd.Flags().StringSliceVar(&tags, "tag", nil, "Tag, such as docs or security: letters, digits and hyphens, at most 10; repeat it or separate tags with commas")
	cmd.Flags().StringSliceVar(&dependsOn, "depends-on", nil, "ID of a work item this one waits for; repeat it or separate IDs with commas")
	cmd.Flags().StringVar(&idempotencyKey, "idempotency-key", "", "Makes a retry safe: the same key with the same request prints the item created first, and with another request fails (at most 128 bytes, per caller and instance)")
	plan.bindPlace(cmd, false)
	_ = cmd.MarkFlagRequired("title")
	return cmd
}

// printWarnings writes the server's warnings to stderr, also with --json.
func printWarnings(c *cobra.Command, warnings []string) {
	for _, w := range warnings {
		_, _ = fmt.Fprintln(c.ErrOrStderr(), "warning: "+oneLine(w, 300))
	}
}

func newItemsUpdateCmd(opts *cliOptions) *cobra.Command {
	var title, desc, descFile, agentID, fieldsInline, fieldsFile, priority, fieldsPatchInline, fieldsPatchFile, expectedUpdatedAt string
	var dependsOn, noDependsOn, addTags, removeTags, setTags []string
	var plan planFlags
	cmd := &cobra.Command{
		Use:   "update <item-id>",
		Short: "Update a work item's title, description, assignee, priority, tags, fields, dependencies, milestone, bucket or rank",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			resolvedDesc, descSet, err := readTextInput(desc, descFile, c.Flags().Changed("description"), c.Flags().Changed("description-file"), c.InOrStdin())
			if err != nil {
				return err
			}
			fieldsRaw, fieldsSet, err := readJSONInput(fieldsInline, fieldsFile, c.Flags().Changed("fields"), c.Flags().Changed("fields-file"), c.InOrStdin())
			if err != nil {
				return err
			}
			fieldsPatchRaw, fieldsPatchSet, err := readJSONInput(fieldsPatchInline, fieldsPatchFile, c.Flags().Changed("fields-patch"), c.Flags().Changed("fields-patch-file"), c.InOrStdin())
			if err != nil {
				return err
			}
			payload := map[string]any{}
			if c.Flags().Changed("title") {
				payload["title"] = title
			}
			if c.Flags().Changed("priority") {
				payload["priority"] = priority
			}
			if fieldsPatchSet && len(fieldsPatchRaw) > 0 {
				payload["fields_patch"] = fieldsPatchRaw
			}
			if expectedUpdatedAt != "" {
				payload["expected_updated_at"] = expectedUpdatedAt
			}
			if descSet {
				payload["description"] = resolvedDesc
			}
			if c.Flags().Changed("agent-id") {
				payload["assigned_agent_id"] = agentID
			}
			if fieldsSet && len(fieldsRaw) > 0 {
				payload["fields"] = fieldsRaw
			}
			if ids := domain.SplitItemIDs(dependsOn); len(ids) > 0 {
				payload["depends_on"] = ids
			}
			if len(addTags) > 0 {
				payload["add_tags"] = addTags
			}
			if len(removeTags) > 0 {
				payload["remove_tags"] = removeTags
			}
			if c.Flags().Changed("set-tags") {
				payload["tags"] = append([]string{}, setTags...)
			}
			if ids := domain.SplitItemIDs(noDependsOn); len(ids) > 0 {
				payload["remove_depends_on"] = ids
			}
			if err := plan.placePayload(c, payload); err != nil {
				return err
			}
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var out workItemVM
			raw, err := client.DoJSON(c.Context(), http.MethodPatch, "/v1/items/"+url.PathEscape(args[0]), payload, &out)
			if err != nil {
				return err
			}
			printWarnings(c, out.Warnings)
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "updated %s\n", out.ID)
			return err
		},
	}
	cmd.Flags().StringVar(&title, "title", "", "Work item title")
	cmd.Flags().StringVar(&desc, "description", "", "Work item description")
	cmd.Flags().StringVar(&descFile, "description-file", "", "Read description from file (or - for stdin)")
	cmd.Flags().StringVar(&agentID, "agent-id", "", "Assigned agent ID (empty string unassigns)")
	cmd.Flags().StringVar(&fieldsInline, "fields", "", "JSON object of fields")
	cmd.Flags().StringVar(&fieldsFile, "fields-file", "", "Read JSON fields from file (or - for stdin)")
	cmd.Flags().StringVar(&priority, "priority", "", "Priority (critical, high, normal, low)")
	cmd.Flags().StringVar(&fieldsPatchInline, "fields-patch", "", "JSON object merged per key onto existing fields (null deletes a key)")
	cmd.Flags().StringVar(&fieldsPatchFile, "fields-patch-file", "", "Read fields-patch JSON from file (or - for stdin)")
	cmd.Flags().StringVar(&expectedUpdatedAt, "expected-updated-at", "", "Refuse the update (409) unless the item's updated_at equals this RFC3339 timestamp")
	cmd.Flags().StringSliceVar(&addTags, "tag", nil, "Tag to add; repeat it or separate tags with commas")
	cmd.Flags().StringSliceVar(&removeTags, "untag", nil, "Tag to remove; repeat it or separate tags with commas")
	cmd.Flags().StringSliceVar(&setTags, "set-tags", nil, `Replace all tags with these, separated by commas ("" removes them)`)
	cmd.MarkFlagsMutuallyExclusive("set-tags", "tag")
	cmd.MarkFlagsMutuallyExclusive("set-tags", "untag")
	cmd.Flags().StringSliceVar(&dependsOn, "depends-on", nil, "ID of a work item this one waits for, added to those it has; repeat it or separate IDs with commas")
	cmd.Flags().StringSliceVar(&noDependsOn, "no-depends-on", nil, "ID of a work item this one no longer waits for; repeat it or separate IDs with commas")
	plan.bindPlace(cmd, true)
	return cmd
}

func newItemsTransitionCmd(opts *cliOptions) *cobra.Command {
	var transitionID, agentID, roleID, reason, overrideChecks, report, reportFile string
	var overrideWorkCheck bool
	cmd := &cobra.Command{
		Use:   "transition <item-id>",
		Short: "Transition a work item along a transition, named by its ID or its key in the item's template",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			payload := map[string]any{"transition_id": transitionID}
			if agentID != "" {
				payload["actor_agent_id"] = agentID
			}
			if roleID != "" {
				payload["actor_role_id"] = roleID
			}
			if reason != "" {
				payload["reason"] = reason
			}
			if report != "" && reportFile != "" {
				return errors.New("give the report once: --report or --report-file")
			}
			if reportFile != "" {
				body, err := commentBody(c, nil, "", reportFile)
				if err != nil {
					return fmt.Errorf("read --report-file: %w", err)
				}
				report = body
			}
			if report == "" && reportFile == "" {
				body, err := reportFromEnv(c)
				if err != nil {
					return err
				}
				report = body
			}
			if strings.TrimSpace(report) != "" {
				payload["report"] = report
			}
			if overrideWorkCheck {
				payload["override_work_check"] = true
			}
			if c.Flags().Changed("override-checks") {
				payload["override_checks"] = overrideChecks
			}
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var out workItemVM
			raw, err := client.DoJSON(c.Context(), http.MethodPost, "/v1/items/"+url.PathEscape(args[0])+"/transition", payload, &out)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "%s -> %s\n", out.ID, out.CurrentStepID)
			return err
		},
	}
	cmd.Flags().StringVar(&transitionID, "transition", "", "Transition ID or key (required)")
	cmd.Flags().StringVar(&agentID, "agent-id", "", "Actor when the daemon has no authentication; otherwise you are the actor and another name is recorded as on behalf of")
	cmd.Flags().StringVar(&roleID, "role-id", "", "Role for guards on actor.role_id; ignored unless you hold it")
	cmd.Flags().StringVar(&reason, "reason", "", "Reason for transition (required to close an item without publishing)")
	cmd.Flags().StringVar(&report, "report", "", "Markdown report to send with the transition, at most 16 KiB (workers: your final report, with the hand-in)")
	cmd.Flags().StringVar(&reportFile, "report-file", "", "Read the report from a `path`, or from stdin with - (without --report or --report-file, the file named by FLOW_REPORT_FILE is read)")
	cmd.Flags().BoolVar(&overrideWorkCheck, "override-work-check", false, "Skip the check that the item's branch has commits, and new ones if it was sent back (requires --reason; refused for the item's own worker)")
	cmd.Flags().StringVar(&overrideChecks, "override-checks", "", "Merge although checks have not passed, do not exist yet or cannot be read; the value is the `reason`, kept in the audit log (--reason does not count)")
	_ = cmd.MarkFlagRequired("transition")
	return cmd
}

func newItemsHistoryCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "history <item-id>",
		Short: "Show transition history for a work item",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var items []historyVM
			raw, err := client.DoJSON(c.Context(), http.MethodGet, "/v1/items/"+url.PathEscape(args[0])+"/history", nil, &items)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintln(tw, "TIMESTAMP\tTRANSITION\tFROM -> TO\tBY\tREASON")
			var reports []historyVM
			for _, h := range items {
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s -> %s\t%s\t%s\n",
					h.Timestamp.Format(time.RFC3339), h.TransitionID, h.FromStepID, h.ToStepID, actorLabel(h.TriggeredBy, h.OnBehalfOf), oneLine(h.Reason, 40))
				if strings.TrimSpace(h.Report) != "" {
					reports = append(reports, h)
				}
			}
			if err := tw.Flush(); err != nil {
				return err
			}
			for _, h := range reports {
				_, _ = fmt.Fprintf(c.OutOrStdout(), "\nReport with %s (%s, %s):\n%s\n",
					h.TransitionID, actorLabel(h.TriggeredBy, h.OnBehalfOf), h.Timestamp.Format(time.RFC3339), strings.TrimRight(h.Report, "\n"))
			}
			return nil
		},
	}
}

// actorLabel names who acted and, if recorded, whom the client named.
func actorLabel(actor, onBehalfOf string) string {
	if onBehalfOf == "" {
		return actor
	}
	return fmt.Sprintf("%s (on behalf of %s)", actor, onBehalfOf)
}

func newItemsApprovalsCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "approvals <item-id>",
		Short: "List gate approvals/rejections for a work item",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var items []approvalVM
			raw, err := client.DoJSON(c.Context(), http.MethodGet, "/v1/items/"+url.PathEscape(args[0])+"/approvals", nil, &items)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintln(tw, "TIMESTAMP\tSTEP\tAGENT\tDECISION\tCOMMENT")
			for _, a := range items {
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
					a.Timestamp.Format(time.RFC3339), a.StepID, actorLabel(a.AgentID, a.OnBehalfOf), a.Decision, oneLine(a.Comment, 40))
			}
			return tw.Flush()
		},
	}
}

func newItemsLinksCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "links <item-id>",
		Short: "List external forge links attached to a work item",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var links []externalLinkVM
			raw, err := client.DoJSON(c.Context(), http.MethodGet, "/v1/items/"+url.PathEscape(args[0])+"/links", nil, &links)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintln(tw, "ADAPTER\tTYPE\tEXTERNAL_ID\tURL")
			for _, l := range links {
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", l.Adapter, l.ServiceType, l.ExternalID, l.URL)
			}
			return tw.Flush()
		},
	}
}

func newItemsLinkCmd(opts *cliOptions) *cobra.Command {
	var adapter, serviceType, externalID, linkURL string
	cmd := &cobra.Command{
		Use:   "link <item-id>",
		Short: "Link a work item to another one, or to an external forge object",
		Long: `Link a work item to another one, or to an external forge object.

"link <item-id> --adapter flow --type blocked_by|blocks|related|required_approval --external-id <wi_id>"
links two items, also of different instances, and saves the link on both:

  blocked_by         <item-id> waits until <wi_id> is done
  blocks             <wi_id> waits until <item-id> is done
  required_approval  <item-id> waits until the gates of <wi_id> approve it
  related            neither waits

When an item's last open blocker is done, Flow posts it and, if the instance's
runtime config sets auto_start, starts the item or its worker.`,
		Example: `  # wi_1 waits until wi_2 is done
  flow items link wi_1 --adapter flow --type blocked_by --external-id wi_2

  # an issue on GitHub
  flow items link wi_1 --adapter github --type issue --external-id owner/repo#42`,
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var out externalLinkVM
			raw, err := client.DoJSON(c.Context(), http.MethodPost, "/v1/items/"+url.PathEscape(args[0])+"/links", map[string]string{
				"adapter":      adapter,
				"service_type": serviceType,
				"external_id":  externalID,
				"url":          linkURL,
			}, &out)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "linked %s/%s %s -> %s\n", out.Adapter, out.ServiceType, out.ExternalID, out.WorkItemID)
			return err
		},
	}
	cmd.Flags().StringVar(&adapter, "adapter", "", "Adapter name: flow for another work item, or a forge (combine, github)")
	cmd.Flags().StringVar(&serviceType, "type", "", "External service object type (issue, pull_request, branch); with --adapter flow and another item's ID: related, blocks, blocked_by or required_approval")
	cmd.Flags().StringVar(&externalID, "external-id", "", "External identifier (e.g. owner/repo#42); with --adapter flow, the other item's ID")
	cmd.Flags().StringVar(&linkURL, "link-url", "", "Canonical web URL")
	_ = cmd.MarkFlagRequired("adapter")
	_ = cmd.MarkFlagRequired("type")
	_ = cmd.MarkFlagRequired("external-id")
	return cmd
}

func newItemsUnlinkCmd(opts *cliOptions) *cobra.Command {
	var in flowclient.ItemLinkInput
	cmd := &cobra.Command{
		Use:   "unlink <item-id>",
		Short: "Remove a link from a work item (a link between items is removed from both)",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			api, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			if err := api.UnlinkItem(c.Context(), args[0], in); err != nil {
				return err
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "unlinked %s/%s %s from %s\n", in.Adapter, in.ServiceType, in.ExternalID, args[0])
			return err
		},
	}
	cmd.Flags().StringVar(&in.Adapter, "adapter", "", "Adapter name of the link (flow, combine, github)")
	cmd.Flags().StringVar(&in.ServiceType, "type", "", "Type of the link (blocks, blocked_by, related, issue, pull_request, branch)")
	cmd.Flags().StringVar(&in.ExternalID, "external-id", "", "External identifier of the link; with --adapter flow, the other item's ID")
	_ = cmd.MarkFlagRequired("adapter")
	_ = cmd.MarkFlagRequired("type")
	_ = cmd.MarkFlagRequired("external-id")
	return cmd
}

// itemsSyncTimeout is longer than Flow may take to sync Nexus jobs, which
// includes copying their artifacts.
const itemsSyncTimeout = workflow.NexusSyncBudget + 30*time.Second

func newItemsSyncCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "sync <item-id>",
		Short: "Read the item's Nexus jobs or linked GitHub pull request once and reconcile Flow work item state",
		Long: `Read the item's Nexus jobs or linked GitHub pull request once and reconcile
Flow work item state.

An item with Nexus jobs is synced with Nexus: a job that failed to submit is
submitted again under the same ID, every unsettled job is read once, and an
ended job's artifacts and result are posted and its success or failure
transition taken, as its webhook events would have done. Otherwise the linked
GitHub pull request is read.`,
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClientTimeout(c, itemsSyncTimeout)
			if err != nil {
				return err
			}
			var res struct {
				WorkItem     workItemVM `json:"work_item"`
				Transitioned bool       `json:"transitioned"`
				NexusJobs    []struct {
					JobID string `json:"job_id"`
					State string `json:"state"`
				} `json:"nexus_jobs"`
				NexusErrors string `json:"nexus_errors"`
			}
			raw, err := client.DoJSON(c.Context(), http.MethodPost, "/v1/items/"+url.PathEscape(args[0])+"/sync", nil, &res)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			out := c.OutOrStdout()
			if _, err := fmt.Fprintf(out, "synced %s step=%s transitioned=%t\n", res.WorkItem.ID, res.WorkItem.CurrentStepID, res.Transitioned); err != nil {
				return err
			}
			for _, j := range res.NexusJobs {
				if _, err := fmt.Fprintf(out, "nexus job %s state=%s\n", j.JobID, j.State); err != nil {
					return err
				}
			}
			if res.NexusErrors != "" {
				_, err = fmt.Fprintln(c.ErrOrStderr(), "not synced: "+oneLine(res.NexusErrors, 600))
			}
			return err
		},
	}
}

func newItemsUpdatePRCmd(opts *cliOptions) *cobra.Command {
	var dryRun bool
	cmd := &cobra.Command{
		Use:   "update-pr <item-id>",
		Short: "Push the item's public title and body to its linked open GitHub pull request",
		Long: `Push the item's public title and body to its linked open GitHub pull request.

The text comes from the item's pr_title and pr_body fields. Without pr_title the
item title is used; without pr_body the body is the title and work item ID. The
item description is never published.

GitHub keeps the old text in the pull request's edit history; removing it needs
a repository admin on the GitHub web page.`,
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			type prText struct {
				Title string `json:"title"`
				Body  string `json:"body"`
			}
			var res struct {
				Repo    string `json:"repo"`
				Number  int64  `json:"number"`
				Changed bool   `json:"changed"`
				Old     prText `json:"old"`
				New     prText `json:"new"`
			}
			raw, err := client.DoJSON(c.Context(), http.MethodPost, "/v1/items/"+url.PathEscape(args[0])+"/update-pr", map[string]bool{"dry_run": dryRun}, &res)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			out := c.OutOrStdout()
			if !res.Changed {
				_, err = fmt.Fprintf(out, "%s#%d already up to date\n", res.Repo, res.Number)
				return err
			}
			if dryRun {
				_, err = fmt.Fprintf(out, "would update %s#%d\n\n--- old\n%s\n\n%s\n\n+++ new\n%s\n\n%s\n",
					res.Repo, res.Number, res.Old.Title, res.Old.Body, res.New.Title, res.New.Body)
				return err
			}
			_, err = fmt.Fprintf(out, "updated %s#%d\n", res.Repo, res.Number)
			return err
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Show the old and new text without changing the pull request")
	return cmd
}

func newItemsClosePRCmd(opts *cliOptions) *cobra.Command {
	var comment string
	cmd := &cobra.Command{
		Use:   "close-pr <item-id>",
		Short: "Comment on the linked GitHub pull request and close it without merging",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var res struct {
				Repo   string `json:"repo"`
				Number int64  `json:"number"`
			}
			raw, err := client.DoJSON(c.Context(), http.MethodPost, "/v1/items/"+url.PathEscape(args[0])+"/close-pr", map[string]string{"comment": comment}, &res)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "closed %s#%d\n", res.Repo, res.Number)
			return err
		},
	}
	cmd.Flags().StringVar(&comment, "comment", "", "Comment posted publicly on the pull request (required)")
	_ = cmd.MarkFlagRequired("comment")
	return cmd
}

func newItemsAdoptPRCmd(opts *cliOptions) *cobra.Command {
	var title, description, priority string
	cmd := &cobra.Command{
		Use:   "adopt-pr <instance-id-or-key> <pr-number>",
		Short: "Adopt an open upstream pull request Flow did not open (e.g. Dependabot) as a work item at the merge gate",
		Long: `Adopt an open upstream (GitHub) pull request that Flow did not open, such as
one from Dependabot or an outside contributor. Flow creates a work item linked
to it and places it where pull requests wait to merge; no branch is published
and no pull request is opened. Adopting the same pull request again returns
the existing item.

Nothing is approved: review the pull request, then approve its head with
"flow approve <item-id> --commit <sha>" before merging it.`,
		Args: cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			num, err := strconv.ParseInt(strings.TrimPrefix(args[1], "#"), 10, 64)
			if err != nil || num <= 0 {
				return fmt.Errorf("pr-number must be a positive number, got %q", args[1])
			}
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			body := map[string]any{"pr_number": num}
			if title != "" {
				body["title"] = title
			}
			if description != "" {
				body["description"] = description
			}
			if priority != "" {
				body["priority"] = priority
			}
			var res struct {
				WorkItem       workItemVM `json:"work_item"`
				AlreadyAdopted bool       `json:"already_adopted"`
			}
			raw, err := client.DoJSON(c.Context(), http.MethodPost, "/v1/instances/"+url.PathEscape(args[0])+"/adopt-pr", body, &res)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			return writeAdoptedPR(c.OutOrStdout(), res.WorkItem, res.AlreadyAdopted)
		},
	}
	cmd.Flags().StringVar(&title, "title", "", "Work item title (default: the pull request title)")
	cmd.Flags().StringVar(&description, "description", "", "Work item description (default: a summary of the pull request)")
	cmd.Flags().StringVar(&priority, "priority", "", "Priority: critical, high, normal or low")
	return cmd
}

func writeAdoptedPR(out io.Writer, w workItemVM, already bool) error {
	var fields map[string]any
	_ = json.Unmarshal(w.Fields, &fields)
	str := func(k string) string { s, _ := fields[k].(string); return s }
	verb := "adopted"
	if already {
		verb = "already adopted"
	}
	head := str("github_pr_head_sha")
	if head == "" {
		head = "<sha>"
	}
	_, err := fmt.Fprintf(out, "%s as %s\nstep: %s\npr:   %s\nhead: %s\nnext: review the pull request, then run: flow approve %s --commit %s\n",
		verb, w.ID, w.CurrentStepID, str("github_pr_url"), str("github_pr_head_sha"), w.ID, head)
	return err
}

func newApproveCmd() *cobra.Command {
	opts := &cliOptions{}
	cmd := newGateDecisionCmd(opts, true, true)
	opts.bindPersistentFlags(cmd)
	return cmd
}

func newRejectCmd() *cobra.Command {
	opts := &cliOptions{}
	cmd := newGateDecisionCmd(opts, false, false)
	opts.bindPersistentFlags(cmd)
	return cmd
}

// newGateDecisionCmd builds an approve or reject command. withCommit adds
// --commit, for approving a new commit on an open pull request.
func newGateDecisionCmd(opts *cliOptions, approve, withCommit bool) *cobra.Command {
	verb := "approve"
	if !approve {
		verb = "reject"
	}
	var agentID, comment, commentFile, commit, fieldsPatch, fieldsPatchFile, transition, subjectDigest, firstCommit string
	cmd := &cobra.Command{
		Use:   verb + " <item-id>",
		Short: fmt.Sprintf("%s a work item at its current gate step", stringsTitle(verb)),
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			resolvedComment, commentSet, err := readTextInput(comment, commentFile, c.Flags().Changed("comment"), c.Flags().Changed("comment-file"), c.InOrStdin())
			if err != nil {
				return err
			}
			payload := map[string]any{}
			if approve {
				raw, set, err := readJSONInput(fieldsPatch, fieldsPatchFile, c.Flags().Changed("fields-patch"), c.Flags().Changed("fields-patch-file"), c.InOrStdin())
				if err != nil {
					return err
				}
				if set && len(raw) > 0 {
					payload["fields_patch"] = raw
				}
				if transition != "" {
					payload["transition_id"] = transition
				}
				if subjectDigest != "" {
					payload["subject_digest"] = subjectDigest
				}
				if c.Flags().Changed("first-commit") {
					if firstCommit == "" {
						return errors.New("--first-commit is empty")
					}
					payload["first_commit"] = firstCommit
				}
			}
			if agentID != "" {
				payload["agent_id"] = agentID
			}
			if commentSet {
				payload["comment"] = resolvedComment
			}
			// Sent even when empty: an unset shell variable must not turn this
			// into a gate approval.
			approveCommit := c.Flags().Changed("commit")
			if approveCommit {
				payload["commit"] = commit
			}
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var out workItemVM
			raw, err := client.DoJSON(c.Context(), http.MethodPost, "/v1/items/"+url.PathEscape(args[0])+"/"+verb, payload, &out)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			if approveCommit {
				_, err = fmt.Fprintf(c.OutOrStdout(), "approved commit %s for %s (still at %s)\n", out.ApprovedCommit, out.ID, out.CurrentStepID)
				return err
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "%sd %s -> %s\n", verb, out.ID, out.CurrentStepID)
			return err
		},
	}
	cmd.Flags().StringVar(&agentID, "agent-id", "", "Approver when the daemon has no authentication; otherwise you are the approver and another name is recorded as on behalf of")
	cmd.Flags().StringVar(&comment, "comment", "", "Decision comment")
	cmd.Flags().StringVar(&commentFile, "comment-file", "", "Read comment from file (or - for stdin)")
	if approve {
		cmd.Flags().StringVar(&fieldsPatch, "fields-patch", "", `JSON object merged onto the item's fields with the approval, before it advances (null deletes a key), e.g. '{"publish_at":"2026-12-20"}'`)
		cmd.Flags().StringVar(&fieldsPatchFile, "fields-patch-file", "", "Read --fields-patch from file (or - for stdin)")
		cmd.Flags().StringVar(&subjectDigest, "subject-digest", "", "Digest of the exact action you approve, from `flow items gate <item-id>`; needed at a gate that has one")
		cmd.Flags().StringVar(&firstCommit, "first-commit", "", "At a gate that publishes: this full SHA, the reviewed commit, may start the default branch of a new, empty upstream repository")
		cmd.Flags().StringVar(&transition, "transition", "", "Approval transition (ID or key) out of the gate to take once the threshold is met; its guard must pass for you")
	}
	if withCommit {
		cmd.Short = "Approve a work item at its current gate step, or a new commit on its open GitHub pull request"
		cmd.Long = `Approve a work item at its current gate step.

With --commit, approve the current head of the item's open GitHub pull request
instead. Flow only merges an approved commit, so commits pushed after the publish
gate need this. The item keeps its step and nothing is pushed. It fails if
--commit is not the pull request's current head, or for the item's own worker.`
		cmd.Flags().StringVar(&commit, "commit", "", "Approve this full commit SHA, the current head of the item's open GitHub pull request")
	}
	return cmd
}

func stringsTitle(s string) string {
	if s == "" {
		return ""
	}
	return string(s[0]-('a'-'A')) + s[1:]
}

// maxReportBytes is the largest report Flow accepts with a transition.
const maxReportBytes = 16 << 10

// reportFromEnv reads the report from the file FLOW_REPORT_FILE names, the
// fallback when neither --report nor --report-file is given. A missing or
// empty file is skipped with a warning, so the transition still goes through;
// a file over 16 KiB is refused, as Flow refuses it.
func reportFromEnv(c *cobra.Command) (string, error) {
	path := os.Getenv("FLOW_REPORT_FILE")
	if path == "" {
		return "", nil
	}
	b, err := os.ReadFile(path)
	switch {
	case err != nil:
		_, _ = fmt.Fprintf(c.ErrOrStderr(), "warning: FLOW_REPORT_FILE %s not read (%v); transitioning without a report\n", path, err)
		return "", nil
	case strings.TrimSpace(string(b)) == "":
		_, _ = fmt.Fprintf(c.ErrOrStderr(), "warning: FLOW_REPORT_FILE %s is empty; transitioning without a report\n", path)
		return "", nil
	case len(b) > maxReportBytes:
		return "", fmt.Errorf("FLOW_REPORT_FILE %s is %d bytes; a report is at most 16 KiB", path, len(b))
	}
	return string(b), nil
}
