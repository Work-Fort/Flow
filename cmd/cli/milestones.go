// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

type milestoneVM struct {
	ID          string     `json:"id"`
	Key         string     `json:"key"`
	Name        string     `json:"name"`
	Description string     `json:"description"`
	ScopeType   string     `json:"scope_type"`
	ScopeID     string     `json:"scope_id"`
	Status      string     `json:"status"`
	Position    int        `json:"position"`
	TargetDate  *time.Time `json:"target_date,omitempty"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
}

type milestoneCompletionVM struct {
	Milestone            milestoneVM `json:"milestone"`
	CarryOverMilestoneID string      `json:"carry_over_milestone_id,omitempty"`
	CarriedItems         int         `json:"carried_items"`
	PromotedMilestoneID  string      `json:"promoted_milestone_id,omitempty"`
}

func newMilestonesCmd() *cobra.Command {
	opts := &cliOptions{}
	cmd := &cobra.Command{
		Use:     "milestones",
		Aliases: []string{"milestone"},
		Short:   "Plan work in ordered milestones: active ones above the cutline, planned ones below",
	}
	opts.bindPersistentFlags(cmd)
	cmd.AddCommand(
		newMilestonesListCmd(opts),
		newMilestonesCreateCmd(opts),
		newMilestonesUpdateCmd(opts),
		newMilestonesDeleteCmd(opts),
		newMilestonesActivateCmd(opts),
		newMilestonesCompleteCmd(opts),
		newMilestonesReorderCmd(opts),
		newMilestonesItemsCmd(opts),
		newMilestonesLinkCmd(opts),
		newMilestonesUnlinkCmd(opts),
		newMilestonesLinksCmd(opts),
	)
	return cmd
}

// scopeFlags are --scope and --scope-id, shared by commands that name a scope.
type scopeFlags struct{ scopeType, scopeID string }

func (f *scopeFlags) bind(cmd *cobra.Command, scopeDefault string) {
	cmd.Flags().StringVar(&f.scopeType, "scope", scopeDefault, "Scope type: project, team or org")
	cmd.Flags().StringVar(&f.scopeID, "scope-id", "", "Project ID or key, or team ID (org scopes need none)")
}

func writeMilestones(c *cobra.Command, list []milestoneVM) error {
	tw := newTabWriter(c.OutOrStdout())
	_, _ = fmt.Fprintln(tw, "ID\tKEY\tSTATUS\tPOS\tSCOPE\tNAME")
	for _, m := range list {
		pos := "-"
		if m.Status != "completed" {
			pos = "#" + strconv.Itoa(m.Position)
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s:%s\t%s\n", m.ID, m.Key, m.Status, pos, m.ScopeType, m.ScopeID, oneLine(m.Name, 50))
	}
	return tw.Flush()
}

func newMilestonesListCmd(opts *cliOptions) *cobra.Command {
	var scope scopeFlags
	var status string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List milestones: active (by rank), then planned, then completed",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			q := url.Values{}
			if scope.scopeType != "" {
				q.Set("scope_type", scope.scopeType)
			}
			if scope.scopeID != "" {
				q.Set("scope_id", scope.scopeID)
			}
			if status != "" {
				q.Set("status", status)
			}
			reqPath := "/v1/milestones"
			if enc := q.Encode(); enc != "" {
				reqPath += "?" + enc
			}
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var list []milestoneVM
			raw, err := client.DoJSON(c.Context(), http.MethodGet, reqPath, nil, &list)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			return writeMilestones(c, list)
		},
	}
	scope.bind(cmd, "")
	cmd.Flags().StringVar(&status, "status", "", "Filter by status: active, planned or completed")
	return cmd
}

func newMilestonesCreateCmd(opts *cliOptions) *cobra.Command {
	var scope scopeFlags
	var name, desc, targetDate string
	var active bool
	cmd := &cobra.Command{
		Use:   "create <key>",
		Short: "Create a milestone, last among the scope's planned (or, with --active, active) milestones",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			payload := map[string]any{"key": args[0], "name": name, "scope_type": scope.scopeType}
			if name == "" {
				payload["name"] = args[0]
			}
			if scope.scopeID != "" {
				payload["scope_id"] = scope.scopeID
			}
			if desc != "" {
				payload["description"] = desc
			}
			if active {
				payload["status"] = "active"
			}
			if targetDate != "" {
				t, err := parseDate(targetDate)
				if err != nil {
					return err
				}
				payload["target_date"] = t
			}
			return doMilestone(c, opts, http.MethodPost, "/v1/milestones", payload, "created")
		},
	}
	scope.bind(cmd, "project")
	cmd.Flags().StringVar(&name, "name", "", "Display name (default: the key)")
	cmd.Flags().StringVar(&desc, "description", "", "Description")
	cmd.Flags().StringVar(&targetDate, "target-date", "", "Target date (YYYY-MM-DD or RFC3339)")
	cmd.Flags().BoolVar(&active, "active", false, "Create it active (appended as the lowest-ranked active milestone)")
	return cmd
}

func newMilestonesUpdateCmd(opts *cliOptions) *cobra.Command {
	var key, name, desc, targetDate string
	var clearTarget bool
	cmd := &cobra.Command{
		Use:   "update <milestone-id>",
		Short: "Update a milestone's key, name, description or target date",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			payload := map[string]any{}
			for flag, v := range map[string]string{"key": key, "name": name, "description": desc} {
				if c.Flags().Changed(flag) {
					payload[flag] = v
				}
			}
			if targetDate != "" {
				t, err := parseDate(targetDate)
				if err != nil {
					return err
				}
				payload["target_date"] = t
			}
			if clearTarget {
				payload["clear_target_date"] = true
			}
			return doMilestone(c, opts, http.MethodPatch, "/v1/milestones/"+url.PathEscape(args[0]), payload, "updated")
		},
	}
	cmd.Flags().StringVar(&key, "key", "", "New key")
	cmd.Flags().StringVar(&name, "name", "", "New name")
	cmd.Flags().StringVar(&desc, "description", "", "New description")
	cmd.Flags().StringVar(&targetDate, "target-date", "", "New target date (YYYY-MM-DD or RFC3339)")
	cmd.Flags().BoolVar(&clearTarget, "clear-target-date", false, "Remove the target date")
	return cmd
}

func newMilestonesDeleteCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "delete <milestone-id>",
		Short: "Delete a milestone; its items become unassigned",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			if _, err := client.DoJSON(c.Context(), http.MethodDelete, "/v1/milestones/"+url.PathEscape(args[0]), nil, nil); err != nil {
				return err
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "deleted %s\n", args[0])
			return err
		},
	}
}

func newMilestonesActivateCmd(opts *cliOptions) *cobra.Command {
	var position int
	cmd := &cobra.Command{
		Use:   "activate <milestone-id>",
		Short: "Make a milestone active (above the cutline) without demoting other active milestones",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			payload := map[string]any{}
			if c.Flags().Changed("position") {
				payload["position"] = position
			}
			return doMilestone(c, opts, http.MethodPost, "/v1/milestones/"+url.PathEscape(args[0])+"/activate", payload, "activated")
		},
	}
	cmd.Flags().IntVar(&position, "position", 0, "1-based rank among active milestones (default: last)")
	return cmd
}

func newMilestonesCompleteCmd(opts *cliOptions) *cobra.Command {
	var carryOver string
	var promote, noPromote bool
	cmd := &cobra.Command{
		Use:   "complete <milestone-id>",
		Short: "Complete a milestone, carrying open items to the next milestone",
		Long: "Complete a milestone. Its open items move to the top of --carry-over, by default the next active\n" +
			"milestone of the scope, else the first planned one, else the unassigned backlog. The first planned\n" +
			"milestone is promoted when no active milestone remains, or always with --promote-next, or never\n" +
			"with --no-promote.",
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if promote && noPromote {
				return errors.New("--promote-next and --no-promote are mutually exclusive")
			}
			payload := map[string]any{}
			if carryOver != "" {
				payload["carry_over_milestone_id"] = carryOver
			}
			if promote {
				payload["promote_next"] = true
			}
			if noPromote {
				payload["promote_next"] = false
			}
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var out milestoneCompletionVM
			raw, err := client.DoJSON(c.Context(), http.MethodPost, "/v1/milestones/"+url.PathEscape(args[0])+"/complete", payload, &out)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			dest := out.CarryOverMilestoneID
			if dest == "" {
				dest = "the unassigned backlog"
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "completed %s; carried %d open item(s) to %s\n", out.Milestone.Key, out.CarriedItems, dest)
			if err == nil && out.PromotedMilestoneID != "" {
				_, err = fmt.Fprintf(c.OutOrStdout(), "promoted %s to active\n", out.PromotedMilestoneID)
			}
			return err
		},
	}
	cmd.Flags().StringVar(&carryOver, "carry-over", "", "Milestone ID that receives the open items")
	cmd.Flags().BoolVar(&promote, "promote-next", false, "Always promote the first planned milestone")
	cmd.Flags().BoolVar(&noPromote, "no-promote", false, "Never promote a planned milestone")
	return cmd
}

func newMilestonesReorderCmd(opts *cliOptions) *cobra.Command {
	var scope scopeFlags
	var status string
	cmd := &cobra.Command{
		Use:   "reorder <milestone-id>...",
		Short: "Set the rank order of all active (or planned) milestones of a scope",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			payload := map[string]any{"scope_type": scope.scopeType, "milestone_ids": args}
			if scope.scopeID != "" {
				payload["scope_id"] = scope.scopeID
			}
			if status != "" {
				payload["status"] = status
			}
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var list []milestoneVM
			raw, err := client.DoJSON(c.Context(), http.MethodPost, "/v1/milestones/reorder", payload, &list)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			return writeMilestones(c, list)
		},
	}
	scope.bind(cmd, "project")
	cmd.Flags().StringVar(&status, "status", "", "active or planned (default: the status of the first milestone)")
	return cmd
}

func newMilestonesItemsCmd(opts *cliOptions) *cobra.Command {
	var direct bool
	cmd := &cobra.Command{
		Use:   "items <milestone-id>",
		Short: "List a milestone's work items across instances, by rank, including those of linked milestones",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			path := "/v1/milestones/" + url.PathEscape(args[0]) + "/items"
			if direct {
				path += "?include_linked=false"
			}
			var items []workItemVM
			raw, err := client.DoJSON(c.Context(), http.MethodGet, path, nil, &items)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			return writeItemTable(c, items)
		},
	}
	cmd.Flags().BoolVar(&direct, "direct", false, "List only the milestone's own items, not those of linked milestones")
	return cmd
}

type milestoneLinksVM struct {
	Children []milestoneVM `json:"children"`
	Parents  []milestoneVM `json:"parents"`
}

func writeMilestoneLinks(c *cobra.Command, opts *cliOptions, raw []byte, links milestoneLinksVM) error {
	if opts.JSON {
		return writeJSONBytes(c.OutOrStdout(), raw)
	}
	out := c.OutOrStdout()
	for _, sec := range []struct {
		title string
		list  []milestoneVM
	}{{"Parents", links.Parents}, {"Children", links.Children}} {
		if _, err := fmt.Fprintf(out, "%s:\n", sec.title); err != nil {
			return err
		}
		if len(sec.list) == 0 {
			if _, err := fmt.Fprintln(out, "  (none)"); err != nil {
				return err
			}
			continue
		}
		if err := writeMilestones(c, sec.list); err != nil {
			return err
		}
	}
	return nil
}

func newMilestonesLinkCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "link <parent-id> <child-id>",
		Short: "Link a child milestone (any project, team or org) below a parent; the parent's items roll up the child's",
		Args:  cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var links milestoneLinksVM
			raw, err := client.DoJSON(c.Context(), http.MethodPost, "/v1/milestones/"+url.PathEscape(args[0])+"/links",
				map[string]any{"child_milestone_id": args[1]}, &links)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "linked %s below %s\n", args[1], args[0])
			return err
		},
	}
}

func newMilestonesUnlinkCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "unlink <parent-id> <child-id>",
		Short: "Remove the link of a child milestone below a parent",
		Args:  cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			if _, err := client.DoJSON(c.Context(), http.MethodDelete,
				"/v1/milestones/"+url.PathEscape(args[0])+"/links/"+url.PathEscape(args[1]), nil, nil); err != nil {
				return err
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "unlinked %s from %s\n", args[1], args[0])
			return err
		},
	}
}

func newMilestonesLinksCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "links <milestone-id>",
		Short: "List the milestones linked directly above (parents) and below (children) a milestone",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var links milestoneLinksVM
			raw, err := client.DoJSON(c.Context(), http.MethodGet, "/v1/milestones/"+url.PathEscape(args[0])+"/links", nil, &links)
			if err != nil {
				return err
			}
			return writeMilestoneLinks(c, opts, raw, links)
		},
	}
}

func doMilestone(c *cobra.Command, opts *cliOptions, method, path string, payload any, verb string) error {
	client, err := opts.apiClient(c)
	if err != nil {
		return err
	}
	var out milestoneVM
	raw, err := client.DoJSON(c.Context(), method, path, payload, &out)
	if err != nil {
		return err
	}
	if opts.JSON {
		return writeJSONBytes(c.OutOrStdout(), raw)
	}
	pos := ""
	if out.Status != "completed" {
		pos = " #" + strconv.Itoa(out.Position)
	}
	_, err = fmt.Fprintf(c.OutOrStdout(), "%s %s (%s, %s%s)\n", verb, out.ID, out.Key, out.Status, pos)
	return err
}

func parseDate(s string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("date %q: want YYYY-MM-DD or RFC3339", s)
	}
	return t, nil
}

// planFlags are the planning flags of items create, update and list.
type planFlags struct {
	milestone, bucket, before, after, horizon string
	clearMilestone, icebox, unicebox          bool
	active, includeIcebox                     bool
}

func (f *planFlags) bindPlace(cmd *cobra.Command, update bool) {
	cmd.Flags().StringVar(&f.milestone, "milestone", "", "Plan the item in this milestone (moves it out of the icebox)")
	cmd.Flags().BoolVar(&f.icebox, "icebox", false, "Put the item in the icebox (removes it from its milestone)")
	cmd.Flags().StringVar(&f.bucket, "bucket", "", "Bucket: backlog or icebox")
	cmd.Flags().StringVar(&f.before, "before", "", "Place right before this item of the same milestone and bucket")
	cmd.Flags().StringVar(&f.after, "after", "", "Place right after this item of the same milestone and bucket")
	if update {
		cmd.Flags().BoolVar(&f.clearMilestone, "clear-milestone", false, "Remove the item from its milestone (unassigned backlog)")
		cmd.Flags().BoolVar(&f.unicebox, "unicebox", false, "Take the item out of the icebox (unassigned backlog)")
	}
}

// placePayload adds the placement flags to an item create or update body.
func (f *planFlags) placePayload(c *cobra.Command, payload map[string]any) error {
	n := 0
	for _, set := range []bool{f.icebox, f.unicebox, c.Flags().Changed("bucket")} {
		if set {
			n++
		}
	}
	if n > 1 {
		return errors.New("--icebox, --unicebox and --bucket are mutually exclusive")
	}
	if f.milestone != "" && f.clearMilestone {
		return errors.New("--milestone and --clear-milestone are mutually exclusive")
	}
	if f.before != "" && f.after != "" {
		return errors.New("--before and --after are mutually exclusive")
	}
	switch {
	case f.icebox:
		payload["bucket"] = "icebox"
	case f.unicebox:
		payload["bucket"] = "backlog"
	case c.Flags().Changed("bucket"):
		payload["bucket"] = f.bucket
	}
	if f.milestone != "" {
		payload["milestone_id"] = f.milestone
	}
	if f.clearMilestone {
		payload["milestone_id"] = ""
	}
	if f.before != "" {
		payload["before_item_id"] = f.before
	}
	if f.after != "" {
		payload["after_item_id"] = f.after
	}
	return nil
}

func (f *planFlags) bindList(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.milestone, "milestone", "", "Filter by milestone ID")
	cmd.Flags().StringVar(&f.bucket, "bucket", "", "Filter by bucket: backlog or icebox")
	cmd.Flags().StringVar(&f.horizon, "horizon", "", "Stack band: active, planned, unassigned, icebox or all (default: all but the icebox)")
	cmd.Flags().BoolVar(&f.active, "active", false, "Only items above the active cutline (same as --horizon active)")
	cmd.Flags().BoolVar(&f.includeIcebox, "include-icebox", false, "Add icebox items at the end")
}

func (f *planFlags) listQuery(q url.Values) error {
	if f.active && f.horizon != "" && f.horizon != "active" {
		return errors.New("--active and --horizon are mutually exclusive")
	}
	if f.active {
		q.Set("horizon", "active")
	} else if f.horizon != "" {
		q.Set("horizon", f.horizon)
	}
	if f.milestone != "" {
		q.Set("milestone_id", f.milestone)
	}
	if f.bucket != "" {
		q.Set("bucket", f.bucket)
	}
	if f.includeIcebox {
		q.Set("include_icebox", "true")
	}
	return nil
}

// writeItemTable prints items in order, marking the active cutline: the
// boundary after the last item above it.
func writeItemTable(c *cobra.Command, items []workItemVM) error {
	tw := newTabWriter(c.OutOrStdout())
	_, _ = fmt.Fprintln(tw, "ID\tSTEP\tPRIORITY\tASSIGNED\tHORIZON\tMILESTONE\tTAGS\tTITLE")
	for i, it := range items {
		if i > 0 && items[i-1].Horizon == "active" && it.Horizon != "active" {
			_, _ = fmt.Fprintln(tw, "-- active cutline --\t\t\t\t\t\t\t")
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			it.ID, it.CurrentStepID, it.Priority, it.AssignedAgentID, firstNonEmptyStr(it.Horizon, it.Bucket), it.MilestoneID, strings.Join(it.Tags, ","), oneLine(it.Title, 60))
	}
	return tw.Flush()
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
