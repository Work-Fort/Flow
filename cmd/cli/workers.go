// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"cmp"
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
	WorkItemID      string          `json:"work_item_id"`
	InstanceID      string          `json:"instance_id"`
	Title           string          `json:"title"`
	StepKey         string          `json:"step_key,omitempty"`
	InWorkerSteps   bool            `json:"in_worker_steps"`
	State           string          `json:"state"`
	Live            *workerStatusVM `json:"live,omitempty"`
	InspectError    string          `json:"inspect_error,omitempty"`
	LastEvent       string          `json:"last_event,omitempty"`
	LastEventAt     *time.Time      `json:"last_event_at,omitempty"`
	SpawnedAt       *time.Time      `json:"spawned_at,omitempty"`
	AllowRoot       bool            `json:"allow_root,omitempty"`
	AllowRootReason string          `json:"allow_root_reason,omitempty"`
	LastSpawnError  string          `json:"last_spawn_error,omitempty"`
	SpawnQueue      *workerQueueVM  `json:"spawn_queue,omitempty"`
	LastExitCode    *int            `json:"last_exit_code,omitempty"`
	ExitReason      string          `json:"exit_reason,omitempty"`
	ExitedAt        *time.Time      `json:"exited_at,omitempty"`
	SavedLog        *workerLogVM    `json:"saved_log,omitempty"`
	OperatorStopped bool            `json:"operator_stopped"`
	WaitingBlockers []string        `json:"waiting_for_blockers,omitempty"`
	PendingTeardown bool            `json:"pending_teardown"`
	TeardownWedged  bool            `json:"teardown_wedged,omitempty"`
	TeardownError   string          `json:"teardown_error,omitempty"`

	AgentProvider *workerProviderVM `json:"agent_provider,omitempty"`
}

// workerLogVM describes the saved log of the latest worker.
type workerLogVM struct {
	Available   bool       `json:"available"`
	WorkerEnded string     `json:"worker_ended"`
	SavedAt     *time.Time `json:"saved_at,omitempty"`
	Error       string     `json:"error,omitempty"`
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

	Position     int    `json:"position,omitempty"`
	Waiting      int    `json:"waiting,omitempty"`
	Reason       string `json:"reason,omitempty"`
	SlotPriority int    `json:"slot_priority,omitempty"`
	SlotShare    int    `json:"slot_share,omitempty"`
}

// place is the item's place among the starts that wait for a slot.
func (q *workerQueueVM) place() string {
	if q == nil || q.Position == 0 {
		return ""
	}
	return fmt.Sprintf("%d of %d", q.Position, q.Waiting)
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
			_, _ = fmt.Fprintln(tw, "ITEM\tINSTANCE\tSTEP\tSTATE\tSINCE\tQUEUE\tDETAIL\tTITLE")
			for _, w := range workers {
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
					w.WorkItemID, w.InstanceID, w.StepKey, w.State, ago(w.since()), cmp.Or(w.SpawnQueue.place(), "-"), oneLine(w.detail(), 80), oneLine(w.Title, 50))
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

// waiting reports whether the worker waits for a free VM slot or a provider,
// or for its start to end.
func (w workerVM) waiting() bool {
	return w.SpawnQueue != nil && (w.State == "waiting_for_slot" || w.State == "waiting_for_provider" || w.State == "waiting_for_sign_in" || w.State == "waiting_for_budget" || w.State == "waiting_for_image" || w.State == "start_pending" || w.State == "held")
}

// detail summarizes why a worker is not running.
func (w workerVM) detail() string {
	var parts []string
	if w.OperatorStopped {
		parts = append(parts, "stopped by operator")
	}
	if w.waiting() {
		if w.State == "waiting_for_provider" || w.State == "waiting_for_sign_in" {
			return strings.Join(append(parts, w.SpawnQueue.LastError), "; ")
		}
		if w.State == "waiting_for_budget" || w.State == "waiting_for_image" {
			parts = append(parts, w.SpawnQueue.LastError)
			if at := w.SpawnQueue.NextRetryAt; at != nil {
				parts = append(parts, "retry at "+at.Format(time.RFC3339))
			}
			return strings.Join(parts, "; ")
		}
		if w.State == "start_pending" {
			parts = append(parts, "starting")
			if w.SpawnQueue.Attempts > 0 {
				parts = append(parts, fmt.Sprintf("resumed after a Flow restart; %d attempts", w.SpawnQueue.Attempts))
			}
			if w.SpawnQueue.LastError != "" {
				parts = append(parts, w.SpawnQueue.LastError)
			}
			return strings.Join(parts, "; ")
		}
		if w.SpawnQueue.Reason != "" {
			parts = append(parts, w.SpawnQueue.Reason)
		}
		if w.SpawnQueue.Attempts > 0 || w.SpawnQueue.Reason == "" {
			parts = append(parts, fmt.Sprintf("host at its VM limit; %d attempts", w.SpawnQueue.Attempts))
		}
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
		Long: `Inspect and control a work item's ephemeral worker.

Flow starts a worker when the item enters a worker step. The start is stored
before it runs, so it survives a restart of Flow: while it runs, and after a
restart until Flow has run it again, the worker's state is start_pending. A
worker that was already running when Flow restarted is adopted, not replaced;
anything else the start left behind is removed and the worker is started
afresh. If the item left its worker steps meanwhile, the start is dropped and
its VM and clones are removed. A start that has not ended a few minutes after
it was requested, and does not wait for a free slot (waiting_for_slot) or an
agent provider (waiting_for_provider), gets one notice in the item's notify
channel.`,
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
		Short: "Show a work item's worker state, last exit, saved log and spawn error",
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
			if len(w.WaitingBlockers) > 0 {
				row("BLOCKED", "waiting for blockers: "+strings.Join(w.WaitingBlockers, ", "))
			}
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
			if w.AllowRoot {
				row("ALLOW_ROOT", "true: "+oneLine(w.AllowRootReason, 300))
			}
			if q := w.SpawnQueue; q != nil {
				if q.Position > 0 {
					row("QUEUE", q.place()+": "+q.Reason)
					row("SLOT_PRIORITY", strconv.Itoa(q.SlotPriority))
					row("SLOT_SHARE", map[bool]string{true: strconv.Itoa(q.SlotShare)}[q.SlotShare > 0])
				}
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
			if l := w.SavedLog; l != nil {
				what := strings.TrimSuffix("none: "+oneLine(l.Error, 300), ": ")
				if l.Available {
					what = strings.TrimSpace("saved "+fmtTimeIf(l.SavedAt)) + " (flow items worker logs " + w.WorkItemID + ")"
				}
				row("SAVED_LOG", what)
				row("SAVED_LOG_WORKER", map[string]string{"crashed": "crashed", "normal": "ended normally"}[l.WorkerEnded])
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
		Short: "Print a work item's worker logs (live, or the saved end of the log once the worker is gone)",
		Long: `Print the logs of a work item's worker.

Once the worker is gone, this prints the end of its log as Flow saved it, with
the time on stderr. Only the log of the latest worker is available:

  crashed         the last 200 lines, at most 16 KiB
  ended normally  the last 1000 lines, at most 64 KiB; use --tail to see more
                  than 200. It includes what the worker printed while it was
                  being stopped, unless the runtime failed to stop it or to
                  return the log afterwards. It is deleted 7 days after the
                  item is closed.

If no log was saved, the error says why.`,
		Args: cobra.ExactArgs(1),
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
				what := "worker crashed"
				if resp.Header.Get("X-Flow-Log-Worker-Ended") == "normal" {
					what = "worker ended normally"
				}
				_, _ = fmt.Fprintf(c.ErrOrStderr(), "# %s; showing the end of its log, saved by Flow%s\n", what, at)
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
