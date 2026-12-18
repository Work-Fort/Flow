// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	flowclient "github.com/Work-Fort/Flow/pkg/client"
)

const schedulesPath = "/v1/schedules"

// scheduleVM mirrors a schedule of GET /v1/schedules.
type scheduleVM struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	AgentID     string            `json:"agent_id"`
	ProjectID   string            `json:"project_id"`
	InstanceID  string            `json:"instance_id"`
	CronExpr    string            `json:"cron_expr"`
	Interval    string            `json:"interval"`
	RunAt       *time.Time        `json:"run_at"`
	Prompt      string            `json:"prompt"`
	Target      string            `json:"target"`
	Enabled     bool              `json:"enabled"`
	NextRunAt   *time.Time        `json:"next_run_at"`
	LastFiredAt *time.Time        `json:"last_fired_at"`
	Labels      map[string]string `json:"labels"`
	// WorkItem is the work item every run creates.
	WorkItem     *flowclient.ScheduleWorkItem `json:"work_item"`
	WorkItemID   string                       `json:"work_item_id"`
	OnlyInStepID string                       `json:"only_in_step_id"`
}

// item says what the schedule does with work items: "" for nothing.
func (s *scheduleVM) item() string {
	switch {
	case s.WorkItemID != "" && s.OnlyInStepID != "":
		return s.WorkItemID + " (at " + s.OnlyInStepID + ")"
	case s.WorkItemID != "":
		return s.WorkItemID
	case s.WorkItem != nil:
		return "new: " + s.WorkItem.Title
	}
	return ""
}

func (s *scheduleVM) when() string {
	switch {
	case s.CronExpr != "":
		return "cron " + s.CronExpr
	case s.Interval != "":
		return "every " + s.Interval
	case s.RunAt != nil:
		return "at " + fmtTime(s.RunAt)
	}
	return "-"
}

func newSchedulesCmd() *cobra.Command {
	opts := &cliOptions{}
	cmd := &cobra.Command{
		Use:   "schedules",
		Short: "Manage heartbeat schedules that wake agents",
	}
	opts.bindPersistentFlags(cmd)
	cmd.AddCommand(newSchedulesListCmd(opts), newSchedulesGetCmd(opts), newSchedulesCreateCmd(opts),
		newSchedulesUpdateCmd(opts), newSchedulesDeleteCmd(opts))
	return cmd
}

func newSchedulesListCmd(opts *cliOptions) *cobra.Command {
	var agent, project, instance, name, enabled, item string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List schedules",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			q := url.Values{}
			for k, v := range map[string]string{"agent_id": agent, "project_id": project, "instance_id": instance, "name": name, "enabled": enabled, "work_item_id": item} {
				if v != "" {
					q.Set(k, v)
				}
			}
			path := schedulesPath
			if len(q) > 0 {
				path += "?" + q.Encode()
			}
			var list struct {
				Schedules []scheduleVM `json:"schedules"`
			}
			raw, err := client.DoJSON(c.Context(), http.MethodGet, path, nil, &list)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintln(tw, "ID\tNAME\tAGENT\tWHEN\tENABLED\tNEXT_RUN\tLAST_FIRED\tWORK_ITEM")
			for _, s := range list.Schedules {
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", s.ID, s.Name, s.AgentID, s.when(),
					strconv.FormatBool(s.Enabled), fmtTime(s.NextRunAt), fmtTime(s.LastFiredAt), dash(s.item()))
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&agent, "agent", "", "Only schedules of this agent")
	cmd.Flags().StringVar(&project, "project", "", "Only schedules of this project ID")
	cmd.Flags().StringVar(&instance, "instance", "", "Only schedules of this instance ID")
	cmd.Flags().StringVar(&name, "name", "", "Only schedules with this name")
	cmd.Flags().StringVar(&enabled, "enabled", "", "Only enabled (true) or disabled (false) schedules")
	cmd.Flags().StringVar(&item, "item", "", "Only schedules bound to this work item ID")
	return cmd
}

func newSchedulesGetCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "get <id>",
		Short: "Show a schedule",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var s scheduleVM
			raw, err := client.DoJSON(c.Context(), http.MethodGet, schedulesPath+"/"+url.PathEscape(args[0]), nil, &s)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			for _, row := range [][2]string{
				{"ID", s.ID}, {"Name", s.Name}, {"Agent", s.AgentID}, {"Project", s.ProjectID}, {"Instance", s.InstanceID},
				{"When", s.when()}, {"Prompt", s.Prompt}, {"Target", s.Target}, {"Enabled", strconv.FormatBool(s.Enabled)},
				{"Next run", fmtTime(s.NextRunAt)}, {"Last fired", fmtTime(s.LastFiredAt)}, {"Work item", dash(s.item())},
			} {
				_, _ = fmt.Fprintf(tw, "%s:\t%s\n", row[0], row[1])
			}
			return tw.Flush()
		},
	}
}

// scheduleFlags are the settings that create and update share.
type scheduleFlags struct {
	name, cron, every, at, prompt, agent, project, instance, target string
	disabled                                                        bool
	// Binding to a work item.
	item, onlyInStep string
	// The work item every run creates.
	wiTitle, wiDescription, wiInstance, wiPriority, wiAssignee, wiFields string
	skipIfOpen, clearWorkItem                                            bool
}

// workItemFlags are the flags of the work item every run creates.
var workItemFlags = []string{"work-item-title", "work-item-description", "work-item-instance", "work-item-priority",
	"work-item-assignee", "work-item-fields", "skip-if-open"}

func (f *scheduleFlags) bind(c *cobra.Command, update bool) {
	c.Flags().StringVar(&f.name, "name", "", "Schedule name")
	c.Flags().StringVar(&f.cron, "cron", "", "5-field cron expression in UTC, e.g. \"*/15 * * * *\"")
	c.Flags().StringVar(&f.every, "every", "", "Interval, e.g. 90s, 15m or 1h")
	c.Flags().StringVar(&f.at, "at", "", "Fire once at this RFC 3339 time")
	c.Flags().StringVar(&f.prompt, "prompt", "", "Text of the turn the wake starts")
	c.Flags().StringVar(&f.agent, "agent", "", "Agent to wake (default: you)")
	c.Flags().StringVar(&f.project, "project", "", "Project ID the schedule belongs to")
	c.Flags().StringVar(&f.instance, "instance", "", "Workflow instance ID the schedule belongs to")
	c.Flags().StringVar(&f.target, "target", "", "Delivery target; an http(s) URL also receives signed schedule.fired webhooks")
	c.Flags().StringVar(&f.item, "item", "", "Bind the schedule to this work item ID: it fires for the item and is cancelled when the item closes")
	c.Flags().StringVar(&f.onlyInStep, "only-in-step", "", "With --item: only while the item is at this step ID; cancelled when it leaves")
	c.Flags().StringVar(&f.wiTitle, "work-item-title", "", "Create a work item with this title on every run (may use {{schedule.name}}, {{date}}, {{time}}, {{fired_at}})")
	c.Flags().StringVar(&f.wiDescription, "work-item-description", "", "Description of the work item every run creates")
	c.Flags().StringVar(&f.wiInstance, "work-item-instance", "", "Instance ID the work items are created in (default: --instance)")
	c.Flags().StringVar(&f.wiPriority, "work-item-priority", "", "Priority of the work items: critical, high, normal (default) or low")
	c.Flags().StringVar(&f.wiAssignee, "work-item-assignee", "", "Assignee of the work items (default: the schedule's agent)")
	c.Flags().StringVar(&f.wiFields, "work-item-fields", "", "JSON object of fields set on the work items")
	c.Flags().BoolVar(&f.skipIfOpen, "skip-if-open", false, "Skip a run while a work item an earlier run created is still open")
	if update {
		c.Flags().Bool("enabled", false, "Enable (--enabled) or disable (--enabled=false) the schedule")
		c.Flags().BoolVar(&f.clearWorkItem, "clear-work-item", false, "Stop creating work items")
	} else {
		c.Flags().BoolVar(&f.disabled, "disabled", false, "Create the schedule disabled")
	}
}

// body returns the settings whose flags were given.
func (f *scheduleFlags) body(c *cobra.Command) (map[string]any, error) {
	body := map[string]any{}
	for flag, key := range map[string]string{
		"name": "name", "prompt": "prompt", "agent": "agent_id", "project": "project_id", "instance": "instance_id", "target": "target",
		"item": "work_item_id", "only-in-step": "only_in_step_id",
	} {
		if c.Flags().Changed(flag) {
			v, _ := c.Flags().GetString(flag)
			body[key] = v
		}
	}
	timing := 0
	if c.Flags().Changed("cron") {
		body["cron_expr"], timing = f.cron, timing+1
	}
	if c.Flags().Changed("every") {
		if _, err := time.ParseDuration(f.every); err != nil {
			return nil, fmt.Errorf("--every: %w", err)
		}
		body["interval"], timing = f.every, timing+1
	}
	if c.Flags().Changed("at") {
		t, err := time.Parse(time.RFC3339, f.at)
		if err != nil {
			return nil, fmt.Errorf("--at: %w", err)
		}
		body["run_at"], timing = t.UTC().Format(time.RFC3339Nano), timing+1
	}
	if timing > 1 {
		return nil, errors.New("give only one of --cron, --every and --at")
	}
	if c.Flags().Changed("enabled") {
		v, _ := c.Flags().GetBool("enabled")
		body["enabled"] = v
	}
	if f.disabled {
		body["enabled"] = false
	}
	if f.clearWorkItem {
		body["clear_work_item"] = true
	}
	return body, nil
}

// workItemChanged reports whether a flag of the created work item was given.
func workItemChanged(c *cobra.Command) bool {
	for _, name := range workItemFlags {
		if c.Flags().Changed(name) {
			return true
		}
	}
	return false
}

// workItem applies the given work item flags onto base (nil: none yet).
func (f *scheduleFlags) workItem(c *cobra.Command, base *flowclient.ScheduleWorkItem) (*flowclient.ScheduleWorkItem, error) {
	wi := &flowclient.ScheduleWorkItem{}
	if base != nil {
		*wi = *base
	}
	ch := c.Flags().Changed
	if ch("work-item-title") {
		wi.Title = f.wiTitle
	}
	if ch("work-item-description") {
		wi.Description = f.wiDescription
	}
	if ch("work-item-instance") {
		wi.InstanceID = f.wiInstance
	}
	if ch("work-item-priority") {
		wi.Priority = f.wiPriority
	}
	if ch("work-item-assignee") {
		wi.AssignedTo = f.wiAssignee
	}
	if ch("skip-if-open") {
		wi.SkipIfOpen = f.skipIfOpen
	}
	if ch("work-item-fields") {
		wi.Fields = nil
		if err := json.Unmarshal([]byte(f.wiFields), &wi.Fields); err != nil {
			return nil, fmt.Errorf("--work-item-fields must be a JSON object: %w", err)
		}
	}
	if wi.Title == "" {
		return nil, errors.New("--work-item-title is required to create work items")
	}
	return wi, nil
}

func writeSchedule(c *cobra.Command, opts *cliOptions, method, path string, body any, done string) error {
	client, err := opts.apiClient(c)
	if err != nil {
		return err
	}
	var s scheduleVM
	raw, err := client.DoJSON(c.Context(), method, path, body, &s)
	if err != nil {
		return err
	}
	if opts.JSON {
		return writeJSONBytes(c.OutOrStdout(), raw)
	}
	_, err = fmt.Fprintf(c.OutOrStdout(), "%s %s (%s), next run %s\n", done, s.ID, s.when(), fmtTime(s.NextRunAt))
	return err
}

func newSchedulesCreateCmd(opts *cliOptions) *cobra.Command {
	f := &scheduleFlags{}
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a schedule (one of --cron, --every and --at)",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			body, err := f.body(c)
			if err != nil {
				return err
			}
			if _, ok := body["cron_expr"]; !ok && body["interval"] == nil && body["run_at"] == nil {
				return errors.New("give one of --cron, --every and --at")
			}
			if workItemChanged(c) {
				if body["work_item"], err = f.workItem(c, nil); err != nil {
					return err
				}
			}
			return writeSchedule(c, opts, http.MethodPost, schedulesPath, body, "Created")
		},
	}
	f.bind(cmd, false)
	return cmd
}

func newSchedulesUpdateCmd(opts *cliOptions) *cobra.Command {
	f := &scheduleFlags{}
	cmd := &cobra.Command{
		Use:   "update <id>",
		Short: "Change a schedule; --cron, --every or --at replaces its timing",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			body, err := f.body(c)
			if err != nil {
				return err
			}
			if workItemChanged(c) {
				if f.clearWorkItem {
					return errors.New("--clear-work-item cannot be combined with work item flags")
				}
				// The work item settings are replaced as a whole: start
				// from the current ones.
				client, err := opts.apiClient(c)
				if err != nil {
					return err
				}
				var cur scheduleVM
				if _, err := client.DoJSON(c.Context(), http.MethodGet, schedulesPath+"/"+url.PathEscape(args[0]), nil, &cur); err != nil {
					return err
				}
				if body["work_item"], err = f.workItem(c, cur.WorkItem); err != nil {
					return err
				}
			}
			if len(body) == 0 {
				return errors.New("nothing to change")
			}
			return writeSchedule(c, opts, http.MethodPatch, schedulesPath+"/"+url.PathEscape(args[0]), body, "Updated")
		},
	}
	f.bind(cmd, true)
	return cmd
}

func newSchedulesDeleteCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "delete <id>",
		Short: "Delete a schedule",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			if _, err := client.DoJSON(c.Context(), http.MethodDelete, schedulesPath+"/"+url.PathEscape(args[0]), nil, nil); err != nil {
				return err
			}
			if opts.JSON {
				return nil
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "Deleted %s\n", args[0])
			return err
		},
	}
}

// dash is s, or "-" when it is empty.
func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
