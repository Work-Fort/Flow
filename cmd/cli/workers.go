// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// workerStatusVM mirrors the live runtime status inside a worker view.
type workerStatusVM struct {
	VMName       string     `json:"vm_name"`
	VMID         string     `json:"vm_id,omitempty"`
	Node         string     `json:"node,omitempty"`
	State        string     `json:"state"`
	WorkDrive    string     `json:"work_drive,omitempty"`
	SecretsDrive string     `json:"secrets_drive,omitempty"`
	StartedAt    *time.Time `json:"started_at,omitempty"`
	StoppedAt    *time.Time `json:"stopped_at,omitempty"`
}

// workerVM mirrors GET /v1/workers and GET /v1/items/{id}/worker.
type workerVM struct {
	WorkItemID        string          `json:"work_item_id"`
	InstanceID        string          `json:"instance_id"`
	Title             string          `json:"title"`
	StepKey           string          `json:"step_key,omitempty"`
	InWorkerSteps     bool            `json:"in_worker_steps"`
	State             string          `json:"state"`
	Live              *workerStatusVM `json:"live,omitempty"`
	InspectError      string          `json:"inspect_error,omitempty"`
	LastEvent         string          `json:"last_event,omitempty"`
	LastEventAt       *time.Time      `json:"last_event_at,omitempty"`
	SpawnedAt         *time.Time      `json:"spawned_at,omitempty"`
	LastSpawnError    string          `json:"last_spawn_error,omitempty"`
	SpawnQueue        *workerQueueVM  `json:"spawn_queue,omitempty"`
	LastExitCode      *int            `json:"last_exit_code,omitempty"`
	ExitReason        string          `json:"exit_reason,omitempty"`
	ExitedAt          *time.Time      `json:"exited_at,omitempty"`
	CrashLogAvailable bool            `json:"crash_log_available"`
	CrashLogSavedAt   *time.Time      `json:"crash_log_saved_at,omitempty"`
	CrashLogError     string          `json:"crash_log_error,omitempty"`
	OperatorStopped   bool            `json:"operator_stopped"`
	PendingTeardown   bool            `json:"pending_teardown"`
	TeardownWedged    bool            `json:"teardown_wedged,omitempty"`
	TeardownError     string          `json:"teardown_error,omitempty"`

	AgentProvider *workerProviderVM `json:"agent_provider,omitempty"`
}

// workerProviderVM is the agent provider of a local worker.
type workerProviderVM struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

// workerQueueVM describes a worker start that waits for a free VM slot.
type workerQueueVM struct {
	QueuedAt    time.Time  `json:"queued_at"`
	Attempts    int        `json:"attempts"`
	NextRetryAt *time.Time `json:"next_retry_at,omitempty"`
	LastError   string     `json:"last_error,omitempty"`
}

type workerActionVM struct {
	WorkItemID string `json:"work_item_id"`
	Action     string `json:"action"`
	Queued     bool   `json:"queued"`
}

func newWorkersCmd() *cobra.Command {
	opts := &cliOptions{}
	cmd := &cobra.Command{
		Use:   "workers",
		Short: "Inspect ephemeral per-work-item worker runtimes",
	}
	opts.bindPersistentFlags(cmd)
	cmd.AddCommand(newWorkersListCmd(opts))
	return cmd
}

func newWorkersListCmd(opts *cliOptions) *cobra.Command {
	var instanceID string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List workers of work items in worker steps",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			reqPath := "/v1/workers"
			if instanceID != "" {
				reqPath += "?instance_id=" + url.QueryEscape(instanceID)
			}
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var workers []workerVM
			raw, err := client.DoJSON(c.Context(), http.MethodGet, reqPath, nil, &workers)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintln(tw, "ITEM\tINSTANCE\tSTEP\tSTATE\tSINCE\tDETAIL\tTITLE")
			for _, w := range workers {
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
					w.WorkItemID, w.InstanceID, w.StepKey, w.State, ago(w.since()), oneLine(w.detail(), 50), oneLine(w.Title, 50))
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&instanceID, "instance", "", "Only workers of this workflow instance")
	return cmd
}

func (w workerVM) since() *time.Time {
	if w.Live != nil && w.Live.StartedAt != nil && w.State == "running" {
		return w.Live.StartedAt
	}
	if w.waiting() {
		return &w.SpawnQueue.QueuedAt
	}
	return w.LastEventAt
}

// waiting reports whether the worker waits for a free VM slot or a provider.
func (w workerVM) waiting() bool {
	return w.SpawnQueue != nil && (w.State == "waiting_for_slot" || w.State == "waiting_for_provider")
}

// detail summarizes why a worker is not running.
func (w workerVM) detail() string {
	var parts []string
	if w.OperatorStopped {
		parts = append(parts, "stopped by operator")
	}
	if w.waiting() {
		if w.State == "waiting_for_provider" {
			return strings.Join(append(parts, w.SpawnQueue.LastError), "; ")
		}
		parts = append(parts, fmt.Sprintf("host at its VM limit; %d attempts", w.SpawnQueue.Attempts))
		return strings.Join(parts, "; ") // the rest is about earlier workers
	}
	if w.State == "spawn_failed" && w.LastSpawnError != "" {
		parts = append(parts, w.LastSpawnError)
	}
	if w.LastExitCode != nil && w.State != "running" {
		parts = append(parts, "exit "+strconv.Itoa(*w.LastExitCode))
	}
	if w.ExitReason != "" && w.State != "running" {
		parts = append(parts, w.ExitReason)
	}
	if w.PendingTeardown {
		if w.TeardownWedged {
			parts = append(parts, "teardown wedged")
		} else {
			parts = append(parts, "teardown pending")
		}
	}
	if w.InspectError != "" {
		parts = append(parts, "inspect: "+w.InspectError)
	}
	return strings.Join(parts, "; ")
}

func ago(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return time.Since(*t).Round(time.Second).String() + " ago"
}

func fmtTime(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return t.UTC().Format(time.RFC3339)
}

func newItemsWorkerCmd(opts *cliOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "worker",
		Short: "Inspect and control a work item's ephemeral worker",
	}
	cmd.AddCommand(
		newItemsWorkerInspectCmd(opts),
		newItemsWorkerLogsCmd(opts),
		newItemsWorkerActionCmd(opts, "restart", "Replace the worker with a fresh one (removes the old VM and clones first)"),
		newItemsWorkerActionCmd(opts, "stop", "Stop and remove the worker without moving the work item"),
	)
	return cmd
}

func newItemsWorkerInspectCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "inspect <item-id>",
		Short: "Show a work item's worker state, last exit and spawn error",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var w workerVM
			raw, err := client.DoJSON(c.Context(), http.MethodGet, "/v1/items/"+url.PathEscape(args[0])+"/worker", nil, &w)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			row := func(k, v string) {
				if v != "" {
					_, _ = fmt.Fprintf(tw, "%s\t%s\n", k, v)
				}
			}
			row("ITEM", w.WorkItemID)
			row("INSTANCE", w.InstanceID)
			row("TITLE", oneLine(w.Title, 80))
			row("STEP", w.StepKey)
			row("IN_WORKER_STEPS", strconv.FormatBool(w.InWorkerSteps))
			row("STATE", w.State)
			if l := w.Live; l != nil {
				row("VM", strings.TrimSpace(l.VMName+" "+l.VMID))
				row("NODE", l.Node)
				row("DRIVES", strings.TrimSpace(l.WorkDrive+" "+l.SecretsDrive))
				row("STARTED", fmtTime(l.StartedAt))
				if l.StoppedAt != nil {
					row("STOPPED", fmtTime(l.StoppedAt))
				}
			}
			row("LAST_EVENT", strings.TrimSpace(w.LastEvent+" "+fmtTimeIf(w.LastEventAt)))
			if w.SpawnedAt != nil {
				row("SPAWNED", fmtTime(w.SpawnedAt))
			}
			if q := w.SpawnQueue; q != nil {
				row("QUEUED", fmtTime(&q.QueuedAt))
				row("QUEUE_ATTEMPTS", strconv.Itoa(q.Attempts))
				row("NEXT_RETRY", fmtTimeIf(q.NextRetryAt))
				row("QUEUE_ERROR", oneLine(q.LastError, 300))
			}
			if p := w.AgentProvider; p != nil {
				row("AGENT_PROVIDER", p.Name+" ("+p.Status+")")
			}
			row("SPAWN_ERROR", w.LastSpawnError)
			if w.LastExitCode != nil {
				row("EXIT_CODE", strconv.Itoa(*w.LastExitCode))
			}
			row("EXIT_REASON", w.ExitReason)
			if w.ExitedAt != nil {
				row("EXITED", fmtTime(w.ExitedAt))
			}
			if w.CrashLogAvailable {
				at := ""
				if w.CrashLogSavedAt != nil {
					at = " " + fmtTime(w.CrashLogSavedAt)
				}
				row("CRASH_LOG", "saved"+at+" (flow items worker logs "+w.WorkItemID+")")
			} else if w.CrashLogError != "" {
				row("CRASH_LOG", "none: "+oneLine(w.CrashLogError, 300))
			}
			row("OPERATOR_STOPPED", map[bool]string{true: "true"}[w.OperatorStopped])
			if w.PendingTeardown {
				row("TEARDOWN", map[bool]string{true: "wedged", false: "pending"}[w.TeardownWedged])
				row("TEARDOWN_ERROR", w.TeardownError)
			}
			row("INSPECT_ERROR", w.InspectError)
			return tw.Flush()
		},
	}
}

func fmtTimeIf(t *time.Time) string {
	if t == nil {
		return ""
	}
	return fmtTime(t)
}

func newItemsWorkerLogsCmd(opts *cliOptions) *cobra.Command {
	var tail int
	var follow bool
	cmd := &cobra.Command{
		Use:   "logs <item-id>",
		Short: "Print a work item's worker logs (live, or the saved crash log once the worker is gone)",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			q := url.Values{}
			q.Set("tail", strconv.Itoa(tail))
			if follow {
				q.Set("follow", "true")
			}
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			resp, err := client.Stream(c.Context(), "/v1/items/"+url.PathEscape(args[0])+"/worker/logs?"+q.Encode(), "text/plain")
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			if src := resp.Header.Get("X-Flow-Log-Source"); src == "snapshot" {
				at := ""
				if v := resp.Header.Get("X-Flow-Log-Saved-At"); v != "" {
					at = " at " + v
				}
				_, _ = fmt.Fprintf(c.ErrOrStderr(), "# worker is gone; showing the crash log Flow saved%s\n", at)
			}
			n, err := io.Copy(c.OutOrStdout(), resp.Body)
			if err == nil && n == 0 {
				_, _ = fmt.Fprintln(c.ErrOrStderr(), "# no logs were returned by the server")
			}
			return err
		},
	}
	cmd.Flags().IntVar(&tail, "tail", 200, "Number of trailing lines (0 = runtime default)")
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "Keep streaming new output")
	return cmd
}

func newItemsWorkerActionCmd(opts *cliOptions, action, short string) *cobra.Command {
	return &cobra.Command{
		Use:   action + " <item-id>",
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var out workerActionVM
			raw, err := client.DoJSON(c.Context(), http.MethodPost, "/v1/items/"+url.PathEscape(args[0])+"/worker/"+action, nil, &out)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "worker %s queued for %s\n", out.Action, out.WorkItemID)
			return err
		},
	}
}
