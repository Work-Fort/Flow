// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"cmp"
	"context"
	"encoding/json"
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

// workerToolVM mirrors tool_vm in GET /v1/items/{id}/worker.
type workerToolVM struct {
	VMID   string `json:"vm_id,omitempty"`
	VMName string `json:"vm_name"`
	Node   string `json:"node,omitempty"`
	State  string `json:"state"`
	Error  string `json:"error,omitempty"`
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
	ToolVM          *workerToolVM   `json:"tool_vm,omitempty"`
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
	Checkpoint      *checkpointVM   `json:"checkpoint,omitempty"`
	Recovery        *recoveryVM     `json:"recovery,omitempty"`
	WorkSave        *workerSaveVM   `json:"work_save,omitempty"`
	WipBranch       *workerWipVM    `json:"wip_branch,omitempty"`
	OperatorStopped bool            `json:"operator_stopped"`
	StoppedBy       string          `json:"stopped_by,omitempty"`
	StoppedAt       *time.Time      `json:"stopped_at,omitempty"`
	WaitingBlockers []string        `json:"waiting_for_blockers,omitempty"`
	WaitingPerson   string          `json:"waiting_for_person,omitempty"`
	PendingTeardown bool            `json:"pending_teardown"`
	TeardownWedged  bool            `json:"teardown_wedged,omitempty"`
	TeardownError   string          `json:"teardown_error,omitempty"`

	AgentProvider *workerProviderVM `json:"agent_provider,omitempty"`
	Runs          []workerRunVM     `json:"runs,omitempty"`
}

// workerRunVM mirrors one element of runs in GET /v1/items/{id}/worker.
type workerRunVM struct {
	ID        string     `json:"id"`
	SpawnedAt time.Time  `json:"spawned_at"`
	Model     string     `json:"model,omitempty"`
	Outcome   string     `json:"outcome"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
	EndedBy   string     `json:"ended_by,omitempty"`
	ExitCode  *int       `json:"exit_code,omitempty"`
	Reason    string     `json:"reason,omitempty"`
}

func (r workerRunVM) detail() string {
	var parts []string
	if r.EndedBy != "" {
		parts = append(parts, "by "+r.EndedBy)
	}
	if r.ExitCode != nil {
		parts = append(parts, "exit "+strconv.Itoa(*r.ExitCode))
	}
	if r.Reason != "" {
		parts = append(parts, oneLine(r.Reason, 80))
	}
	return cmp.Or(strings.Join(parts, "; "), "-")
}

func writeWorkerRuns(w io.Writer, runs []workerRunVM) error {
	tw := newTabWriter(w)
	_, _ = fmt.Fprintln(tw, "RUN\tSPAWNED\tENDED\tDURATION\tMODEL\tOUTCOME\tDETAIL")
	for i, r := range runs {
		end := time.Now()
		if r.EndedAt != nil {
			end = *r.EndedAt
		}
		_, _ = fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\n", i+1, fmtTime(&r.SpawnedAt), fmtTime(r.EndedAt),
			end.Sub(r.SpawnedAt).Round(time.Second), cmp.Or(r.Model, "-"), r.Outcome, r.detail())
	}
	return tw.Flush()
}

// workerLogVM describes the saved log of the latest worker.
type workerLogVM struct {
	Available   bool       `json:"available"`
	WorkerEnded string     `json:"worker_ended"`
	SavedAt     *time.Time `json:"saved_at,omitempty"`
	Error       string     `json:"error,omitempty"`
}

// checkpointVM mirrors checkpoint in GET /v1/items/{id}/worker.
type checkpointVM struct {
	Status    string     `json:"status"`
	Branch    string     `json:"branch,omitempty"`
	CommitSHA string     `json:"commit_sha,omitempty"`
	Reason    string     `json:"reason,omitempty"`
	SavedAt   *time.Time `json:"saved_at,omitempty"`
}

// recoveryVM mirrors recovery in GET /v1/items/{id}/worker.
type recoveryVM struct {
	Branch    string     `json:"branch"`
	CommitSHA string     `json:"commit_sha"`
	SavedAt   *time.Time `json:"saved_at,omitempty"`
}

// workerSaveVM says whether an operator-stopped worker pushed its unpushed work.
type workerSaveVM struct {
	StopID string     `json:"stop_id"`
	Branch string     `json:"branch"`
	Pushed bool       `json:"pushed"`
	Commit string     `json:"commit,omitempty"`
	Error  string     `json:"error,omitempty"`
	At     *time.Time `json:"at,omitempty"`
}

// String claims that work was saved only if Flow saw the push.
func (s *workerSaveVM) String() string {
	var out string
	switch {
	case s.Pushed:
		out = fmt.Sprintf("work saved to %s at %s", s.Branch, s.Commit)
	case s.Error != "":
		out = fmt.Sprintf("Flow could not confirm a push to %s", s.Branch)
	case s.Commit != "":
		out = fmt.Sprintf("no new push to %s, which is still at %s from before the stop", s.Branch, s.Commit)
	default:
		out = fmt.Sprintf("no push to %s; anything the worker had not pushed is lost", s.Branch)
	}
	if s.Error != "" {
		out += ": " + oneLine(s.Error, 300)
	}
	return out
}

// workerWipVM is an item's wip branch in Combine.
type workerWipVM struct {
	Repo   string `json:"repo"`
	Name   string `json:"name"`
	Commit string `json:"commit,omitempty"`
	Error  string `json:"error,omitempty"`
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

	StopID       string `json:"stop_id,omitempty"`
	WipBranch    string `json:"wip_branch,omitempty"`
	StopGraceSec int    `json:"stop_grace_sec,omitempty"`
	// WorkSave is what the CLI read after the stop.
	WorkSave *workerSaveVM `json:"work_save,omitempty"`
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
	return w.SpawnQueue != nil && (w.State == "waiting_for_slot" || w.State == "waiting_for_provider" || w.State == "waiting_for_sign_in" || w.State == "waiting_for_budget" || w.State == "waiting_for_image" || w.State == "waiting_for_runtime" || w.State == "start_pending" || w.State == "held")
}

// detail summarizes why a worker is not running.
func (w workerVM) detail() string {
	var parts []string
	if w.OperatorStopped {
		stop := "stopped by " + cmp.Or(w.StoppedBy, "operator")
		if w.StoppedAt != nil {
			stop += " at " + fmtTime(w.StoppedAt)
		}
		parts = append(parts, stop)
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
		if w.State == "waiting_for_runtime" {
			return strings.Join(append(parts, w.SpawnQueue.Reason, fmt.Sprintf("%d attempts", w.SpawnQueue.Attempts), w.SpawnQueue.LastError), "; ")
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
	if w.State == "waiting_for_person" {
		return strings.Join(append(parts, "assigned to "+w.WaitingPerson), "; ") // the rest is about earlier workers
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
		newItemsWorkerRunsCmd(opts),
		newItemsWorkerLogsCmd(opts),
		newItemsWorkerActionCmd(opts, "restart", "Replace the worker with a fresh one (removes the old VM and clones first)", `Replace the worker with a fresh one.

The old worker gets the same time as on "stop" to push its unpushed work to
wip/<item-id>. The command does not wait for that; "inspect" shows the outcome
as LAST_STOP and the branch as WIP_BRANCH. The new worker starts in a fresh
clone.`),
		newItemsWorkerActionCmd(opts, "stop", "Stop and remove the worker without moving the work item", `Stop and remove the worker without moving the work item.

The worker is asked to stop and gets time (90 seconds, unless the daemon's
--worker-stop-grace says otherwise) to push its unpushed work to wip/<item-id>
before it is killed. The command waits for the stop and says that the work was
saved only if Flow saw that branch change in Combine. With --no-wait, or if the
command is interrupted, the stop goes on and "inspect" shows the outcome.`),
	)
	return cmd
}

func newItemsWorkerInspectCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "inspect <item-id>",
		Short: "Show a work item's worker state, last exit, saved log, spawn error and runs",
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
			if w.WaitingPerson != "" {
				row("ASSIGNED", w.WaitingPerson+" (a person, so no worker starts)")
			}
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
			if v := w.ToolVM; v != nil {
				row("TOOL_VM", strings.Join(strings.Fields(v.VMName+" "+v.VMID+" "+v.State), " "))
				row("TOOL_VM_NODE", v.Node)
				row("TOOL_VM_ERROR", oneLine(v.Error, 300))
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
				if q.Position == 0 {
					row("QUEUE", q.Reason)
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
			if c := w.Checkpoint; c != nil {
				row("CHECKPOINT", strings.TrimSuffix(c.Status+": "+oneLine(c.Reason, 300), ": "))
			}
			if r := w.Recovery; r != nil {
				row("RECOVERY", r.Branch+" "+r.CommitSHA)
			}
			if l := w.SavedLog; l != nil {
				what := strings.TrimSuffix("none: "+oneLine(l.Error, 300), ": ")
				if l.Available {
					what = strings.TrimSpace("saved "+fmtTimeIf(l.SavedAt)) + " (flow items worker logs " + w.WorkItemID + ")"
				}
				row("SAVED_LOG", what)
				row("SAVED_LOG_WORKER", map[string]string{"crashed": "crashed", "normal": "ended normally"}[l.WorkerEnded])
			}
			if b := w.WipBranch; b != nil {
				row("WIP_BRANCH", strings.TrimSpace(b.Name+" "+b.Commit)+" ("+b.Repo+")")
				row("WIP_BRANCH_ERROR", oneLine(b.Error, 300))
			}
			if s := w.WorkSave; s != nil {
				row("LAST_STOP", strings.TrimSpace(fmtTimeIf(s.At)+" "+s.String()))
			}
			row("OPERATOR_STOPPED", map[bool]string{true: "true"}[w.OperatorStopped])
			row("STOPPED_BY", w.StoppedBy)
			row("STOPPED_AT", fmtTimeIf(w.StoppedAt))
			if w.PendingTeardown {
				row("TEARDOWN", map[bool]string{true: "wedged", false: "pending"}[w.TeardownWedged])
				row("TEARDOWN_ERROR", w.TeardownError)
			}
			row("INSPECT_ERROR", w.InspectError)
			if err := tw.Flush(); err != nil || len(w.Runs) == 0 {
				return err
			}
			_, _ = fmt.Fprintln(c.OutOrStdout())
			return writeWorkerRuns(c.OutOrStdout(), w.Runs)
		},
	}
}

func newItemsWorkerRunsCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "runs <item-id>",
		Short: "List every worker run of a work item: start, end, model and outcome",
		Long: `List every worker run of a work item, oldest first.

Flow keeps one record per worker start for as long as the item exists.
OUTCOME is one of:

  pending    the worker is being started, or waits to be started again
  running    the worker has not ended
  handed_in  the item moved on out of its worker steps
  withdrawn  the item left its worker steps without a hand-in, for example
             back to triage
  stopped    an operator stopped or restarted the worker
  timeout    the worker reached a time limit
  crashed    the worker ended or vanished while the item still needed it
  failed     the worker could not be started
  unknown    Flow did not see how the worker ended

ENDED is the time of the hand-in, of the stop request or of the crash. MODEL is
"-" if Flow did not choose the model.`,
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var w struct {
				Runs json.RawMessage `json:"runs"`
			}
			if _, err := client.DoJSON(c.Context(), http.MethodGet, "/v1/items/"+url.PathEscape(args[0])+"/worker", nil, &w); err != nil {
				return err
			}
			if len(w.Runs) == 0 {
				w.Runs = json.RawMessage("[]")
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), w.Runs)
			}
			var runs []workerRunVM
			if err := json.Unmarshal(w.Runs, &runs); err != nil {
				return err
			}
			return writeWorkerRuns(c.OutOrStdout(), runs)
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

func newItemsWorkerActionCmd(opts *cliOptions, action, short, long string) *cobra.Command {
	var noWait bool
	cmd := &cobra.Command{
		Use:   action + " <item-id>",
		Short: short,
		Long:  long,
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
			// Older daemons send no stop ID.
			wait := action == "stop" && !noWait && out.StopID != ""
			if !opts.JSON {
				_, _ = fmt.Fprintf(c.OutOrStdout(), "worker %s queued for %s\n", out.Action, out.WorkItemID)
			}
			var outcome string
			if wait {
				_, _ = fmt.Fprintf(c.ErrOrStderr(), "# waiting for the worker to stop; it has %ds to push unpushed work to %s\n", out.StopGraceSec, out.WipBranch)
				outcome = awaitWorkerStop(c.Context(), &out, func(ctx context.Context) (w workerVM, err error) {
					_, err = client.DoJSON(ctx, http.MethodGet, "/v1/items/"+url.PathEscape(args[0])+"/worker", nil, &w)
					return w, err
				})
				if raw, err = json.Marshal(out); err != nil {
					return err
				}
			}
			switch {
			case opts.JSON:
				if err := writeJSONBytes(c.OutOrStdout(), raw); err != nil {
					return err
				}
				if wait && out.WorkSave == nil {
					_, _ = fmt.Fprintln(c.ErrOrStderr(), "# "+outcome)
				}
			case wait:
				_, _ = fmt.Fprintln(c.OutOrStdout(), outcome)
			}
			return nil
		},
	}
	if action == "stop" {
		cmd.Flags().BoolVar(&noWait, "no-wait", false, "Return at once instead of waiting until the worker has stopped")
	}
	return cmd
}

var (
	workerStopPoll = time.Second
	// workerStopSlack is how much longer than its grace period a stop may take
	// before the CLI no longer waits: Flow also reads logs and branches.
	workerStopSlack = time.Minute
)

// awaitWorkerStop waits for the outcome of a stop, sets out.WorkSave to it and
// describes it.
func awaitWorkerStop(ctx context.Context, out *workerActionVM, inspect func(context.Context) (workerVM, error)) string {
	later := "check later with: flow items worker inspect " + out.WorkItemID
	ctx, cancel := context.WithTimeout(ctx, time.Duration(out.StopGraceSec)*time.Second+workerStopSlack)
	defer cancel()
	failures, gone := 0, 0
	for {
		w, err := inspect(ctx)
		switch {
		case ctx.Err() != nil:
			return "the worker has not stopped yet; " + later
		case err != nil:
			gone = 0
			if failures++; failures == 3 {
				return fmt.Sprintf("the stop goes on, but its outcome could not be read (%v); %s", err, later)
			}
		case w.WorkSave != nil && w.WorkSave.StopID == out.StopID:
			out.WorkSave = w.WorkSave
			return w.WorkSave.String()
		case !w.PendingTeardown:
			// The outcome is stored before the removal ends, but one answer can
			// have been put together in between.
			failures = 0
			if gone++; gone == 2 {
				return "Flow found no running worker to stop, so nothing was saved"
			}
		default:
			failures, gone = 0, 0
		}
		select {
		case <-ctx.Done():
			return "the worker has not stopped yet; " + later
		case <-time.After(workerStopPoll):
		}
	}
}
