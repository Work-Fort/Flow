// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"bytes"
	"cmp"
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

	toolVMRemovedWithWorker = "worker_removed"
	toolVMRemovedByHold     = "hold"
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
	MaxDurationSec  int    `json:"max_duration_sec"`
	StoppedTTLSec   int    `json:"stopped_ttl_sec"`
	User            string `json:"user"`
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
	for _, f := range []struct {
		name  string
		value int
	}{{"cores", c.Cores}, {"memory_mib", c.MemoryMiB}, {"max_duration_sec", c.MaxDurationSec}, {"stopped_ttl_sec", c.StoppedTTLSec}} {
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
// queue, so the removal of the worker, which starts after such a stop or hold,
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
	grant, err := s.workers.toolVMs.EnsureToolVM(ctx, domain.ToolVMSpec{
		WorkItemID: req.WorkItemID, InstanceID: inst.ID, AttemptID: req.SpawnAttemptID, NodeURL: run.NodeURL,
		Image: c.Image, DependencyDrive: c.DependencyDrive, Resources: resources,
		Cores: c.Cores, MemoryMiB: c.MemoryMiB, RootSize: c.RootSize, NetworkID: c.NetworkID,
		// Without a limit of its own, it may run as long as the worker.
		MaxDurationSec: cmp.Or(c.MaxDurationSec, s.workerDefaults().WorkerSizing.Override(cfg.WorkerSizing).MaxDurationSec),
		StoppedTTLSec:  c.StoppedTTLSec, User: c.User,
	})
	if err != nil {
		log.Warn("worker tool VM not ready", "work_item", req.WorkItemID, "err", err)
		return nil, err
	}
	if s.recordedToolVM(ctx, inst.ID, req.WorkItemID) != grant.VMID {
		log.Info("worker tool VM created", "work_item", req.WorkItemID, "vm_id", grant.VMID, "node", grant.Node)
		s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventWorkerToolVMCreated, WorkflowID: inst.ID, Payload: mustMarshalJSON(map[string]any{
			"work_item_id": req.WorkItemID, "worker_run_id": run.ID, "vm_id": grant.VMID, "vm_name": grant.VMName, "node": grant.Node, "image": c.Image,
		})})
	}
	return grant, nil
}

// recordedToolVM returns the ID of the item's tool VM that the audit log has as
// created and not as removed, or "".
func (s *Service) recordedToolVM(ctx context.Context, instanceID, itemID string) string {
	vmID := ""
	for _, typ := range []domain.AuditEventType{domain.AuditEventWorkerToolVMCreated, domain.AuditEventWorkerToolVMRemoved} {
		events, err := s.store.ListAuditEventsFiltered(ctx, domain.AuditFilter{WorkflowID: instanceID, EventType: string(typ)})
		if err != nil {
			log.Warn("worker tool VM: audit history", "work_item", itemID, "err", err)
			return ""
		}
		for _, e := range events {
			var p struct {
				WorkItemID string `json:"work_item_id"`
				VMID       string `json:"vm_id"`
			}
			if json.Unmarshal(e.Payload, &p) != nil || p.WorkItemID != itemID {
				continue
			}
			switch {
			case typ == domain.AuditEventWorkerToolVMCreated:
				vmID = p.VMID
			case p.VMID == vmID:
				vmID = ""
			}
		}
	}
	return vmID
}

// removeToolVM ends the exec tokens of an item's tool VM and removes it. It runs on
// the item's op queue. Without tool_vm and without a recorded VM it does nothing.
func (s *Service) removeToolVM(ctx context.Context, inst *domain.WorkflowInstance, instanceID, itemID, node, reason string) error {
	if s.workers.toolVMs == nil {
		return nil
	}
	recorded := s.recordedToolVM(ctx, instanceID, itemID)
	if cfg, _ := runtimeConfig(inst); recorded == "" && len(cfg.ToolVM) == 0 {
		return nil
	}
	vm, err := s.workers.toolVMs.RemoveToolVM(ctx, itemID, node)
	if err != nil {
		return fmt.Errorf("remove the tool VM: %w", err)
	}
	if vm == nil && recorded == "" {
		return nil
	}
	payload := map[string]any{"work_item_id": itemID, "vm_id": recorded, "reason": reason}
	if vm != nil {
		payload["vm_id"], payload["vm_name"], payload["node"] = vm.VMID, vm.VMName, vm.Node
	}
	log.Info("worker tool VM removed", "work_item", itemID, "vm_id", payload["vm_id"], "reason", reason)
	s.recordAudit(context.WithoutCancel(ctx), inst, domain.AuditEvent{Type: domain.AuditEventWorkerToolVMRemoved, WorkflowID: instanceID, Payload: mustMarshalJSON(payload)})
	return nil
}

// toolVMHeld starts the removal of the tool VM of a worker with a new hold.
func (s *Service) toolVMHeld(ctx context.Context, h *domain.Hold) {
	if h.TargetKind == domain.HoldTargetWorker {
		s.removeHeldToolVM(context.WithoutCancel(ctx), strings.TrimPrefix(h.TargetID, "wkr_"))
	}
}

// removeHeldToolVM removes the tool VM of a worker that is held now. If that
// fails, the liveness sweep tries again while the hold is open.
func (s *Service) removeHeldToolVM(ctx context.Context, itemID string) {
	if s.workers == nil || s.workers.toolVMs == nil {
		return
	}
	item, inst, _, cfg, ok, err := s.itemWorkerContext(ctx, itemID)
	if err != nil || !ok || len(cfg.ToolVM) == 0 {
		return
	}
	s.runWorkerOp(itemID, func(ctx context.Context) {
		if _, held := s.workerHeld(ctx, itemID); !held {
			return
		}
		if err := s.removeToolVM(ctx, inst, inst.ID, itemID, s.workerNode(ctx, item, cfg, nil), toolVMRemovedByHold); err != nil {
			log.Warn("tool VM of a held worker not removed; Flow tries again", "work_item", itemID, "err", err)
		}
	})
}

// sweepHeldToolVM is removeHeldToolVM for a tool VM that is left although the
// worker is held.
func (s *Service) sweepHeldToolVM(ctx context.Context, cfg runtimeInstanceConfig, item *domain.WorkItem) {
	if s.workers.toolVMs == nil || len(cfg.ToolVM) == 0 {
		return
	}
	if _, held := s.workerHeld(ctx, item.ID); !held {
		return
	}
	if _, err := s.workers.toolVMs.InspectToolVM(ctx, item.ID, s.workerNode(ctx, item, cfg, nil)); err == nil {
		s.removeHeldToolVM(ctx, item.ID)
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
	recorded := s.recordedToolVM(ctx, item.InstanceID, item.ID)
	if recorded == "" && len(cfg.ToolVM) == 0 {
		return nil
	}
	vm, err := s.workers.toolVMs.InspectToolVM(ctx, item.ID, s.workerNode(ctx, item, cfg, nil))
	switch {
	case err == nil:
		return &WorkerToolVMInfo{ToolVM: *vm}
	case errors.Is(err, domain.ErrNotFound) && recorded == "":
		return nil
	case errors.Is(err, domain.ErrNotFound):
		return &WorkerToolVMInfo{ToolVM: domain.ToolVM{VMID: recorded, State: domain.WorkerStateMissing}}
	}
	return &WorkerToolVMInfo{ToolVM: domain.ToolVM{VMID: recorded, State: "unknown"}, Error: err.Error()}
}
