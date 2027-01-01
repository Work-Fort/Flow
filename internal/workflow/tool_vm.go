// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Tool VMs: the runner of a worker keeps all credentials in its own VM and runs
// the agent's tools in a second one, which has none. Flow creates that one when
// the runner asks for it, hands the runner the right to exec in it, and removes it
// with the worker. Flow never stores or logs that right, and never runs anything
// in the VM itself.

const (
	// ToolVMBudget is more than CreateWorkerToolVM takes, unless the worker's own
	// start or removal is still running.
	ToolVMBudget = toolVMCreateTimeout + 15*time.Second
	// toolVMCreateTimeout bounds the creation of a tool VM.
	toolVMCreateTimeout = 3 * time.Minute
)

// toolVMConfig is tool_vm in an instance's runtime config.
type toolVMConfig struct {
	Image string `json:"image"`
	// DependencyDrive has toolchains and package caches. It is attached read-only.
	DependencyDrive string `json:"dependency_drive"`
	Cores           int    `json:"cores"`
	MemoryMiB       int    `json:"memory_mib"`
	RootSize        string `json:"root_size"`
	NetworkID       string `json:"network_id"`
	// MaxDurationSec is unlimited if 0, and that of the worker's VM if left out.
	MaxDurationSec *int   `json:"max_duration_sec"`
	StoppedTTLSec  int    `json:"stopped_ttl_sec"`
	User           string `json:"user"`
}

// parseToolVM reads tool_vm, which is nil if the instance has none.
func parseToolVM(raw json.RawMessage) (*toolVMConfig, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	invalid := func(format string, args ...any) error {
		return fmt.Errorf("%w: runtime config: tool_vm: %s", domain.ErrValidation, fmt.Sprintf(format, args...))
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, invalid("want an object")
	}
	for name := range fields {
		switch strings.ToLower(name) {
		case "shares", "secret_files":
			return nil, invalid("%s is not allowed: the tool VM must not see any credential", strings.ToLower(name))
		}
	}
	var c toolVMConfig
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return nil, invalid("%v", err)
	}
	for _, s := range []*string{&c.Image, &c.DependencyDrive, &c.RootSize, &c.NetworkID, &c.User} {
		*s = strings.TrimSpace(*s)
	}
	if c.Image == "" {
		return nil, invalid("image is required")
	}
	maxDuration := 0
	if c.MaxDurationSec != nil {
		maxDuration = *c.MaxDurationSec
	}
	for _, f := range []struct {
		name  string
		value int
	}{{"cores", c.Cores}, {"memory_mib", c.MemoryMiB}, {"max_duration_sec", maxDuration}, {"stopped_ttl_sec", c.StoppedTTLSec}} {
		if f.value < 0 || f.value > math.MaxInt32 {
			return nil, invalid("%s is out of range (got %d)", f.name, f.value)
		}
	}
	if err := checkToolVMUser(c.User); err != nil {
		return nil, invalid("%v", err)
	}
	return &c, nil
}

// checkToolVMUser accepts "", a UID or UID:GID, none of them 0.
func checkToolVMUser(user string) error {
	if user == "" {
		return nil
	}
	uid, gid, hasGroup := strings.Cut(user, ":")
	ids := []string{uid}
	if hasGroup {
		ids = append(ids, gid)
	}
	for _, id := range ids {
		n, err := strconv.ParseUint(id, 10, 32)
		if err != nil {
			return fmt.Errorf("user %q must be a numeric UID or UID:GID", user)
		}
		if n == 0 {
			return fmt.Errorf("user %q is root, which is not allowed", user)
		}
	}
	return nil
}

func checkToolVM(config json.RawMessage) error {
	var cfg struct {
		ToolVM json.RawMessage `json:"tool_vm"`
	}
	if json.Unmarshal(config, &cfg) != nil {
		return nil // a config that is no object has other checks
	}
	_, err := parseToolVM(cfg.ToolVM)
	return err
}

// WorkerToolVMRequest is a worker's call for its tool VM.
type WorkerToolVMRequest struct {
	WorkItemID string
	// CallerIDs are the authenticated caller's names.
	CallerIDs []string
	// SpawnAttemptID is the worker's FLOW_SPAWN_ATTEMPT_ID.
	SpawnAttemptID string
}

// CreateWorkerToolVM creates the tool VM of the calling worker's attempt, or finds
// it, and returns it with a new exec token. Only the item's current worker may
// call it, and only while nothing stops or holds that worker. It runs on the item's op
// queue, so the removal or hold of the VM, which starts after such a stop or hold,
// always sees the VM.
func (s *Service) CreateWorkerToolVM(ctx context.Context, req WorkerToolVMRequest) (*domain.ToolVMGrant, error) {
	if _, _, _, err := s.authorizeToolVM(ctx, req); err != nil {
		return nil, err
	}
	type result struct {
		grant *domain.ToolVMGrant
		err   error
	}
	done := make(chan result, 1)
	s.runWorkerOp(req.WorkItemID, func(opCtx context.Context) {
		if ctx.Err() != nil {
			return // nobody would get the token
		}
		opCtx, cancel := context.WithTimeout(opCtx, toolVMCreateTimeout)
		defer cancel()
		grant, err := s.ensureToolVM(opCtx, req)
		done <- result{grant, err}
	})
	select {
	case r := <-done:
		return r.grant, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// authorizeToolVM checks that the caller is the item's current worker and that this
// worker may run. It returns the worker's open run, too.
func (s *Service) authorizeToolVM(ctx context.Context, req WorkerToolVMRequest) (*domain.WorkflowInstance, runtimeInstanceConfig, *domain.WorkerRun, error) {
	var none runtimeInstanceConfig
	item, inst, tmpl, cfg, ok, err := s.itemWorkerContext(ctx, req.WorkItemID)
	if err != nil {
		return nil, none, nil, err
	}
	const what = "get its tool VM"
	if is, _ := isItemWorker(cfg, item.ID, req.CallerIDs); !ok || !is {
		return nil, none, nil, fmt.Errorf("%w: only the work item's own worker can %s", domain.ErrPermissionDenied, what)
	}
	if err := s.checkCurrentAttempt(ctx, item.ID, req.SpawnAttemptID, what); err != nil {
		return nil, none, nil, err
	}
	if s.workers == nil {
		return nil, none, nil, fmt.Errorf("%w: no worker runtime is configured", domain.ErrRuntimeUnavailable)
	}
	ended := fmt.Errorf("%w: this worker attempt has ended or is being stopped", domain.ErrPermissionDenied)
	if _, in := workerStepKeys(tmpl, cfg)[item.CurrentStepID]; !in {
		return nil, none, nil, ended
	}
	if _, err := s.store.GetWorkerTeardown(ctx, item.ID); err == nil {
		return nil, none, nil, ended
	} else if !errors.Is(err, domain.ErrNotFound) {
		return nil, none, nil, err
	}
	// A worker without a lease is one that Hive doesn't know.
	if l, err := s.store.GetWorkerLease(ctx, req.SpawnAttemptID); err == nil && !l.ActiveAt(s.workers.now()) {
		return nil, none, nil, ended
	} else if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return nil, none, nil, err
	}
	run, err := s.openRun(ctx, item.ID)
	if err != nil {
		return nil, none, nil, err
	}
	if run == nil {
		return nil, none, nil, ended
	}
	if held, ok := s.workerHeld(ctx, item.ID); ok {
		return nil, none, nil, fmt.Errorf("%w: %s", domain.ErrInvalidState, held.Error())
	}
	if s.vmsPaused(ctx, item.ID) {
		return nil, none, nil, fmt.Errorf("%w: the worker is stopped in Hive", domain.ErrInvalidState)
	}
	return inst, cfg, run, nil
}

func (s *Service) ensureToolVM(ctx context.Context, req WorkerToolVMRequest) (*domain.ToolVMGrant, error) {
	inst, cfg, run, err := s.authorizeToolVM(ctx, req) // again: it waited for its turn
	if err != nil {
		return nil, err
	}
	c, err := parseToolVM(cfg.ToolVM)
	if err != nil {
		return nil, err
	}
	if c == nil {
		return nil, fmt.Errorf("%w: the instance's runtime config has no tool_vm", domain.ErrValidation)
	}
	if s.workers.toolVMs == nil {
		return nil, fmt.Errorf("%w: this worker runtime has no tool VMs", domain.ErrValidation)
	}
	resources, err := s.workerResources(ctx, inst)
	if err != nil {
		return nil, fmt.Errorf("look up the instance's shares and drives: %w", err)
	}
	if err := s.releaseToolVM(ctx, req.WorkItemID, run.NodeURL); err != nil {
		return nil, err
	}
	recorded, err := s.recordedToolVM(ctx, inst.ID, req.WorkItemID)
	if err != nil {
		return nil, err
	}
	maxDuration := vmMaxDuration(s.workerTimeout(cfg)) // it may run as long as the worker
	if c.MaxDurationSec != nil {
		maxDuration = *c.MaxDurationSec
	}
	grant, err := s.workers.toolVMs.EnsureToolVM(ctx, domain.ToolVMSpec{
		WorkItemID: req.WorkItemID, InstanceID: inst.ID, AttemptID: req.SpawnAttemptID, NodeURL: run.NodeURL,
		Image: c.Image, DependencyDrive: c.DependencyDrive, Resources: resources,
		Cores: c.Cores, MemoryMiB: c.MemoryMiB, RootSize: c.RootSize, NetworkID: c.NetworkID,
		MaxDurationSec: maxDuration, StoppedTTLSec: c.StoppedTTLSec, User: c.User,
		Recorded: recorded,
		Made: func(vm domain.ToolVM) error {
			if recorded.VMID == vm.VMID {
				return nil
			}
			log.Info("worker tool VM created", "work_item", req.WorkItemID, "vm_id", vm.VMID, "node", vm.Node)
			return s.tryRecordAudit(ctx, inst, &domain.AuditEvent{Type: domain.AuditEventWorkerToolVMCreated, WorkflowID: inst.ID, Payload: mustMarshalJSON(map[string]any{
				"work_item_id": req.WorkItemID, "worker_run_id": run.ID, "vm_id": vm.VMID, "vm_name": vm.VMName, "drive_id": vm.DriveID, "node": vm.Node, "image": c.Image,
			})})
		},
	})
	if err != nil {
		log.Warn("worker tool VM not ready", "work_item", req.WorkItemID, "err", err)
		return nil, err
	}
	return grant, nil
}

// recordedToolVM returns the item's tool VM that the audit log has as created and
// not as removed, or zero.
func (s *Service) recordedToolVM(ctx context.Context, instanceID, itemID string) (domain.ToolVMRecord, error) {
	var rec domain.ToolVMRecord
	for _, typ := range []domain.AuditEventType{domain.AuditEventWorkerToolVMCreated, domain.AuditEventWorkerToolVMRemoved} {
		events, err := s.store.ListAuditEventsFiltered(ctx, domain.AuditFilter{WorkflowID: instanceID, EventType: string(typ)})
		if err != nil {
			return domain.ToolVMRecord{}, fmt.Errorf("read the recorded tool VM: %w", err)
		}
		for _, e := range events {
			var p struct {
				WorkItemID string `json:"work_item_id"`
				VMID       string `json:"vm_id"`
				DriveID    string `json:"drive_id"`
			}
			if json.Unmarshal(e.Payload, &p) != nil || p.WorkItemID != itemID {
				continue
			}
			switch {
			case typ == domain.AuditEventWorkerToolVMCreated:
				rec = domain.ToolVMRecord{VMID: p.VMID, DriveID: p.DriveID}
			case p.VMID == rec.VMID:
				rec = domain.ToolVMRecord{}
			}
		}
	}
	return rec, nil
}

// removeToolVM ends the exec tokens of an item's tool VM and removes it. It runs on
// the item's op queue. Without tool_vm and without a recorded VM it does nothing.
func (s *Service) removeToolVM(ctx context.Context, inst *domain.WorkflowInstance, instanceID, itemID, node string) error {
	if s.workers.toolVMs == nil {
		return nil
	}
	recorded, err := s.recordedToolVM(ctx, instanceID, itemID)
	if err != nil {
		return err
	}
	if cfg, _ := runtimeConfig(inst); recorded.VMID == "" && len(cfg.ToolVM) == 0 {
		return nil
	}
	ref := domain.ToolVMRef{WorkItemID: itemID, NodeURL: node, Recorded: recorded}
	if a, err := s.CurrentHoldAttempt(ctx, domain.HoldTargetWorker, "wkr_"+itemID); err != nil {
		return fmt.Errorf("remove the tool VM: read the worker's attempt: %w", err)
	} else if a != nil {
		ref.AttemptID = a.SpawnAttemptID
	}
	vm, err := s.workers.toolVMs.RemoveToolVM(ctx, ref)
	if err != nil {
		return fmt.Errorf("remove the tool VM: %w", err)
	}
	if vm == nil && recorded.VMID == "" {
		return nil
	}
	payload := map[string]any{"work_item_id": itemID, "vm_id": recorded.VMID}
	if vm != nil {
		payload["vm_id"], payload["vm_name"], payload["node"] = vm.VMID, vm.VMName, vm.Node
	}
	log.Info("worker tool VM removed", "work_item", itemID, "vm_id", payload["vm_id"])
	s.recordAudit(context.WithoutCancel(ctx), inst, domain.AuditEvent{Type: domain.AuditEventWorkerToolVMRemoved, WorkflowID: instanceID, Payload: mustMarshalJSON(payload)})
	return nil
}

// toolVMHeld starts to hold the tool VM of a worker with a new hold: its exec tokens
// end and it stops, and the VM and its workspace stay for the same attempt.
func (s *Service) toolVMHeld(ctx context.Context, h *domain.Hold) {
	if h.TargetKind == domain.HoldTargetWorker {
		s.holdToolVM(context.WithoutCancel(ctx), strings.TrimPrefix(h.TargetID, "wkr_"))
	}
}

// holdToolVM holds the tool VM of a worker that is held now. If that fails, the
// liveness sweep tries again while the hold is open.
func (s *Service) holdToolVM(ctx context.Context, itemID string) {
	s.toolVMOp(ctx, itemID, func(ctx context.Context, node string) {
		h, err := s.ActiveHold(ctx, domain.HoldTargetWorker, "wkr_"+itemID)
		switch {
		case err != nil:
		case h != nil:
			err = s.workers.toolVMs.HoldToolVM(ctx, itemID, node, h.ID, h.Reason)
		case s.vmsPaused(ctx, itemID):
			err = s.workers.toolVMs.HoldToolVM(ctx, itemID, node, pauseHoldID(itemID), "paused in Hive")
		}
		if err != nil && !errors.Is(err, domain.ErrNotFound) {
			log.Warn("tool VM of a held worker not held; Flow tries again", "work_item", itemID, "err", err)
		}
	})
}

// letToolVMGo ends the hold of a worker's tool VM once neither a hold nor a pause in
// Hive is left. The worker then asks for it again, which gives it a new token. That call
// ends a hold that is left, too.
func (s *Service) letToolVMGo(itemID string) {
	s.toolVMOp(context.Background(), itemID, func(ctx context.Context, node string) {
		if _, held := s.workerHeld(ctx, itemID); held || s.vmsPaused(ctx, itemID) {
			return
		}
		if err := s.releaseToolVM(ctx, itemID, node); err != nil {
			log.Warn("tool VM of a released worker is still held; the worker's next call for it tries again", "work_item", itemID, "err", err)
		}
	})
}

// toolVMOp runs op on the op queue of an item whose worker may have a tool VM.
func (s *Service) toolVMOp(ctx context.Context, itemID string, op func(ctx context.Context, node string)) {
	if s.workers == nil || s.workers.toolVMs == nil {
		return
	}
	item, _, _, cfg, ok, err := s.itemWorkerContext(ctx, itemID)
	if err != nil {
		log.Warn("tool VM: work item not read", "work_item", itemID, "err", err)
		return
	}
	if !ok {
		return
	}
	if len(cfg.ToolVM) == 0 {
		// The setting may be gone, but not the VM.
		if rec, err := s.recordedToolVM(ctx, item.InstanceID, itemID); err == nil && rec.VMID == "" {
			return
		}
	}
	s.runWorkerOp(itemID, func(ctx context.Context) { op(ctx, s.workerNode(ctx, item, cfg, nil)) })
}

// releaseToolVM ends Flow's hold of an item's tool VM, if it has one. Somebody else's
// hold stays, and is ErrInvalidState. It runs on the item's op queue.
func (s *Service) releaseToolVM(ctx context.Context, itemID, node string) error {
	vm, err := s.workers.toolVMs.InspectToolVM(ctx, itemID, node)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil || !vm.Held {
		return err
	}
	ours, err := s.isToolVMHold(ctx, itemID, vm)
	if err != nil {
		return err
	}
	if !ours {
		return fmt.Errorf("%w: the tool VM is held in Nexus, and not by Flow", domain.ErrInvalidState)
	}
	return s.workers.toolVMs.ReleaseToolVM(ctx, *vm)
}

// isToolVMHold reports whether vm is held for a hold of the item's worker, or
// for a pause in Hive.
func (s *Service) isToolVMHold(ctx context.Context, itemID string, vm *domain.ToolVM) (bool, error) {
	if !vm.Held || vm.HoldID == "" {
		return false, nil
	}
	if vm.HoldID == pauseHoldID(itemID) {
		return true, nil
	}
	h, err := s.store.GetHold(ctx, vm.HoldID)
	if errors.Is(err, domain.ErrNotFound) {
		return false, nil
	}
	return err == nil && h.TargetKind == domain.HoldTargetWorker && h.TargetID == "wkr_"+itemID, err
}

// sweepHeldToolVM is holdToolVM for a tool VM that isn't held or still runs although
// its worker is held.
func (s *Service) sweepHeldToolVM(ctx context.Context, cfg runtimeInstanceConfig, item *domain.WorkItem) {
	if s.workers.toolVMs == nil || len(cfg.ToolVM) == 0 {
		return
	}
	if _, held := s.workerHeld(ctx, item.ID); !held && !s.vmsPaused(ctx, item.ID) {
		return
	}
	vm, err := s.workers.toolVMs.InspectToolVM(ctx, item.ID, s.workerNode(ctx, item, cfg, nil))
	if err != nil {
		return
	}
	if ours, err := s.isToolVMHold(ctx, item.ID, vm); err == nil && (!ours || vm.State == domain.WorkerStateRunning) {
		s.holdToolVM(ctx, item.ID)
	}
}

// WorkerToolVMInfo is the tool VM of a worker, as Flow shows it.
type WorkerToolVMInfo struct {
	domain.ToolVM
	// Error says why Flow can't tell the state.
	Error string `json:"error,omitempty"`
}

// toolVMInfo returns nil if the item has no tool VM.
func (s *Service) toolVMInfo(ctx context.Context, cfg runtimeInstanceConfig, item *domain.WorkItem) *WorkerToolVMInfo {
	if s.workers == nil || s.workers.toolVMs == nil {
		return nil
	}
	recorded, err := s.recordedToolVM(ctx, item.InstanceID, item.ID)
	if err != nil {
		log.Warn("worker tool VM", "work_item", item.ID, "err", err)
	}
	if recorded.VMID == "" && len(cfg.ToolVM) == 0 {
		return nil
	}
	vm, err := s.workers.toolVMs.InspectToolVM(ctx, item.ID, s.workerNode(ctx, item, cfg, nil))
	switch {
	case err == nil:
		return &WorkerToolVMInfo{ToolVM: *vm}
	case errors.Is(err, domain.ErrNotFound) && recorded.VMID == "":
		return nil
	case errors.Is(err, domain.ErrNotFound):
		return &WorkerToolVMInfo{ToolVM: domain.ToolVM{VMID: recorded.VMID, State: domain.WorkerStateMissing}}
	}
	return &WorkerToolVMInfo{ToolVM: domain.ToolVM{VMID: recorded.VMID, State: "unknown"}, Error: err.Error()}
}
