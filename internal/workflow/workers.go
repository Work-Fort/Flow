// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RuntimeAdapterType is the integration_configs adapter_type that opts a
// workflow instance into ephemeral per-work-item worker VMs.
const RuntimeAdapterType = "runtime"

// DefaultWorkerSteps lists the step keys during which a work item keeps a
// worker runtime alive when the instance config does not override it.
var DefaultWorkerSteps = []string{"in_progress"}

// DefaultWorkerEnv is the base environment for every worker VM: an unattached
// Sharkfin identity (the worker reports through Flow, not chat) running the
// Claude ACP agent.
func DefaultWorkerEnv() map[string]string {
	return map[string]string{
		"ADJUTANT_SHARKFIN_HANDLE": "",
		"ADJUTANT_ACP_MODE":        "claude-agent-acp",
	}
}

// workerOpTimeout bounds one asynchronous spawn/teardown (image pulls and
// btrfs clones can be slow, but must not hang forever).
const workerOpTimeout = 10 * time.Minute

// teardownRetryDelays are the waits between attempts to tear a worker down,
// long enough to ride out a brief runtime outage.
var teardownRetryDelays = []time.Duration{5 * time.Second, 30 * time.Second, 2 * time.Minute}

// WorkerDefaults are daemon-level worker settings that per-instance config
// may override.
type WorkerDefaults struct {
	Image  string
	Shares []string
	Env    map[string]string
	// NetworkID is the network (ID or name) workers join.
	NetworkID string
	domain.WorkerSizing
}

// runtimeInstanceConfig is the per-instance "runtime" integration config.
type runtimeInstanceConfig struct {
	// MasterDrive is the warm repo state drive to clone (default <repo>-state).
	MasterDrive string `json:"master_drive"`
	// SecretsDrive is the repo secrets drive to clone (default <repo>-secrets).
	SecretsDrive string `json:"secrets_drive"`
	// AllowLiveMaster permits a crash-consistent clone of a master drive
	// that a running VM holds read-write (default true).
	AllowLiveMaster *bool `json:"allow_live_master"`
	// NodeURL pins placement to one configured Nexus endpoint.
	NodeURL string `json:"node_url"`
	// Image overrides the daemon --nexus-vm-image.
	Image string `json:"image"`
	// Repo names the repository for drive defaults (default: item
	// combine_repo field, then the instance combine config repo).
	Repo string `json:"repo"`
	// Env is merged over the daemon defaults.
	Env map[string]string `json:"env"`
	// Shares, when non-nil, replaces the daemon default host shares.
	Shares []string `json:"shares"`
	// WorkerSteps lists step keys during which the worker stays up.
	WorkerSteps []string `json:"worker_steps"`
	// NetworkID overrides the daemon --nexus-network.
	NetworkID string `json:"network_id,omitempty"`
	// WorkerSizing overrides the daemon's --nexus-vm-* limits per setting.
	domain.WorkerSizing
}

type workerState struct {
	launcher domain.WorkerLauncher
	defaults WorkerDefaults
	// sync runs operations inline (tests); production runs them async so
	// a transition never waits on VM boot.
	sync bool
	// retryDelays are the waits between teardown attempts.
	retryDelays []time.Duration
	wg          sync.WaitGroup
	mu          sync.Mutex
	tail        map[string]chan struct{} // work item ID -> done signal of its latest queued op
}

// WithWorkers enables ephemeral worker VMs for instances that carry a
// "runtime" integration config. launcher may be nil (feature off).
func (s *Service) WithWorkers(launcher domain.WorkerLauncher, defaults WorkerDefaults) *Service {
	if launcher == nil {
		s.workers = nil
		return s
	}
	s.workers = &workerState{launcher: launcher, defaults: defaults, tail: map[string]chan struct{}{},
		retryDelays: teardownRetryDelays}
	return s
}

// WaitWorkers blocks until in-flight asynchronous worker operations finish.
func (s *Service) WaitWorkers() {
	if s.workers != nil {
		s.workers.wg.Wait()
	}
}

func runtimeConfig(inst *domain.WorkflowInstance) (runtimeInstanceConfig, bool) {
	if inst == nil {
		return runtimeInstanceConfig{}, false
	}
	for _, ic := range inst.IntegrationConfigs {
		if !strings.EqualFold(ic.AdapterType, RuntimeAdapterType) {
			continue
		}
		var cfg runtimeInstanceConfig
		if len(ic.Config) > 0 {
			if err := json.Unmarshal(ic.Config, &cfg); err != nil {
				log.Warn("invalid runtime integration config; workers disabled for instance", "instance", inst.ID, "err", err)
				return runtimeInstanceConfig{}, false
			}
		}
		return cfg, true
	}
	return runtimeInstanceConfig{}, false
}

// reconcileWorker spawns a worker when a committed transition enters the
// worker steps and tears it down when it leaves them. It never fails the
// transition: outcomes are recorded as audit events.
func (s *Service) reconcileWorker(tmpl *domain.WorkflowTemplate, inst *domain.WorkflowInstance, item *domain.WorkItem, transitionID string) {
	cfg, ok := runtimeConfig(inst)
	if !ok || tmpl == nil || item == nil {
		return
	}
	if s.workers == nil {
		log.Warn("instance has runtime config but no worker launcher is configured (set --nexus-urls)", "instance", inst.ID)
		return
	}
	var tr *domain.Transition
	for i := range tmpl.Transitions {
		if tmpl.Transitions[i].ID == transitionID {
			tr = &tmpl.Transitions[i]
			break
		}
	}
	if tr == nil {
		return
	}
	keys := make(map[string]string, len(tmpl.Steps))
	for _, st := range tmpl.Steps {
		keys[st.ID] = st.Key
	}
	steps := cfg.WorkerSteps
	if len(steps) == 0 {
		steps = DefaultWorkerSteps
	}
	wasIn := slices.Contains(steps, keys[tr.FromStepID])
	nowIn := slices.Contains(steps, keys[tr.ToStepID])

	switch {
	case nowIn && !wasIn:
		spec := s.workerSpec(cfg, inst, item)
		s.runWorkerOp(item.ID, func(ctx context.Context) { s.spawnWorker(ctx, inst, spec, transitionID) })
	case wasIn && !nowIn:
		itemID, instID, node := item.ID, item.InstanceID, cfg.NodeURL
		s.runWorkerOp(item.ID, func(ctx context.Context) { s.teardownWorker(ctx, inst, itemID, instID, node, transitionID) })
	}
}

func (s *Service) workerSpec(cfg runtimeInstanceConfig, inst *domain.WorkflowInstance, item *domain.WorkItem) domain.WorkerSpec {
	repo := strings.TrimSpace(cfg.Repo)
	if repo == "" {
		repo = stringField(item.Fields, "combine_repo")
	}
	if repo == "" {
		repo = strings.TrimSpace(instanceConfig(inst, "combine").Repo)
	}
	repo = path.Base(strings.TrimSuffix(strings.TrimSuffix(repo, "/"), ".git"))
	if repo == "." || repo == "/" {
		repo = ""
	}
	master, secrets := strings.TrimSpace(cfg.MasterDrive), strings.TrimSpace(cfg.SecretsDrive)
	if master == "" && repo != "" {
		master = repo + "-state"
	}
	if secrets == "" && repo != "" {
		secrets = repo + "-secrets"
	}

	d := s.workers.defaults
	env := DefaultWorkerEnv()
	maps.Copy(env, d.Env)
	maps.Copy(env, cfg.Env)
	env["FLOW_WORK_ITEM_ID"] = item.ID
	env["FLOW_INSTANCE_ID"] = item.InstanceID

	shares := d.Shares
	if cfg.Shares != nil {
		shares = cfg.Shares
	}
	image := strings.TrimSpace(cfg.Image)
	if image == "" {
		image = d.Image
	}
	allowLiveMaster := cfg.AllowLiveMaster == nil || *cfg.AllowLiveMaster
	return domain.WorkerSpec{
		WorkItemID:      item.ID,
		InstanceID:      item.InstanceID,
		MasterDrive:     master,
		SecretsDrive:    secrets,
		AllowLiveMaster: allowLiveMaster,
		NetworkID:       cmp.Or(strings.TrimSpace(cfg.NetworkID), d.NetworkID),
		WorkerSizing:    d.WorkerSizing.Override(cfg.WorkerSizing),
		NodeURL:         strings.TrimSpace(cfg.NodeURL),
		Image:           image,
		Env:             env,
		Shares:          slices.Clone(shares),
	}
}

// runWorkerOp runs op for a work item strictly after every op previously
// queued for the same item (FIFO), so a quick spawn→teardown pair can never
// run out of order and strand a VM. Different items run concurrently.
func (s *Service) runWorkerOp(itemID string, op func(ctx context.Context)) {
	w := s.workers
	run := func() {
		ctx, cancel := context.WithTimeout(context.Background(), workerOpTimeout)
		defer cancel()
		op(ctx)
	}
	if w.sync {
		run()
		return
	}
	done := make(chan struct{})
	w.mu.Lock()
	prev := w.tail[itemID]
	w.tail[itemID] = done
	w.mu.Unlock()

	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		if prev != nil {
			<-prev
		}
		run()
		close(done)
		w.mu.Lock()
		if w.tail[itemID] == done {
			delete(w.tail, itemID)
		}
		w.mu.Unlock()
	}()
}

func (s *Service) spawnWorker(ctx context.Context, inst *domain.WorkflowInstance, spec domain.WorkerSpec, transitionID string) {
	payload := map[string]any{"work_item_id": spec.WorkItemID, "transition_id": transitionID}
	h, err := s.workers.launcher.SpawnWorker(ctx, spec)
	if err != nil {
		log.Warn("worker spawn failed", "work_item", spec.WorkItemID, "err", err)
		payload["error"] = err.Error()
		s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventWorkerSpawnFailed, WorkflowID: spec.InstanceID, Payload: mustMarshalJSON(payload)})
		return
	}
	log.Info("worker spawned", "work_item", spec.WorkItemID, "vm", h.VMName, "node", h.Node)
	payload["vm_name"], payload["vm_id"], payload["node"], payload["image"] = h.VMName, h.VMID, h.Node, spec.Image
	s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventWorkerSpawned, WorkflowID: spec.InstanceID, Payload: mustMarshalJSON(payload)})
}

// teardownWithRetry tears a worker down, retrying failures a bounded number of
// times. Retries live in memory, so they do not survive a Flow restart. Later
// operations for the same item stay queued behind them.
func (s *Service) teardownWithRetry(ctx context.Context, itemID, node string) (attempts int, err error) {
	delays := s.workers.retryDelays
	for {
		attempts++
		err = s.workers.launcher.TeardownWorker(ctx, itemID, node)
		// A validation error (e.g. an unconfigured node_url) cannot succeed later.
		if err == nil || errors.Is(err, domain.ErrValidation) || attempts > len(delays) {
			return attempts, err
		}
		log.Warn("worker teardown failed, will retry", "work_item", itemID, "attempt", attempts, "err", err)
		select {
		case <-ctx.Done():
			return attempts, err
		case <-time.After(delays[attempts-1]):
		}
	}
}

func (s *Service) teardownWorker(ctx context.Context, inst *domain.WorkflowInstance, itemID, instanceID, node, transitionID string) {
	payload := map[string]any{"work_item_id": itemID, "transition_id": transitionID}
	attempts, err := s.teardownWithRetry(ctx, itemID, node)
	payload["attempts"] = attempts
	if err != nil {
		log.Warn("worker teardown failed", "work_item", itemID, "err", err)
		payload["error"] = err.Error()
		s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventWorkerTeardownFailed, WorkflowID: instanceID, Payload: mustMarshalJSON(payload)})
		return
	}
	log.Info("worker torn down", "work_item", itemID)
	s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventWorkerTornDown, WorkflowID: instanceID, Payload: mustMarshalJSON(payload)})
}
