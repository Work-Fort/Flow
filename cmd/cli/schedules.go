// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/spf13/cobra"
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
	var agent, project, instance, name, enabled string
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
			for k, v := range map[string]string{"agent_id": agent, "project_id": project, "instance_id": instance, "name": name, "enabled": enabled} {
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
			_, _ = fmt.Fprintln(tw, "ID\tNAME\tAGENT\tWHEN\tENABLED\tNEXT_RUN\tLAST_FIRED")
			for _, s := range list.Schedules {
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", s.ID, s.Name, s.AgentID, s.when(),
					strconv.FormatBool(s.Enabled), fmtTime(s.NextRunAt), fmtTime(s.LastFiredAt))
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&agent, "agent", "", "Only schedules of this agent")
	cmd.Flags().StringVar(&project, "project", "", "Only schedules of this project ID")
	cmd.Flags().StringVar(&instance, "instance", "", "Only schedules of this instance ID")
	cmd.Flags().StringVar(&name, "name", "", "Only schedules with this name")
	cmd.Flags().StringVar(&enabled, "enabled", "", "Only enabled (true) or disabled (false) schedules")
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
				{"Next run", fmtTime(s.NextRunAt)}, {"Last fired", fmtTime(s.LastFiredAt)},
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
}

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
	if update {
		c.Flags().Bool("enabled", false, "Enable (--enabled) or disable (--enabled=false) the schedule")
	} else {
		c.Flags().BoolVar(&f.disabled, "disabled", false, "Create the schedule disabled")
	}
}

// body returns the settings whose flags were given.
func (f *scheduleFlags) body(c *cobra.Command) (map[string]any, error) {
	body := map[string]any{}
	for flag, key := range map[string]string{
		"name": "name", "prompt": "prompt", "agent": "agent_id", "project": "project_id", "instance": "instance_id", "target": "target",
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
	return body, nil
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
