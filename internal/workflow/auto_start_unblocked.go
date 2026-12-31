// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Starting items whose last open blocker is done. emitUnblocked calls it, and
// the sweep in auto_start_sweep.go once per daemon start, so nothing is polled:
// with auto_start "unblocked" an item in the first step is started, and with
// either mode the worker of an item parked in a worker step is started again.
// Each start is tried once.

// autoStartMode is the auto_start setting of a runtime config.
type autoStartMode string

const (
	autoStartOff autoStartMode = ""
	// autoStartUnblocked (JSON "unblocked") starts an item only when its last
	// open blocker is done.
	autoStartUnblocked autoStartMode = "unblocked"
	// autoStartAll (JSON true) starts every ready item.
	autoStartAll autoStartMode = "all"
)

// unblockedReason is the reason on the history and audit log of these starts.
const unblockedReason = "unblocked"

// unblockedByField is the item field that tells a resumed worker which
// blockers are done: a worker's brief shows the item's fields.
const unblockedByField = "unblocked_by"

var errAutoStartMode = errors.New(`auto_start must be true, false or "unblocked"`)

func (m *autoStartMode) UnmarshalJSON(b []byte) error {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	switch v {
	case nil, false:
		*m = autoStartOff
	case true:
		*m = autoStartAll
	case string(autoStartUnblocked):
		*m = autoStartUnblocked
	default:
		return errAutoStartMode
	}
	return nil
}

// checkAutoStartMode refuses an auto_start that is not a known mode. Such a
// config would turn the instance's workers off.
func checkAutoStartMode(configs []domain.IntegrationConfig) error {
	for _, ic := range configs {
		if !strings.EqualFold(ic.AdapterType, RuntimeAdapterType) || len(ic.Config) == 0 {
			continue
		}
		var cfg struct {
			AutoStart autoStartMode `json:"auto_start"`
		}
		if err := json.Unmarshal(ic.Config, &cfg); errors.Is(err, errAutoStartMode) {
			return fmt.Errorf("%w: runtime config: %w", domain.ErrValidation, errAutoStartMode)
		}
	}
	return nil
}

// unblockedItem is an item whose last open blocker was just done.
type unblockedItem struct {
	item *domain.WorkItem // as it was then
	inst *domain.WorkflowInstance
	cfg  runtimeInstanceConfig
	done *domain.WorkItem // the last blocker
	// blockers are the IDs of all its blockers, the last one first.
	blockers []string
	// sweep is set when the sweep at daemon start found the item.
	sweep bool
}

// sortUnblocked puts items in the order of the spawn queue: slot_priority, item
// priority, age.
func sortUnblocked(items []unblockedItem) {
	slices.SortStableFunc(items, func(a, b unblockedItem) int {
		return cmp.Or(cmp.Compare(b.cfg.Priority, a.cfg.Priority),
			cmp.Compare(readyPriority(a.item.Priority), readyPriority(b.item.Priority)),
			a.item.CreatedAt.Compare(b.item.CreatedAt))
	})
}

// startUnblocked starts or resumes items in the background, in the order of
// the spawn queue.
func (s *Service) startUnblocked(ctx context.Context, items []unblockedItem) {
	if len(items) == 0 {
		return
	}
	sortUnblocked(items)
	ctx = context.WithoutCancel(ctx)
	s.autoStart.wg.Go(func() {
		for _, u := range items {
			s.startUnblockedItem(ctx, u)
		}
	})
}

// startUnblockedItem starts or resumes one item. It reports whether it tried:
// a refused start counts, an item that is not to be started does not.
func (s *Service) startUnblockedItem(ctx context.Context, u unblockedItem) bool {
	ctx, cancel := context.WithTimeout(ctx, autoStartTimeout)
	defer cancel()
	mu, _ := s.autoStart.locks.LoadOrStore(u.inst.ID, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	defer mu.(*sync.Mutex).Unlock()

	item, err := s.store.GetWorkItem(ctx, u.item.ID)
	if err != nil {
		log.Warn("unblocked item not started", "work_item", u.item.ID, "err", err)
		return false
	}
	tmpl, err := s.store.GetTemplate(ctx, u.inst.TemplateID)
	if err != nil {
		log.Warn("unblocked item not started", "work_item", item.ID, "err", err)
		return false
	}
	if item.CurrentStepID != u.item.CurrentStepID || waitingOnHuman(item) {
		return false // someone moved it meanwhile, or a person has to act first
	}
	if needsNoWorker(item) || s.withoutWorker(ctx, item.ID) {
		return false
	}
	payload := map[string]any{"work_item_id": item.ID, "reason": unblockedReason, "blockers": u.blockers}
	if u.sweep {
		payload["sweep"] = true
	}

	if _, parked := workerStepKeys(tmpl, u.cfg)[item.CurrentStepID]; parked {
		has, err := s.hasWorker(ctx, u.cfg, item)
		if err == nil && has {
			return false
		}
		if person, ok := s.waitsForPerson(ctx, item); ok {
			s.skipForPerson(ctx, u.inst, item, person)
			return false
		}
		if err == nil {
			err = s.resumeUnblocked(ctx, u, item)
		}
		payload["resumed"] = true
		s.reportUnblockedStart(ctx, u, item, payload, err)
		return true
	}

	first := firstStep(tmpl)
	if u.cfg.AutoStart != autoStartUnblocked || first == nil || item.CurrentStepID != first.ID {
		return false // with auto_start true, autoStartCheck starts it when it is its turn
	}
	tr := startTransition(tmpl, first, autoStartWorkerSteps(u.cfg))
	if tr == nil || s.fromPeer(ctx, item.ID) {
		return false
	}
	ready, err := s.readyItems(ctx, tmpl, u.inst)
	if err != nil {
		log.Warn("unblocked item not started", "work_item", item.ID, "err", err)
		return false
	}
	if !slices.ContainsFunc(ready, func(w *domain.WorkItem) bool { return w.ID == item.ID }) {
		return false // in the icebox, waiting for a gate card, or blocked again
	}
	if person, ok := s.waitsForPerson(ctx, item); ok {
		s.skipForPerson(ctx, u.inst, item, person)
		return false
	}
	if s.startsPaused(ctx, u.inst) {
		return false // the resume sweeps the instance
	}
	payload["transition_id"] = tr.ID
	if held, ok := s.workerHeld(ctx, item.ID); ok {
		err = fmt.Errorf("%s; release the hold, then start it: %w", held.Error(), domain.ErrInvalidState)
	} else {
		_, err = s.TransitionItem(ctx, TransitionRequest{
			WorkItemID: item.ID, TransitionID: tr.ID, ActorAgentID: autoStartActor, Reason: unblockedReason,
		})
		if errors.Is(err, domain.ErrMaxWIP) {
			return false // it starts when an active item is done
		}
	}
	s.reportUnblockedStart(ctx, u, item, payload, err)
	return true
}

// hasWorker reports whether the item has a running worker or a queued start.
// It returns an error when a worker may be running but the runtime cannot tell:
// a restart would discard that worker's work.
func (s *Service) hasWorker(ctx context.Context, cfg runtimeInstanceConfig, item *domain.WorkItem) (bool, error) {
	if _, err := s.store.GetQueuedSpawn(ctx, item.ID); err == nil {
		return true, nil
	} else if !errors.Is(err, domain.ErrNotFound) {
		return false, err
	}
	hist, err := s.workerHistories(ctx, item.InstanceID)
	if err != nil {
		return false, err
	}
	h := hist[item.ID]
	if h == nil {
		h = &workerHistory{}
	}
	if h.stopped != nil {
		return false, nil // a restart first removes what is left of it
	}
	if s.workers.inspector == nil {
		return h.up, nil
	}
	st, err := s.workers.inspector.InspectWorker(ctx, item.ID, s.workerNode(ctx, item, cfg, h))
	switch {
	case err == nil:
		return !domain.WorkerStateDead(st.State), nil
	case errors.Is(err, domain.ErrNotFound) || !h.up:
		return false, nil
	}
	return false, fmt.Errorf("can't tell whether its worker is still running: %w", err)
}

// resumeUnblocked queues a worker start for an item parked in a worker step.
func (s *Service) resumeUnblocked(ctx context.Context, u unblockedItem, item *domain.WorkItem) error {
	note := fmt.Sprintf("%s (%s) is done", u.done.ID, cleanText(u.done.Title, 200))
	if len(u.blockers) > 1 {
		note += "; done before it: " + strings.Join(u.blockers[1:], ", ")
	}
	step := item.CurrentStepID
	if _, err := s.PatchWorkItem(ctx, item.ID, &domain.WorkItemPatch{
		FieldsPatch: map[string]json.RawMessage{unblockedByField: mustMarshalJSON(note)}, ExpectedStepID: &step,
	}); err != nil {
		return err
	}
	_, err := s.RestartItemWorker(ctx, item.ID, autoStartActor)
	return err
}

// reportUnblockedStart audits a start, or why it was refused, and posts it once.
func (s *Service) reportUnblockedStart(ctx context.Context, u unblockedItem, item *domain.WorkItem, payload map[string]any, err error) {
	ctx = context.WithoutCancel(ctx)
	payload["started"] = err == nil
	text := fmt.Sprintf("▶️ started %s: its last blocker %s is done", itemLabel(item), u.done.ID)
	var mentions []string
	if err != nil {
		log.Warn("unblocked item not started", "work_item", item.ID, "err", err)
		payload["error"] = truncate(err.Error(), 400)
		text = fmt.Sprintf("⚠️ couldn't start %s, whose last blocker %s is done: %s. Flow does not try again.",
			itemLabel(item), u.done.ID, mdCode(err.Error(), 300))
		mentions = notifyMentions(u.inst, item)
	}
	s.recordAudit(ctx, u.inst, domain.AuditEvent{
		Type: domain.AuditEventWorkItemAutoStarted, AgentID: autoStartActor, WorkflowID: u.inst.ID, Payload: mustMarshalJSON(payload),
	})
	s.postWorkerMessage(ctx, u.inst, s.workerNotifyChannel(ctx, u.inst, u.cfg, item), item, mentions, text)
}

// OpenBlockers returns the IDs of the items blocking a work item that are not
// done, in any instance, in order.
func (s *Service) OpenBlockers(ctx context.Context, itemID string) ([]string, error) {
	g, err := s.store.GetBlockGraph(ctx)
	if err != nil {
		return nil, err
	}
	open, err := s.openBlockers(ctx, g, &itemFinality{s: s}, itemID)
	slices.Sort(open)
	return open, err
}
