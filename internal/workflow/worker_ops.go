// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Worker liveness defaults.
const (
	DefaultWorkerLivenessInterval = 30 * time.Second
	DefaultWorkerSpawnGrace       = 2 * time.Minute
)

// Crash log snapshot bounds: the last crashLogTailLines lines, at most
// crashLogMaxBytes bytes.
const (
	crashLogTailLines = 200
	crashLogMaxBytes  = 16 << 10
)

// workerNoticeTimeout bounds one chat post.
const workerNoticeTimeout = 15 * time.Second

// Log sources reported by ItemWorkerLogs.
const (
	WorkerLogSourceLive     = "live"
	WorkerLogSourceSnapshot = "snapshot"
)

// Reasons recorded in a death record's log_error when there is no log tail.
const (
	logReasonEmpty    = "the runtime returned an empty log"
	logReasonNotFound = "the worker no longer existed when Flow asked for its logs"
)

// WithWorkerLiveness sets the liveness sweep period (<= 0 disables the
// periodic sweep; runtime events still trigger checks) and the grace period
// after a spawn during which the sweep leaves a worker alone.
func (s *Service) WithWorkerLiveness(interval, spawnGrace time.Duration) *Service {
	if s.workers == nil {
		return s
	}
	s.workers.livenessInterval = max(interval, 0)
	if spawnGrace >= 0 {
		s.workers.spawnGrace = spawnGrace
	}
	return s
}

// workerHistory summarizes one work item's worker lifecycle audit events.
// The audit trail is the dedup state: the liveness sweep only acts on a
// worker whose latest lifecycle event is worker_spawned, and records
// worker_exited/worker_reaped before it notifies, so neither a repeat sweep
// nor a daemon restart notifies twice for the same spawn.
type workerHistory struct {
	latest      *domain.AuditEvent
	spawned     *domain.AuditEvent // latest worker_spawned
	spawnFailed *domain.AuditEvent // latest worker_spawn_failed
	death       *domain.AuditEvent // latest worker_exited / worker_reaped / worker_preempted
	// deadSinceSpawn and stopped, the latest worker_stopped, describe the
	// current generation.
	deadSinceSpawn bool
	stopped        *domain.AuditEvent
	// crashed means that death is about the latest spawned worker, also when a
	// restart was requested since.
	crashed bool
	// up means that the latest spawned worker has not ended, as far as Flow
	// knows, so it uses a VM slot.
	up bool
	// workSave is the latest worker_work_save, of whichever worker.
	workSave *domain.AuditEvent
}

func (h *workerHistory) add(e *domain.AuditEvent) {
	h.latest = e
	switch e.Type {
	case domain.AuditEventWorkerSpawned:
		h.up = true
	case domain.AuditEventWorkerExited, domain.AuditEventWorkerReaped, domain.AuditEventWorkerPreempted, domain.AuditEventWorkerTornDown:
		h.up = false
	}
	switch e.Type {
	case domain.AuditEventWorkerSpawned:
		h.spawned, h.deadSinceSpawn, h.stopped, h.crashed = e, false, nil, false
	case domain.AuditEventWorkerSpawnFailed:
		h.spawnFailed, h.deadSinceSpawn, h.stopped = e, false, nil
	case domain.AuditEventWorkerSpawnQueued:
		h.deadSinceSpawn, h.stopped = false, nil
	case domain.AuditEventWorkerExited, domain.AuditEventWorkerReaped, domain.AuditEventWorkerPreempted:
		h.death, h.deadSinceSpawn, h.crashed = e, true, true
	case domain.AuditEventWorkerStopped:
		h.stopped = e
	case domain.AuditEventWorkerRestarted:
		h.deadSinceSpawn, h.stopped = false, nil
	}
}

// awaitingLiveness reports whether the current worker generation was spawned
// and nothing has been recorded about it since.
func (h *workerHistory) awaitingLiveness() bool {
	return h != nil && h.latest != nil && h.latest.Type == domain.AuditEventWorkerSpawned
}

type eventPayload struct {
	WorkItemID string `json:"work_item_id"`
}

// workerHistories reads an instance's worker lifecycle events, by work item.
func (s *Service) workerHistories(ctx context.Context, instanceID string) (map[string]*workerHistory, error) {
	events, err := s.store.ListAuditEventsFiltered(ctx, domain.AuditFilter{WorkflowID: instanceID})
	if err != nil {
		return nil, err
	}
	out := map[string]*workerHistory{}
	for _, e := range events {
		if e.Type != domain.AuditEventWorkerWorkSave && !slices.Contains(domain.WorkerLifecycleEvents, e.Type) {
			continue
		}
		var p eventPayload
		if json.Unmarshal(e.Payload, &p) != nil || p.WorkItemID == "" {
			continue
		}
		h := out[p.WorkItemID]
		if h == nil {
			h = &workerHistory{}
			out[p.WorkItemID] = h
		}
		if e.Type == domain.AuditEventWorkerWorkSave {
			h.workSave = e
			continue
		}
		h.add(e)
	}
	return out, nil
}

// workerStepKeys maps the IDs of the template steps that keep a worker
// alive to their keys.
func workerStepKeys(tmpl *domain.WorkflowTemplate, cfg runtimeInstanceConfig) map[string]string {
	keys := cfg.WorkerSteps
	if len(keys) == 0 {
		keys = DefaultWorkerSteps
	}
	out := map[string]string{}
	if tmpl == nil {
		return out
	}
	for _, st := range tmpl.Steps {
		if slices.Contains(keys, st.Key) {
			out[st.ID] = st.Key
		}
	}
	return out
}

// WorkerInfo is Flow's view of one work item's worker: the live runtime state
// merged with what Flow recorded (spawn errors, exit details, crash log
// snapshot), so exited and cleaned-up workers stay diagnosable.
type WorkerInfo struct {
	WorkItemID    string `json:"work_item_id"`
	InstanceID    string `json:"instance_id"`
	Title         string `json:"title"`
	StepID        string `json:"step_id"`
	StepKey       string `json:"step_key,omitempty"`
	InWorkerSteps bool   `json:"in_worker_steps"`
	// State is the live runtime state when the worker exists, otherwise
	// one of not_spawned, waiting_for_slot, waiting_for_provider, waiting_for_sign_in,
	// waiting_for_budget (no model quota until spawn_queue.next_retry_at),
	// waiting_for_image (Hive has no image for the runtime),
	// waiting_for_runtime (Nexus cannot be reached),
	// waiting_for_person (a person is assigned), spawn_failed,
	// start_pending (a start is running, or Flow runs it again after a restart),
	// exited, reaped, preempted, stopped, torn_down, missing or unknown (runtime unreachable).
	State string               `json:"state"`
	Live  *domain.WorkerStatus `json:"live,omitempty"`
	// ToolVM is the VM in which the worker's tools run, if it has one. Only
	// InspectItemWorker sets it.
	ToolVM       *WorkerToolVMInfo `json:"tool_vm,omitempty"`
	InspectError string            `json:"inspect_error,omitempty"`

	LastEvent   string     `json:"last_event,omitempty"`
	LastEventAt *time.Time `json:"last_event_at,omitempty"`
	SpawnedAt   *time.Time `json:"spawned_at,omitempty"`
	// AllowRoot and AllowRootReason are what the worker of SpawnedAt was started
	// with. They are not embedded as WorkerRoot: huma cannot make a schema of an
	// embedded type with methods.
	AllowRoot       bool   `json:"allow_root,omitempty"`
	AllowRootReason string `json:"allow_root_reason,omitempty"`

	LastSpawnError   string     `json:"last_spawn_error,omitempty"`
	LastSpawnErrorAt *time.Time `json:"last_spawn_error_at,omitempty"`

	// SpawnQueue is set while the worker waits for a free VM slot or an
	// agent provider, and while its start is pending.
	SpawnQueue *WorkerQueueInfo `json:"spawn_queue,omitempty"`

	// AgentProvider is the provider of the running worker, or else the one the
	// next worker would use.
	AgentProvider *WorkerProviderInfo `json:"agent_provider,omitempty"`

	// SavedLog is the saved log of the latest worker, crashed or not. It is
	// unset while that worker runs. The crash_log fields are about the latest
	// crash, even if another worker ended normally since.
	SavedLog *SavedLogInfo `json:"saved_log,omitempty"`

	LastExitCode      *int       `json:"last_exit_code,omitempty"`
	ExitReason        string     `json:"exit_reason,omitempty"`
	ExitedAt          *time.Time `json:"exited_at,omitempty"`
	CrashLogAvailable bool       `json:"crash_log_available"`
	// CrashLogSavedAt is when Flow read the crash log from the runtime.
	CrashLogSavedAt *time.Time `json:"crash_log_saved_at,omitempty"`
	// CrashLogError says why no crash log was saved.
	CrashLogError string `json:"crash_log_error,omitempty"`
	// Checkpoint says what became of the unpushed work of the latest worker that
	// ended, if its host was taken away.
	Checkpoint *domain.Checkpoint `json:"checkpoint,omitempty"`
	// Recovery is the commit that the item's next worker is told to go on from, if an
	// earlier one saved its work. Only InspectItemWorker sets it.
	Recovery *domain.RecoveryPoint `json:"recovery,omitempty"`

	// WaitingForBlockers are the open blockers of an item that is in a worker
	// step without a worker. Only InspectItemWorker sets it.
	WaitingForBlockers []string `json:"waiting_for_blockers,omitempty"`

	// WaitingForPerson names the person whose assignment keeps the item from
	// getting a worker (state waiting_for_person).
	WaitingForPerson string `json:"waiting_for_person,omitempty"`

	// WorkSave says whether the worker of the latest operator stop or restart
	// pushed its unpushed work.
	WorkSave *WorkerWorkSave `json:"work_save,omitempty"`
	// WipBranch is the item's wip branch, if it is in Combine now. Only
	// InspectItemWorker sets it.
	WipBranch *WorkerWipBranch `json:"wip_branch,omitempty"`

	// Runs are all workers of the item so far, oldest first. Only
	// InspectItemWorker sets it.
	Runs []*domain.WorkerRun `json:"runs,omitempty"`

	OperatorStopped bool `json:"operator_stopped"`
	// StoppedBy and StoppedAt say who stopped the worker and when. They are
	// only set if OperatorStopped is.
	StoppedBy       string     `json:"stopped_by,omitempty"`
	StoppedAt       *time.Time `json:"stopped_at,omitempty"`
	PendingTeardown bool       `json:"pending_teardown"`
	TeardownWedged  bool       `json:"teardown_wedged,omitempty"`
	TeardownError   string     `json:"teardown_error,omitempty"`
}

// WorkerProviderInfo describes a worker's agent provider.
type WorkerProviderInfo struct {
	ID              string                     `json:"id"`
	Name            string                     `json:"name"`
	Status          domain.AgentProviderStatus `json:"status"`
	StatusChangedAt time.Time                  `json:"status_changed_at"`
}

// workerProviderInfo returns nil if the worker has no agent provider.
func (s *Service) workerProviderInfo(ctx context.Context, cfg runtimeInstanceConfig, item *domain.WorkItem, live *domain.WorkerStatus, spawned *domain.AuditEvent) *WorkerProviderInfo {
	if s.agentProviderConfig() == nil {
		return nil
	}
	var p *domain.AgentProvider
	var err error
	switch id, _ := spawnedProvider(spawned); {
	case live != nil && !domain.WorkerStateDead(live.State):
		if id == "" {
			return nil
		}
		p, err = s.store.GetAgentProvider(ctx, id)
	case s.workersNeedProvider():
		p, err = s.chooseAgentProvider(ctx, cfg, item)
	default:
		return nil
	}
	if err != nil {
		return nil
	}
	return &WorkerProviderInfo{ID: p.ID, Name: p.Name, Status: p.Status, StatusChangedAt: p.StatusChangedAt.UTC()}
}

// WorkerQueueInfo describes a worker start that waits for a free VM slot or an
// agent provider.
type WorkerQueueInfo struct {
	QueuedAt time.Time `json:"queued_at"`
	Attempts int       `json:"attempts"`
	// NextRetryAt is the next timed retry; a freed slot is used sooner.
	// Unset when the item waits behind others.
	NextRetryAt *time.Time `json:"next_retry_at,omitempty"`
	LastError   string     `json:"last_error,omitempty"`

	// Position is the item's place (from 1) among the Waiting starts that wait
	// for a slot, of all instances, and Reason says why it waits. They are unset
	// while the item waits for something else, but for the Reason of a wait for
	// the runtime.
	Position int    `json:"position,omitempty"`
	Waiting  int    `json:"waiting,omitempty"`
	Reason   string `json:"reason,omitempty"`
	// SlotPriority and SlotShare are the instance's runtime settings.
	SlotPriority int `json:"slot_priority,omitempty"`
	SlotShare    int `json:"slot_share,omitempty"`
}

// deathPayload is the payload of worker_exited / worker_reaped / worker_preempted.
type deathPayload struct {
	WorkItemID string     `json:"work_item_id"`
	VMName     string     `json:"vm_name,omitempty"`
	VMID       string     `json:"vm_id,omitempty"`
	Node       string     `json:"node,omitempty"`
	State      string     `json:"state,omitempty"`
	ExitCode   *int       `json:"exit_code,omitempty"`
	ExitReason string     `json:"exit_reason,omitempty"`
	StoppedAt  *time.Time `json:"stopped_at,omitempty"`
	LogTail    string     `json:"log_tail,omitempty"`
	// LogSavedAt is when LogTail was read: at the death, or with the last
	// heartbeat when the logs were gone by then.
	LogSavedAt *time.Time `json:"log_saved_at,omitempty"`
	// LogError says why LogTail is empty.
	LogError string `json:"log_error,omitempty"`
	// SpawnEventID ties the record to the worker generation it ends.
	SpawnEventID  string `json:"spawn_event_id,omitempty"`
	RuntimeEvent  string `json:"runtime_event,omitempty"`
	NotifyChannel string `json:"notify_channel,omitempty"`
	// ExhaustedCandidate is the routing candidate whose quota the worker used
	// up (exit WorkerExitLimitReached); the item's next worker skips it.
	ExhaustedCandidate string `json:"exhausted_candidate,omitempty"`
	// ExhaustedProvider and ExhaustedAccount name the account whose quota the
	// worker used up. No item's worker starts on it before CooldownUntil.
	ExhaustedProvider string     `json:"exhausted_provider,omitempty"`
	ExhaustedAccount  string     `json:"exhausted_account,omitempty"`
	CooldownUntil     *time.Time `json:"cooldown_until,omitempty"`
	// SignInShare is the folder of the routed account that needs a sign-in
	// (exit WorkerExitSignInRejected); the item's next worker skips it.
	SignInShare string `json:"sign_in_share,omitempty"`
	preemption
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	t = t.UTC()
	return &t
}

// buildWorkerInfo assembles a WorkerInfo, inspecting the live worker when
// the launcher supports it.
func (s *Service) buildWorkerInfo(ctx context.Context, cfg runtimeInstanceConfig, steps map[string]string, item *domain.WorkItem, h *workerHistory, view *spawnQueueView) WorkerInfo {
	info := s.buildWorkerState(ctx, cfg, steps, item, h)
	if info.SpawnQueue != nil {
		s.describeQueuePlace(ctx, view, item.ID, info.SpawnQueue)
	}
	var spawned *domain.AuditEvent
	if h != nil {
		spawned = h.spawned
	}
	info.AgentProvider = s.workerProviderInfo(ctx, cfg, item, info.Live, spawned)
	return info
}

func (s *Service) buildWorkerState(ctx context.Context, cfg runtimeInstanceConfig, steps map[string]string, item *domain.WorkItem, h *workerHistory) WorkerInfo {
	info := WorkerInfo{
		WorkItemID: item.ID, InstanceID: item.InstanceID, Title: item.Title,
		StepID: item.CurrentStepID, StepKey: steps[item.CurrentStepID],
	}
	_, info.InWorkerSteps = steps[item.CurrentStepID]
	if h == nil {
		h = &workerHistory{}
	}
	if h.latest != nil {
		info.LastEvent = string(h.latest.Type)
		info.LastEventAt = timePtr(h.latest.OccurredAt)
	}
	if h.spawned != nil {
		info.SpawnedAt = timePtr(h.spawned.OccurredAt)
		var root domain.WorkerRoot
		_ = json.Unmarshal(h.spawned.Payload, &root)
		info.AllowRoot, info.AllowRootReason = root.AllowRoot, root.AllowRootReason
	}
	if e := h.spawnFailed; e != nil {
		var p struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(e.Payload, &p)
		info.LastSpawnError, info.LastSpawnErrorAt = p.Error, timePtr(e.OccurredAt)
	}
	if e := h.death; e != nil {
		var p deathPayload
		_ = json.Unmarshal(e.Payload, &p)
		info.LastExitCode, info.ExitReason = p.ExitCode, p.ExitReason
		info.ExitedAt = timePtr(e.OccurredAt)
		info.CrashLogAvailable, info.CrashLogError = p.LogTail != "", p.LogError
		info.CrashLogSavedAt, info.Checkpoint = p.LogSavedAt, p.Checkpoint
	}
	info.WorkSave = h.savedWork()
	if e := h.stopped; e != nil {
		info.OperatorStopped, info.StoppedBy, info.StoppedAt = true, e.AgentID, timePtr(e.OccurredAt)
	}
	if saved, err := s.latestSavedLog(ctx, item.ID, h); err != nil {
		log.Warn("saved worker log not read", "work_item", item.ID, "err", err)
	} else {
		info.SavedLog = saved
	}

	if rec, err := s.store.GetWorkerTeardown(ctx, item.ID); err == nil {
		info.PendingTeardown, info.TeardownWedged, info.TeardownError = true, rec.Wedged, rec.LastError
	}

	waiting := WorkerStateWaiting
	starting := false
	if q, err := s.store.GetQueuedSpawn(ctx, item.ID); err == nil {
		switch {
		case q.WaitingFor == domain.SpawnWaitSignIn, q.WaitingFor == domain.SpawnWaitAccount:
			waiting = WorkerStateWaitingSignIn
		case q.WaitingFor.ForProvider():
			waiting = WorkerStateWaitingProvider
		case q.WaitingFor == domain.SpawnWaitStart:
			waiting, starting = WorkerStateStartPending, true
		case q.WaitingFor == domain.SpawnWaitBudget:
			waiting = WorkerStateWaitingBudget
		case q.WaitingFor == domain.SpawnWaitImage:
			waiting = WorkerStateWaitingImage
		case q.WaitingFor == domain.SpawnWaitDevice:
			waiting = WorkerStateWaitingDevice
		case q.WaitingFor == domain.SpawnWaitHold:
			waiting = WorkerStateHeld
		case q.WaitingFor == domain.SpawnWaitRuntime:
			waiting = WorkerStateWaitingRuntime
		}
		info.SpawnQueue = &WorkerQueueInfo{QueuedAt: q.QueuedAt.UTC(), Attempts: q.Attempts, LastError: q.LastError}
		if q.NextRetryAt.After(time.Now()) {
			info.SpawnQueue.NextRetryAt = timePtr(q.NextRetryAt)
		}
		if q.WaitingFor == domain.SpawnWaitRuntime {
			info.SpawnQueue.Reason = s.runtimeName() + " unreachable, retrying"
		}
	}

	inspectErr := errors.New("worker inspection unsupported by launcher")
	if s.workers != nil && s.workers.inspector != nil {
		st, err := s.workers.inspector.InspectWorker(ctx, item.ID, s.workerNode(ctx, item, cfg, h))
		inspectErr = err
		if err == nil {
			info.Live = &st
			info.State = st.State
			if st.LastExitCode != nil {
				info.LastExitCode = st.LastExitCode
			}
			if st.ExitReason != "" {
				info.ExitReason = st.ExitReason
			}
			if starting {
				// Created, or even running, but not recorded as started yet.
				info.State = waiting
				return info
			}
			if info.SpawnQueue == nil || !domain.WorkerStateDead(st.State) {
				return info
			}
			// Only the remains of the last worker: the next one is queued.
		} else if !errors.Is(err, domain.ErrNotFound) {
			info.InspectError = err.Error()
		}
	}

	if info.InWorkerSteps && info.SpawnQueue == nil && !h.up && info.InspectError == "" {
		info.WaitingForPerson, _ = s.assignedPerson(ctx, item) // unknown: not waiting
	}
	switch {
	case info.SpawnQueue != nil:
		info.State = waiting
	case info.WaitingForPerson != "":
		info.State = WorkerStateWaitingPerson
	case h.latest == nil, h.latest.Type == domain.AuditEventWorkerSpawnQueued:
		info.State = "not_spawned"
	case h.stopped != nil:
		info.State = "stopped"
	case h.deadSinceSpawn:
		info.State = string(h.death.Type)[len("worker_"):]
	case h.latest.Type == domain.AuditEventWorkerSpawnFailed:
		info.State = "spawn_failed"
	case h.latest.Type == domain.AuditEventWorkerTornDown:
		info.State = "torn_down"
	case errors.Is(inspectErr, domain.ErrNotFound):
		info.State = domain.WorkerStateMissing
	default:
		info.State = "unknown"
	}
	return info
}

// ListWorkersFilter selects the workers ListWorkers returns.
type ListWorkersFilter struct {
	// InstanceID limits the result to one instance.
	InstanceID string
	// Allow, when set, drops instances it returns false for.
	Allow func(*domain.WorkflowInstance) bool
}

// ListWorkers reports the workers of every work item currently in a worker
// step of a runtime-enabled instance.
func (s *Service) ListWorkers(ctx context.Context, f ListWorkersFilter) ([]WorkerInfo, error) {
	instances, err := s.loadInstances(ctx, f.InstanceID)
	if err != nil {
		return nil, err
	}
	view := s.queueViewForInfo(ctx)
	out := []WorkerInfo{}
	for _, inst := range instances {
		cfg, ok := runtimeConfig(inst)
		if !ok || (f.Allow != nil && !f.Allow(inst)) {
			continue
		}
		tmpl, err := s.store.GetTemplate(ctx, inst.TemplateID)
		if err != nil {
			return nil, err
		}
		steps := workerStepKeys(tmpl, cfg)
		hist, err := s.workerHistories(ctx, inst.ID)
		if err != nil {
			return nil, err
		}
		for _, stepID := range slices.Sorted(maps.Keys(steps)) {
			items, err := s.store.ListWorkItems(ctx, inst.ID, stepID, "", "")
			if err != nil {
				return nil, err
			}
			for _, it := range items {
				out = append(out, s.buildWorkerInfo(ctx, cfg, steps, it, hist[it.ID], view))
			}
		}
	}
	return out, nil
}

// loadInstances returns the instance with instanceID, or every instance when
// it is empty, with integration configs loaded (ListInstances omits them).
func (s *Service) loadInstances(ctx context.Context, instanceID string) ([]*domain.WorkflowInstance, error) {
	if instanceID != "" {
		inst, err := s.store.GetInstance(ctx, instanceID)
		if err != nil {
			return nil, err
		}
		return []*domain.WorkflowInstance{inst}, nil
	}
	all, err := s.store.ListInstances(ctx, "")
	if err != nil {
		return nil, err
	}
	out := make([]*domain.WorkflowInstance, 0, len(all))
	for _, i := range all {
		inst, err := s.store.GetInstance(ctx, i.ID)
		if errors.Is(err, domain.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, inst)
	}
	return out, nil
}

// itemWorkerContext loads a work item with its instance, template and
// runtime config.
func (s *Service) itemWorkerContext(ctx context.Context, workItemID string) (*domain.WorkItem, *domain.WorkflowInstance, *domain.WorkflowTemplate, runtimeInstanceConfig, bool, error) {
	item, err := s.store.GetWorkItem(ctx, workItemID)
	if err != nil {
		return nil, nil, nil, runtimeInstanceConfig{}, false, err
	}
	inst, err := s.store.GetInstance(ctx, item.InstanceID)
	if err != nil {
		return nil, nil, nil, runtimeInstanceConfig{}, false, err
	}
	tmpl, err := s.store.GetTemplate(ctx, inst.TemplateID)
	if err != nil {
		return nil, nil, nil, runtimeInstanceConfig{}, false, err
	}
	cfg, ok := runtimeConfig(inst)
	return item, inst, tmpl, cfg, ok, nil
}

// InspectItemWorker reports one work item's worker.
func (s *Service) InspectItemWorker(ctx context.Context, workItemID string) (*WorkerInfo, error) {
	item, inst, tmpl, cfg, _, err := s.itemWorkerContext(ctx, workItemID)
	if err != nil {
		return nil, err
	}
	hist, err := s.workerHistories(ctx, inst.ID)
	if err != nil {
		return nil, err
	}
	info := s.buildWorkerInfo(ctx, cfg, workerStepKeys(tmpl, cfg), item, hist[item.ID], s.queueViewForInfo(ctx))
	if info.InWorkerSteps && info.SpawnQueue == nil && (info.Live == nil || domain.WorkerStateDead(info.Live.State)) {
		if info.WaitingForBlockers, err = s.OpenBlockers(ctx, item.ID); err != nil {
			return nil, err
		}
	}
	if first := firstStep(tmpl); first != nil && item.CurrentStepID == first.ID && cfg.AutoStart != autoStartOff && info.Live == nil {
		if person, err := s.assignedPerson(ctx, item); err == nil && person != "" {
			info.State, info.WaitingForPerson = WorkerStateWaitingPerson, person // auto start passes it over
		}
	}
	if info.Runs, err = s.store.ListWorkerRuns(ctx, item.ID); err != nil {
		return nil, err
	}
	if past, err := s.preemptions(ctx, item, workerStepKeys(tmpl, cfg)); err != nil {
		return nil, err
	} else {
		info.Recovery = past.recovery
	}
	info.WipBranch = s.wipBranch(ctx, inst, cfg, item)
	info.ToolVM = s.toolVMInfo(ctx, cfg, item)
	return &info, nil
}

// WorkerLogs is what ItemWorkerLogs returns. The caller closes it.
type WorkerLogs struct {
	io.ReadCloser
	// Source is live or snapshot. The rest is only set for snapshots.
	Source string
	// SavedAt is when the snapshot was taken, if known.
	SavedAt *time.Time
	// WorkerEnded is crashed or normal.
	WorkerEnded string
}

// ItemWorkerLogs returns the worker's live logs or, when the worker is gone
// or the runtime cannot serve logs, the log tail Flow saved of the latest
// worker. A dead worker whose runtime answers with an empty log counts as
// having no live logs.
func (s *Service) ItemWorkerLogs(ctx context.Context, workItemID string, opts domain.WorkerLogsOpts) (*WorkerLogs, error) {
	item, inst, _, cfg, _, err := s.itemWorkerContext(ctx, workItemID)
	if err != nil {
		return nil, err
	}
	liveErr := domain.ErrLogsUnavailable
	var emptyLive io.ReadCloser
	if s.workers != nil && s.workers.inspector != nil {
		rc, err := s.workers.inspector.WorkerLogs(ctx, workItemID, s.workerNode(ctx, item, cfg, nil), opts)
		if err == nil {
			if opts.Follow { // peeking would block until the first output
				return &WorkerLogs{ReadCloser: rc, Source: WorkerLogSourceLive}, nil
			}
			var empty bool
			if rc, empty = peekEmpty(rc); !empty {
				return &WorkerLogs{ReadCloser: rc, Source: WorkerLogSourceLive}, nil
			}
			emptyLive = rc
		} else {
			liveErr = err
		}
	}
	hist, err := s.workerHistories(ctx, inst.ID)
	if err != nil {
		if emptyLive != nil {
			_ = emptyLive.Close()
		}
		return nil, err
	}
	h := hist[workItemID]
	if emptyLive != nil {
		if h == nil || !h.deadSinceSpawn {
			return &WorkerLogs{ReadCloser: emptyLive, Source: WorkerLogSourceLive}, nil // no output yet
		}
		_ = emptyLive.Close()
	}
	saved, err := s.latestSavedLog(ctx, workItemID, h)
	if err != nil {
		return nil, err
	}
	var reason string
	if saved != nil {
		if saved.Available {
			return &WorkerLogs{ReadCloser: io.NopCloser(strings.NewReader(tailLines(saved.tail, opts.Tail))),
				Source: WorkerLogSourceSnapshot, SavedAt: saved.SavedAt, WorkerEnded: saved.WorkerEnded}, nil
		}
		if saved.Error != "" {
			reason = " (" + saved.Error + ")"
		}
	}
	if errors.Is(liveErr, domain.ErrNotFound) || errors.Is(liveErr, domain.ErrLogsUnavailable) {
		return nil, fmt.Errorf("no live or snapshotted logs for %s%s: %w", workItemID, reason, domain.ErrLogsUnavailable)
	}
	return nil, liveErr
}

// peekEmpty reports whether rc ends without any output. The returned reader
// replaces rc and still yields everything.
func peekEmpty(rc io.ReadCloser) (io.ReadCloser, bool) {
	br := bufio.NewReader(rc)
	_, err := br.Peek(1)
	return struct {
		io.Reader
		io.Closer
	}{br, rc}, errors.Is(err, io.EOF)
}

// tailLines keeps the last n lines of s (n <= 0 keeps everything).
func tailLines(s string, n int) string {
	if n <= 0 {
		return s
	}
	trimmed := strings.TrimSuffix(s, "\n")
	lines := strings.Split(trimmed, "\n")
	if len(lines) <= n {
		return s
	}
	return strings.Join(lines[len(lines)-n:], "\n") + "\n"
}

// WorkerActionResult acknowledges a queued restart or stop.
type WorkerActionResult struct {
	WorkItemID string `json:"work_item_id"`
	Action     string `json:"action"`
	Queued     bool   `json:"queued"`
	// StopID identifies the stop: the worker's work_save has it as stop_id once
	// Flow knows whether the worker pushed unpushed work to WipBranch, for which
	// it gets StopGraceSec seconds. Unset if no worker is stopped.
	StopID       string `json:"stop_id,omitempty"`
	WipBranch    string `json:"wip_branch,omitempty"`
	StopGraceSec int    `json:"stop_grace_sec,omitempty"`
}

// requireWorkerControl validates that a work item's worker can be managed.
func (s *Service) requireWorkerControl(inst *domain.WorkflowInstance, ok bool) error {
	if !ok {
		return fmt.Errorf("instance %s has no runtime integration config: %w", inst.ID, domain.ErrValidation)
	}
	if s.cannotStartWorkers() {
		return fmt.Errorf("no worker launcher is configured: %w", domain.ErrRuntimeUnavailable)
	}
	return nil
}

// RestartItemWorker replaces a work item's worker with a fresh one: any
// existing VM and clones are removed first, then a new worker is spawned,
// starting a new notice generation. The item must be in a worker step.
//
// A worker that waits for quota or a sign-in with its workspace kept continues in
// that workspace: Flow's notice about the wait tells people to restart it.
func (s *Service) RestartItemWorker(ctx context.Context, workItemID, actor string) (*WorkerActionResult, error) {
	item, inst, tmpl, cfg, ok, err := s.itemWorkerContext(ctx, workItemID)
	if err != nil {
		return nil, err
	}
	if err := s.requireWorkerControl(inst, ok); err != nil {
		return nil, err
	}
	if _, in := workerStepKeys(tmpl, cfg)[item.CurrentStepID]; !in {
		return nil, fmt.Errorf("work item %s is not in a worker step: %w", item.ID, domain.ErrInvalidState)
	}
	if b, err := s.peerBinding(ctx, item.ID); err != nil {
		return nil, err
	} else if b != nil {
		return nil, fmt.Errorf("%s is for one exact revision of another fort and never has a worker: %w", item.ID, domain.ErrInvalidState)
	}
	if held, ok := s.workerHeld(ctx, item.ID); ok {
		return nil, fmt.Errorf("worker of %s: %s; release the hold first: %w", item.ID, held.Error(), domain.ErrInvalidState)
	}
	// Flow itself only restarts an item without a worker; that start waits.
	if held, ok := s.startPaused(ctx, item.ID); ok && actor != autoStartActor {
		return nil, fmt.Errorf("worker of %s: %s; resume it in Hive first: %w", item.ID, held.Error(), domain.ErrInvalidState)
	}
	if person, ok := s.waitsForPerson(ctx, item); ok {
		return nil, fmt.Errorf("%s is assigned to %s; assign an agent or clear the assignee first: %w", item.ID, person, domain.ErrInvalidState)
	}
	if err := s.requireApprovals(ctx, item.ID); err != nil {
		return nil, err
	}
	s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventWorkerRestarted, WorkflowID: inst.ID, AgentID: actor,
		Payload: mustMarshalJSON(map[string]any{"work_item_id": item.ID, "actor": actor})})
	log.Info("worker restart requested", "work_item", item.ID, "actor", actor)
	res := &WorkerActionResult{WorkItemID: item.ID, Action: "restart", Queued: true}
	if q, err := s.store.GetQueuedSpawn(ctx, item.ID); err == nil && s.restartKeepsWorkspace(q) {
		s.runWorkerOp(item.ID, func(ctx context.Context) { s.restartWaitingSpawn(ctx, inst, cfg, item) })
	} else {
		s.describeStop(res, s.queueOperatorStop(inst, item, s.workerNode(ctx, item, cfg, nil), actor, "restarted"))
		s.queueSpawn(inst, s.workerSpec(cfg, inst, item, nil), "")
	}
	return res, nil
}

// restartKeepsWorkspace reports whether q waits with a kept workspace for
// something that the notice about it says to restart the worker after.
func (s *Service) restartKeepsWorkspace(q *domain.QueuedSpawn) bool {
	return q.KeepWorkspace && s.workers.releaser != nil &&
		(q.WaitingFor == domain.SpawnWaitBudget || q.WaitingFor == domain.SpawnWaitImage || q.WaitingFor == domain.SpawnWaitAccount && s.accountLauncher() == nil)
}

// restartWaitingSpawn ends the wait of a queued start that has a kept workspace.
// Every account may be tried again, unless it waited for an image. It runs on the item's op queue.
func (s *Service) restartWaitingSpawn(ctx context.Context, inst *domain.WorkflowInstance, cfg runtimeInstanceConfig, item *domain.WorkItem) {
	q, err := s.store.GetQueuedSpawn(ctx, item.ID)
	if err != nil || !s.restartKeepsWorkspace(q) {
		return // started, stopped or moved on meanwhile
	}
	spec := s.workerSpec(cfg, inst, item, nil)
	spec.KeepWorkspace = true
	if q.WaitingFor == domain.SpawnWaitImage { // which says nothing about the accounts
		spec.ExcludedCandidates, spec.ReadmittedCandidates, spec.SignInShares = q.ExcludedCandidates, q.ReadmittedCandidates, q.SignInShares
	}
	if q, err = s.putQueuedSpawn(ctx, spec, nil); err != nil {
		log.Warn("worker start not queued; it still waits", "work_item", item.ID, "err", err)
		return
	}
	s.spawnQueued(ctx, inst, q, "", nil)
	s.retryQueuedSpawns(spawnWake{})
}

// StopItemWorker tears a work item's worker down without moving the item.
// The worker is marked operator-stopped, so its absence is not reported as a
// silent death; a restart or a re-entry into the worker steps spawns anew.
func (s *Service) StopItemWorker(ctx context.Context, workItemID, actor string) (*WorkerActionResult, error) {
	item, inst, _, cfg, ok, err := s.itemWorkerContext(ctx, workItemID)
	if err != nil {
		return nil, err
	}
	if err := s.requireWorkerControl(inst, ok); err != nil {
		return nil, err
	}
	s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventWorkerStopped, WorkflowID: inst.ID, AgentID: actor,
		Payload: mustMarshalJSON(map[string]any{"work_item_id": item.ID, "actor": actor})})
	log.Info("worker stop requested", "work_item", item.ID, "actor", actor)
	res := &WorkerActionResult{WorkItemID: item.ID, Action: "stop", Queued: true}
	s.describeStop(res, s.queueOperatorStop(inst, item, s.workerNode(ctx, item, cfg, nil), actor, ""))
	return res, nil
}

// SweepWorkerLiveness checks every worker that should be running and handles
// the ones that exited or vanished. Running ones get a heartbeat when due.
func (s *Service) SweepWorkerLiveness(ctx context.Context) {
	s.sweepWorkers(ctx, nil)
}

// sweepWorkers is SweepWorkerLiveness with an optional runtime event that has
// no work item; it is applied to the worker whose VM it names.
func (s *Service) sweepWorkers(ctx context.Context, unattributed *domain.WorkerEvent) {
	if s.workers == nil || s.workers.inspector == nil {
		return
	}
	instances, err := s.loadInstances(ctx, "")
	if err != nil {
		log.Warn("worker liveness: list instances", "err", err)
		return
	}
	for _, inst := range instances {
		if ctx.Err() != nil {
			return
		}
		cfg, ok := runtimeConfig(inst)
		if !ok {
			continue
		}
		tmpl, err := s.store.GetTemplate(ctx, inst.TemplateID)
		if err != nil {
			log.Warn("worker liveness: template lookup", "instance", inst.ID, "err", err)
			continue
		}
		hist, err := s.workerHistories(ctx, inst.ID)
		if err != nil {
			log.Warn("worker liveness: audit history", "instance", inst.ID, "err", err)
			continue
		}
		for stepID := range workerStepKeys(tmpl, cfg) {
			items, err := s.store.ListWorkItems(ctx, inst.ID, stepID, "", "")
			if err != nil {
				log.Warn("worker liveness: list items", "instance", inst.ID, "err", err)
				continue
			}
			for _, it := range items {
				h, ev := hist[it.ID], unattributed
				if ev != nil && (h == nil || h.spawned == nil || !eventMatchesSpawn(ev, h.spawned)) {
					ev = nil
				}
				s.checkWorkerLiveness(ctx, inst, cfg, it, h, ev)
			}
		}
	}
}

// HandleWorkerEvent checks the worker a runtime event is about at once. An
// event that names no work item triggers a full sweep.
func (s *Service) HandleWorkerEvent(ctx context.Context, ev domain.WorkerEvent) {
	if ev.FortID != "" && ev.FortID != s.fortID {
		log.Warn("worker event ignored: it is not about this Fort", "vm", ev.VMID, "type", ev.Type)
		return
	}
	if !ev.Announced() { // otherwise it may still run
		if err := s.NexusVMStopped(ctx, ev.VMID); err != nil {
			log.Warn("worker event: VM stop not recorded", "vm", ev.VMID, "err", err)
		}
	}
	if s.workers == nil || s.workers.inspector == nil {
		return
	}
	if ev.WorkItemID == "" {
		s.sweepWorkers(ctx, &ev)
		return
	}
	item, inst, tmpl, cfg, ok, err := s.itemWorkerContext(ctx, ev.WorkItemID)
	if err != nil || !ok {
		return
	}
	if _, in := workerStepKeys(tmpl, cfg)[item.CurrentStepID]; !in {
		return
	}
	hist, err := s.workerHistories(ctx, inst.ID)
	if err != nil {
		log.Warn("worker event: audit history", "work_item", item.ID, "err", err)
		return
	}
	s.checkWorkerLiveness(ctx, inst, cfg, item, hist[item.ID], &ev)
}

// checkWorkerLiveness inspects a worker that should be running and, when it
// is dead or missing, queues the exit handling on the item's op queue.
// Workers with an operation in flight, a pending teardown, an operator stop
// or a recorded death are left alone; so is a fresh spawn during the grace
// window, unless the runtime reported an event or sparedByGrace says otherwise.
// An event is remembered for the worker generation it is about, so it counts
// whether it arrives before or after Flow notices the death by itself. A
// worker found running gets a heartbeat and a longer lease when they are due.
func (s *Service) checkWorkerLiveness(ctx context.Context, inst *domain.WorkflowInstance, cfg runtimeInstanceConfig, item *domain.WorkItem, h *workerHistory, ev *domain.WorkerEvent) {
	w := s.workers
	if !h.awaitingLiveness() {
		return
	}
	spawnID := h.spawned.ID
	if ev != nil {
		if why := s.eventMisdirected(ctx, ev, item.ID, h.spawned); why != "" {
			log.Warn("worker event ignored", "work_item", item.ID, "vm", ev.VMID, "type", ev.Type, "reason", why)
			return
		}
	}
	if ev != nil && !eventIsStale(ev, h.spawned) {
		w.noteEvent(item.ID, spawnID, *ev)
	}
	if w.busy(item.ID) {
		return
	}
	if w.watcher != nil && w.inSpawnGrace(item.ID, h.spawned) {
		return // the runtime reports an early exit by itself
	}
	if _, err := s.store.GetWorkerTeardown(ctx, item.ID); err == nil {
		return
	}
	st, err := w.inspector.InspectWorker(ctx, item.ID, s.workerNode(ctx, item, cfg, h))
	switch {
	case errors.Is(err, domain.ErrNotFound):
		if w.sparedByGrace(item.ID, h.spawned, st) || w.awaitReason(item.ID, spawnID) {
			return
		}
	case err != nil:
		log.Debug("worker liveness: inspect failed; will retry", "work_item", item.ID, "err", err)
		return
	case !domain.WorkerStateDead(st.State):
		if st.State == domain.WorkerStateRunning {
			s.renewLease(ctx, item.ID)
		}
		s.heartbeatWorker(ctx, st, item.ID, spawnID)
		s.sweepHeldToolVM(ctx, cfg, item)
		return
	case w.sparedByGrace(item.ID, h.spawned, st):
		return
	}
	s.runWorkerOp(item.ID, func(ctx context.Context) { s.handleWorkerDeath(ctx, inst, cfg, item.ID, spawnID) })
}

// handleWorkerDeath runs on the item's op queue. It re-checks that the
// worker generation that was found dead is still current, snapshots the
// crash log, records worker_exited/worker_reaped, removes the VM and clones
// (never the master drives) and posts one notice. A worker whose provider
// rejected its key is handled by requeueRejectedWorker instead, and one whose host
// was taken away by resumePreempted.
func (s *Service) handleWorkerDeath(ctx context.Context, inst *domain.WorkflowInstance, cfg runtimeInstanceConfig, itemID, spawnID string) {
	item, err := s.store.GetWorkItem(ctx, itemID)
	if err != nil {
		return
	}
	hist, err := s.workerHistories(ctx, inst.ID)
	if err != nil {
		log.Warn("worker death: audit history", "work_item", itemID, "err", err)
		return
	}
	h := hist[itemID]
	if !h.awaitingLiveness() || h.spawned.ID != spawnID {
		return // handled, stopped or respawned meanwhile
	}
	if _, err := s.store.GetWorkerTeardown(ctx, itemID); err == nil {
		return
	}
	insp := s.workers.inspector
	node := s.workerNode(ctx, item, cfg, h)
	st, err := insp.InspectWorker(ctx, itemID, node)
	missing := errors.Is(err, domain.ErrNotFound)
	if (err != nil && !missing) || (err == nil && !domain.WorkerStateDead(st.State)) {
		return
	}
	if s.workers.sparedByGrace(itemID, h.spawned, st) {
		return // removed since it was found dead; the sweep comes back
	}
	if missing && s.workers.awaitReason(itemID, spawnID) {
		return // stopped a moment ago and removed since; the sweep comes back
	}
	if !missing && domain.WorkerPreempted(st.ExitReason) && s.workers.awaitReason(itemID, spawnID) {
		return // its checkpoint receipt comes with the event; the sweep comes back
	}
	if missing {
		if _, err := s.store.GetQueuedSpawn(ctx, itemID); err == nil {
			return // Flow stopped while it requeued the worker, which starts again
		}
	}

	p := deathPayload{WorkItemID: itemID, SpawnEventID: spawnID, LogError: logReasonNotFound}
	typ := domain.AuditEventWorkerReaped
	if !missing {
		typ = domain.AuditEventWorkerExited
		p.VMName, p.VMID, p.Node, p.State = st.VMName, st.VMID, st.Node, st.State
		p.ExitCode, p.ExitReason, p.StoppedAt = st.LastExitCode, st.ExitReason, st.StoppedAt
		// Snapshot before the VM (and its logs) are deleted.
		p.LogTail, p.LogError = s.snapshotWorkerLogs(ctx, itemID, node, crashLogTailLines, crashLogMaxBytes)
		if p.LogTail != "" {
			p.LogSavedAt = timePtr(s.workers.now())
		}
	}
	earlierLog := false
	if p.LogTail == "" {
		if tail, at := s.workers.savedTail(itemID, spawnID); tail != "" {
			p.LogTail, p.LogSavedAt, p.LogError, earlierLog = tail, timePtr(at), "", true
		}
	}
	if ev := s.workers.knownEvent(itemID, spawnID); ev != nil {
		p.RuntimeEvent = ev.Type
		if p.ExitCode == nil {
			p.ExitCode = ev.ExitCode
		}
		if p.ExitReason == "" {
			p.ExitReason = ev.Reason
		}
		if p.VMName == "" {
			p.VMName, p.VMID, p.Node = ev.VMName, ev.VMID, ev.Node
		}
	}
	p.NotifyChannel = s.workerNotifyChannel(ctx, inst, cfg, item)

	signInRejected := p.ExitCode != nil && *p.ExitCode == domain.WorkerExitSignInRejected
	if id, generation := spawnedProvider(h.spawned); signInRejected && !missing && id != "" && s.workers.releaser != nil &&
		s.mayRequeueRejected(ctx, inst, itemID, id, generation) {
		s.requeueRejectedWorker(ctx, inst, cfg, item, p, id, generation)
		return
	}
	route := spawnedRouting(h.spawned)
	if signInRejected && route.CredentialShare != "" {
		s.failoverSignIn(ctx, inst, cfg, item, typ, p, route)
		return
	}
	limitReached := p.ExitCode != nil && *p.ExitCode == domain.WorkerExitLimitReached
	if limitReached {
		s.noteExhaustedAccount(&p, route)
	}
	if limitReached && route.CandidateID != "" && s.workers.releaser != nil {
		s.failoverExhaustedWorker(ctx, inst, cfg, item, typ, p, route)
		return
	}
	if !signInRejected && !limitReached && s.notePreemption(&p) && s.resumePreempted(ctx, inst, cfg, item, node, &p, route) {
		return
	}

	// Persist the teardown first so a crash from here on still removes the
	// VM and clones; then record the death, which is the dedup marker.
	rec := s.putTeardown(ctx, item, node, false)
	s.recordWorkerDeath(ctx, inst, typ, p)
	if limitReached {
		s.reportLimit(ctx, item, p, route)
	}
	var exitCode any
	if p.ExitCode != nil {
		exitCode = *p.ExitCode
	}
	log.Warn("worker died while its work item needed it", "work_item", itemID, "event", typ, "exit_code", exitCode, "reason", p.ExitReason)
	_ = s.attemptTeardown(ctx, inst, rec, "")

	what := "exited"
	if missing {
		what = "disappeared (reaped by the runtime or removed externally)"
	}
	var details []string
	if p.ExitCode != nil {
		detail := fmt.Sprintf("exit code %d", *p.ExitCode)
		if signInRejected {
			detail += ": the model sign-in was rejected or is missing"
		}
		if limitReached {
			detail += ": the account's rate limit or quota is used up"
		}
		details = append(details, detail)
	}
	if p.ExitReason != "" {
		details = append(details, "reason: "+chatReason(p.ExitReason, p.Node))
	}
	if p.Preempted {
		details = append(details, fmt.Sprintf("its host was taken away %d times in a row, so Flow does not start it again by itself", p.Preemptions))
	}
	if len(details) > 0 {
		what += " (" + strings.Join(details, ", ") + ")"
	}
	logs := workerLogsHint(itemID)
	if earlierLog {
		logs += " (last saved " + p.LogSavedAt.Format(time.RFC3339) + ")"
	}
	if p.LogTail == "" {
		// The reason can name runtime nodes, so it stays out of chat.
		logs = fmt.Sprintf("no logs were returned by the server (details: `flow items worker inspect %s`)", itemID)
	}
	s.postWorkerNotice(ctx, inst, p.NotifyChannel, item, what, logs)
}

// recordWorkerDeath records and counts the death of a worker that its work item
// still needed.
func (s *Service) recordWorkerDeath(ctx context.Context, inst *domain.WorkflowInstance, typ domain.AuditEventType, p deathPayload) {
	_ = s.endLeases(ctx, p.WorkItemID)
	s.recordAudit(ctx, inst, domain.AuditEvent{Type: typ, WorkflowID: inst.ID, Payload: mustMarshalJSON(p)})
	s.endStartedRun(ctx, p.WorkItemID, runEndOfDeath(p))
	reason := domain.WorkerExitReason(p.ExitCode, p.RuntimeEvent == domain.WorkerEventReaped)
	if p.Preempted {
		reason = domain.WorkerExitReasonPreempted
	}
	s.metrics.WorkerExited(inst.ID, reason)
}

// snapshotWorkerLogs returns the tail of a worker's logs, at most maxLines lines
// and maxBytes bytes, or the reason there is none. Some runtimes answer with an
// empty log when they did not capture the output, so an empty log needs a reason
// too.
func (s *Service) snapshotWorkerLogs(ctx context.Context, itemID, node string, maxLines, maxBytes int) (tail, reason string) {
	r := s.readWorkerLogs(ctx, itemID, node, maxLines, maxBytes)
	if r.tail != "" {
		return r.tail, ""
	}
	return "", r.problem
}

// logRead is the result of reading a worker's log. problem says why tail is
// empty, or that reading broke off after it.
type logRead struct{ tail, problem string }

func (r logRead) complete() bool { return r.tail != "" && r.problem == "" }

func (s *Service) readWorkerLogs(ctx context.Context, itemID, node string, maxLines, maxBytes int) logRead {
	rc, err := s.workers.inspector.WorkerLogs(ctx, itemID, node, domain.WorkerLogsOpts{Tail: maxLines})
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return logRead{problem: logReasonNotFound}
		}
		return logRead{problem: err.Error()}
	}
	defer rc.Close()
	// Read more than we keep, in case the runtime ignores tail.
	b, err := io.ReadAll(io.LimitReader(rc, 4<<20))
	var r logRead
	if err != nil {
		r.problem = err.Error()
	}
	if len(bytes.TrimSpace(b)) == 0 {
		if r.problem == "" {
			r.problem = logReasonEmpty
		}
		return r
	}
	r.tail = boundTail(b, maxLines, maxBytes)
	return r
}

// boundTail keeps at most maxLines trailing lines and maxBytes bytes of b,
// cutting at a line boundary where possible. Postgres cannot store NUL bytes, so
// they are dropped.
func boundTail(b []byte, maxLines, maxBytes int) string {
	if len(b) > maxBytes {
		b = b[len(b)-maxBytes:]
		if i := bytes.IndexByte(b, '\n'); i >= 0 && i < len(b)-1 {
			b = b[i+1:]
		}
	}
	return strings.ReplaceAll(strings.ToValidUTF8(tailLines(string(b), maxLines), "�"), "\x00", "")
}

// workerNotifyChannel picks the chat channel for worker notices: the item's
// notify_channel field, the runtime config notify_channel, the chat
// integration channel, the default channel if there is one, the repository
// name (runtime.repo / item combine_repo / combine.repo), then the bound
// project name.
func (s *Service) workerNotifyChannel(ctx context.Context, inst *domain.WorkflowInstance, cfg runtimeInstanceConfig, item *domain.WorkItem) string {
	candidates := []func() string{
		func() string { return stringField(item.Fields, "notify_channel") },
		func() string { return cfg.NotifyChannel },
		func() string { return instanceConfig(inst, "chat").Channel },
		func() string { return s.defaultNotifyChannel },
		func() string { return workerRepo(cfg, inst, item) },
		func() string {
			if inst == nil || inst.ProjectID == "" {
				return ""
			}
			if p, err := s.store.GetProject(context.WithoutCancel(ctx), inst.ProjectID); err == nil && p != nil {
				return p.Name
			}
			return ""
		},
	}
	for _, c := range candidates {
		if ch := strings.TrimPrefix(strings.TrimSpace(c()), "#"); ch != "" {
			return ch
		}
	}
	return ""
}

// workerLogsHint is the notice text pointing at a worker's logs.
func workerLogsHint(itemID string) string {
	return fmt.Sprintf("`flow items worker logs %s`", itemID)
}

// postWorkerNotice posts a worker failure notice with recovery hints, pinging
// the configured handles; logs says where the logs are or that there are none.
func (s *Service) postWorkerNotice(ctx context.Context, inst *domain.WorkflowInstance, channel string, item *domain.WorkItem, what, logs string) {
	s.postWorkerMessage(ctx, inst, channel, item, notifyMentions(inst, item), fmt.Sprintf("⚠️ Flow worker for %s %s.\nLogs: %s · Restart: `flow items worker restart %s`",
		itemLabel(item), what, logs, item.ID))
}

// itemLabel names a work item in a notice: its ID and shortened title.
func itemLabel(item *domain.WorkItem) string {
	title := strings.TrimSpace(strings.Split(item.Title, "\n")[0])
	return fmt.Sprintf("%s (%s)", item.ID, truncate(title, 120))
}

// postWorkerMessage posts msg about a worker, if there is somewhere to post
// it. Empty mentions ping nobody.
func (s *Service) postWorkerMessage(ctx context.Context, inst *domain.WorkflowInstance, channel string, item *domain.WorkItem, mentions []string, msg string) {
	if s.chat == nil || channel == "" {
		log.Info("worker notice not posted (no chat provider or channel)", "work_item", item.ID, "channel", channel)
		return
	}
	_, err := s.postNotice(context.WithoutCancel(ctx), inst,
		domain.ChatNotice{Channel: channel, Content: msg, Mentions: mentions},
		map[string]any{"work_item_id": item.ID})
	if err != nil {
		log.Warn("worker notice failed", "work_item", item.ID, "channel", channel, "err", err)
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

func utf8RuneStart(b byte) bool { return b&0xC0 != 0x80 }

// watchWorkerEvents subscribes to runtime worker events when the launcher
// supports them; nil otherwise (the liveness sweep remains the fallback).
func (s *Service) watchWorkerEvents(ctx context.Context) <-chan domain.WorkerEvent {
	if s.workers == nil || s.workers.watcher == nil || s.workers.inspector == nil {
		return nil
	}
	ch, err := s.workers.watcher.WatchWorkerEvents(ctx, "")
	if err != nil {
		log.Warn("worker events unavailable; relying on the liveness sweep", "err", err)
		return nil
	}
	return ch
}
