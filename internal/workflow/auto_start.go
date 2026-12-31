// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/background"
	"github.com/Work-Fort/Flow/internal/domain"
)

// Auto start: an instance whose runtime config sets auto_start to true starts its
// ready items by itself, as service-flow, while fewer than max_parallel of its
// items are in worker steps. The check runs after an item is created, after
// its bucket, milestone, rank or assignee changes, after item.unblocked, after a
// transition that leaves a worker step, and once per instance at daemon start.
// See auto_start_unblocked.go for what happens when an item's last blocker is done.
// Items that need no worker (needsNoWorker) are passed over everywhere.

const (
	// autoStartActor is who starts the items.
	autoStartActor = "service-flow"
	// autoStartReason is the reason on the transition history of a start.
	autoStartReason = "auto_start"
	// autoStartTimeout bounds one check.
	autoStartTimeout = 2 * time.Minute
)

const (
	// umbrellaTag marks an item that only groups other items.
	umbrellaTag = "umbrella"
	// noWorkerField is the item field that, when true, does the same for any item.
	noWorkerField = "no_worker"
)

// needsNoWorker reports whether auto start leaves the item to people: it is an
// umbrella item, or its no_worker field is true.
func needsNoWorker(item *domain.WorkItem) bool {
	return slices.Contains(item.Tags, umbrellaTag) || boolField(item.Fields, noWorkerField)
}

type autoStartState struct {
	wg    background.Group
	locks sync.Map // instance ID -> *sync.Mutex
	// personMu makes concurrent skips of an item post one notice (person.go).
	personMu sync.Mutex
}

// maxParallel is how many items may be in worker steps at once.
func (c runtimeInstanceConfig) maxParallel() int {
	if c.MaxParallel == nil {
		return 1
	}
	return *c.MaxParallel
}

// CheckInstanceAutoStart refuses a runtime config with an unknown auto_start
// mode, or a max_parallel or unblocked_sweep_limit below 1.
func (s *Service) CheckInstanceAutoStart(configs []domain.IntegrationConfig) error {
	if err := checkAutoStartMode(configs); err != nil {
		return err
	}
	inst := &domain.WorkflowInstance{IntegrationConfigs: configs}
	cfg, ok := runtimeConfig(inst)
	if !ok {
		return nil
	}
	if cfg.MaxParallel != nil && *cfg.MaxParallel < 1 {
		return fmt.Errorf("%w: runtime config: max_parallel must be at least 1", domain.ErrValidation)
	}
	if cfg.UnblockedSweepLimit != nil && *cfg.UnblockedSweepLimit < 1 {
		return fmt.Errorf("%w: runtime config: unblocked_sweep_limit must be at least 1", domain.ErrValidation)
	}
	return nil
}

// WaitAutoStart waits for the auto start checks and sweeps in progress,
// including those that StartAutoStart still has to start.
func (s *Service) WaitAutoStart() { s.autoStart.wg.Wait() }

// checkAutoStart starts a check of the instance in the background. It is cheap
// for instances without auto_start true.
func (s *Service) checkAutoStart(ctx context.Context, instID string) {
	if s.cannotStartWorkers() || instID == "" {
		return
	}
	inst, err := s.store.GetInstance(ctx, instID)
	if err != nil {
		return
	}
	if cfg, ok := runtimeConfig(inst); !ok || cfg.AutoStart != autoStartAll {
		return
	}
	ctx = context.WithoutCancel(ctx)
	s.autoStart.wg.Go(func() {
		ctx, cancel := context.WithTimeout(ctx, autoStartTimeout)
		defer cancel()
		s.autoStartCheck(ctx, instID)
	})
}

// CheckAutoStart starts a check of the instance in the background, for
// example after its runtime config changed.
func (s *Service) CheckAutoStart(ctx context.Context, instID string) {
	s.checkAutoStart(ctx, instID)
}

// StartAutoStart runs RunAutoStart in the background. WaitAutoStart waits for it.
func (s *Service) StartAutoStart(ctx context.Context) {
	s.autoStart.wg.Go(func() {
		s.awaitFleetPause(ctx)
		s.RunAutoStart(ctx)
	})
}

// RunAutoStart checks every active instance once, for items that became ready
// while Flow was down. When ctx ends it starts no more checks; the next
// daemon start makes up for them.
func (s *Service) RunAutoStart(ctx context.Context) {
	list, err := s.store.ListInstances(ctx, "")
	if err != nil {
		log.Warn("auto start not checked", "err", err)
		return
	}
	for _, li := range list {
		if ctx.Err() != nil {
			return
		}
		if li.Status == domain.InstanceStatusActive {
			s.checkAutoStart(ctx, li.ID)
			s.sweepUnblocked(ctx, li.ID, "")
		}
	}
}

// leavesWorkerStep reports whether rec moved an item out of the worker steps of
// an instance with auto_start true.
func (s *Service) leavesWorkerStep(tmpl *domain.WorkflowTemplate, inst *domain.WorkflowInstance, rec *domain.TransitionHistory) bool {
	cfg, ok := runtimeConfig(inst)
	if !ok || cfg.AutoStart != autoStartAll {
		return false
	}
	steps := autoStartWorkerSteps(cfg)
	return slices.Contains(steps, stepKey(tmpl, rec.FromStepID)) && !slices.Contains(steps, stepKey(tmpl, rec.ToStepID))
}

func autoStartWorkerSteps(cfg runtimeInstanceConfig) []string {
	if len(cfg.WorkerSteps) == 0 {
		return DefaultWorkerSteps
	}
	return cfg.WorkerSteps
}

// startTransition returns the transition from the first step into the first
// worker step (trn_df_start on the dual-forge template).
func startTransition(tmpl *domain.WorkflowTemplate, first *domain.Step, steps []string) *domain.Transition {
	var found *domain.Transition
	for i := range tmpl.Transitions {
		tr := &tmpl.Transitions[i]
		if tr.FromStepID != first.ID || !slices.Contains(steps, stepKey(tmpl, tr.ToStepID)) {
			continue
		}
		if tr.ID == "trn_df_start" {
			return tr
		}
		if found == nil {
			found = tr
		}
	}
	return found
}

// autoStartCheck starts ready items of the instance while a slot is free. The
// check of an instance is serialized, so two events cannot overstart.
func (s *Service) autoStartCheck(ctx context.Context, instID string) {
	mu, _ := s.autoStart.locks.LoadOrStore(instID, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	defer mu.(*sync.Mutex).Unlock()

	inst, err := s.store.GetInstance(ctx, instID)
	if err != nil {
		return
	}
	cfg, ok := runtimeConfig(inst)
	if !ok || cfg.AutoStart != autoStartAll || s.cannotStartWorkers() {
		return
	}
	if s.startsPaused(ctx, inst) {
		return // the resume starts another check
	}
	max := cfg.maxParallel()
	if max < 1 {
		log.Warn("auto start off: max_parallel must be at least 1", "instance", inst.ID)
		return
	}
	tmpl, err := s.store.GetTemplate(ctx, inst.TemplateID)
	if err != nil {
		log.Warn("auto start not checked", "instance", inst.ID, "err", err)
		return
	}
	first := firstStep(tmpl)
	if first == nil {
		return
	}
	steps := autoStartWorkerSteps(cfg)
	tr := startTransition(tmpl, first, steps)
	if tr == nil {
		return
	}
	items, err := s.store.ListWorkItems(ctx, inst.ID, "", "", "")
	if err != nil {
		log.Warn("auto start not checked", "instance", inst.ID, "err", err)
		return
	}
	running := 0
	for _, w := range items {
		if slices.Contains(steps, stepKey(tmpl, w.CurrentStepID)) {
			running++
		}
	}
	if running >= max {
		return
	}
	ready, err := s.readyItems(ctx, tmpl, inst)
	if err != nil {
		log.Warn("auto start not checked", "instance", inst.ID, "err", err)
		return
	}
	for _, w := range ready {
		if running >= max {
			return
		}
		if needsNoWorker(w) {
			continue
		}
		if _, held := s.workerHeld(ctx, w.ID); held {
			continue // nothing starts while held; the item stays in its step
		}
		if s.fromPeer(ctx, w.ID) {
			continue
		}
		if person, ok := s.waitsForPerson(ctx, w); ok {
			s.skipForPerson(ctx, inst, w, person)
			continue
		}
		_, err := s.TransitionItem(ctx, TransitionRequest{
			WorkItemID: w.ID, TransitionID: tr.ID, ActorAgentID: autoStartActor, Reason: autoStartReason,
		})
		if errors.Is(err, domain.ErrMaxWIP) {
			return // the next item that finishes starts another check
		}
		payload := map[string]any{"work_item_id": w.ID, "transition_id": tr.ID, "max_parallel": max}
		if err != nil {
			payload["started"], payload["error"] = false, truncate(err.Error(), 400)
			s.recordAudit(ctx, inst, domain.AuditEvent{
				Type: domain.AuditEventWorkItemAutoStarted, AgentID: autoStartActor, WorkflowID: inst.ID, Payload: mustMarshalJSON(payload),
			})
			continue
		}
		running++
		payload["started"], payload["running"] = true, running
		s.recordAudit(ctx, inst, domain.AuditEvent{
			Type: domain.AuditEventWorkItemAutoStarted, AgentID: autoStartActor, WorkflowID: inst.ID, Payload: mustMarshalJSON(payload),
		})
		s.postAutoStart(ctx, inst, cfg, w, running, max)
	}
}

func (s *Service) postAutoStart(ctx context.Context, inst *domain.WorkflowInstance, cfg runtimeInstanceConfig, item *domain.WorkItem, running, max int) {
	if s.chat == nil {
		return
	}
	channel := s.workerNotifyChannel(ctx, inst, cfg, item)
	if channel == "" {
		return
	}
	text := fmt.Sprintf("▶️ Started %s %s (auto start, %d/%d)", item.ID, cleanText(item.Title, 200), running, max)
	n := domain.ChatNotice{Channel: channel, Content: text, IdempotencyKey: noticeKey(newID("autostart")+":"+item.ID, channel)}
	if _, err := s.postNotice(ctx, inst, n, map[string]any{"work_item_id": item.ID}); err != nil {
		log.Warn("auto start notice not posted", "work_item", item.ID, "channel", channel, "err", err)
	}
}
