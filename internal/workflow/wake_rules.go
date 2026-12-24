// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/liveness"
)

// Wake triggers: deterministic rule triggers that wake a project when work
// waits, without anyone (or any model) having to look.
//
//   - instance.idle fires after a step change leaves an instance with less
//     active work (items past their first step and not at a final step) than
//     the rule's floor. Its source item is the top ready item: at the first
//     step, in the backlog (never the icebox), not blocked by an open item,
//     not waiting on a human (an open gate card or a waiting_on_human
//     field), in stack order (active milestones above the cutline first),
//     then by priority, then by rank. wip and ready are in its scope.
//   - item.unblocked fires for an item when the last open item blocking it
//     (a blocks/blocked_by link) reaches a final step, in any instance.
//   - item.stale fires from the stale sweep for an item without activity for
//     the rule's after (reason "step"), or whose worker exited and was not
//     started again for the rule's after (reason "worker_exited").
//
// The dual-forge SDLC template has presets for them (wakePresets); a
// declared rule with a preset's key replaces it, and disabled: true turns it
// off.

const (
	// DefaultStaleSweepInterval is how often item.stale rules are checked.
	DefaultStaleSweepInterval = 5 * time.Minute
	// readyListSize is how many ready items instance.idle passes on.
	readyListSize = 3
	// waitingOnHumanField marks an item as paused on a human decision.
	waitingOnHumanField = "waiting_on_human"
)

// Preset keys of the wake rules.
const (
	PresetIdleBacklog  = "idle_backlog"
	PresetUnblocked    = "unblocked"
	PresetStaleGate    = "stale_gate"
	PresetWorkerExited = "worker_exited"
)

// wakePresets are the wake rules instances of the dual-forge SDLC template
// have unless they declare rules with the same keys.
func wakePresets(inst *domain.WorkflowInstance) []domain.InstanceRule {
	if inst == nil || inst.TemplateID != BuiltinDualForgeSDLCTemplateID {
		return nil
	}
	rules := wakePresetList()
	if cfg, ok := runtimeConfig(inst); ok && cfg.AutoStart == autoStartAll {
		// Auto start starts the top ready item itself: the post would ask
		// someone to start an item that was just started.
		rules = slices.DeleteFunc(rules, func(r domain.InstanceRule) bool { return r.Key == PresetIdleBacklog })
	}
	return rules
}

func wakePresetList() []domain.InstanceRule {
	return []domain.InstanceRule{
		{
			Key: PresetIdleBacklog, Preset: PresetIdleBacklog, On: domain.TriggerInstanceIdle,
			When: `size(ready) > 0`, Cooldown: "6h",
			Do: []domain.RuleAction{{Post: &domain.RulePost{
				Text: "💤 {{instance.name}} has no active work. Ready in triage ({{ready_count}}):\n{{ready_text}}\n" +
					"Start the top one with `flow items transition {{item.id}} --transition trn_df_start`.",
			}}},
		},
		{
			Key: PresetUnblocked, Preset: PresetUnblocked, On: domain.TriggerItemUnblocked, Cooldown: "1h",
			Do: []domain.RuleAction{{Post: &domain.RulePost{
				Text: "🔓 {{item.id | code}} {{item.title}} {{event.status}}: {{blocker | code}} {{blocker_title}} is done.",
			}}},
		},
		{
			Key: PresetStaleGate, Preset: PresetStaleGate, On: domain.TriggerItemStale, After: "24h", Cooldown: "24h",
			When: `reason == "step" && (step == "local_review" || step == "publish_gate" || (step == "github_pr_open" && ci == "passed"))`,
			Do: []domain.RuleAction{{Post: &domain.RulePost{
				Text: "⏰ {{item.id | code}} {{item.title}} has waited at {{step | code}} for {{idle_for}} without activity.",
			}}},
		},
		{
			Key: PresetWorkerExited, Preset: PresetWorkerExited, On: domain.TriggerItemStale, After: "15m", Cooldown: "6h",
			When: `reason == "worker_exited"`,
			Do: []domain.RuleAction{{Post: &domain.RulePost{
				Text: "🪦 The worker of {{item.id | code}} {{item.title}} exited {{idle_for}} ago and was not started again. " +
					"Restart it with `flow items worker restart {{item.id}}`.",
			}}},
		},
	}
}

// isWakePreset reports whether preset names a wake preset.
func isWakePreset(preset string) bool {
	switch preset {
	case PresetIdleBacklog, PresetUnblocked, PresetStaleGate, PresetWorkerExited:
		return true
	}
	return false
}

// hasRules reports whether inst may have rules to fire: declared ones, the
// release hook or wake presets.
func hasRules(inst *domain.WorkflowInstance) bool {
	return inst != nil && (len(inst.Rules) > 0 || hasReleaseHook(inst) || len(wakePresets(inst)) > 0)
}

// rulesOn returns the effective, enabled rules of inst for trigger.
func rulesOn(inst *domain.WorkflowInstance, trigger string) []domain.InstanceRule {
	var out []domain.InstanceRule
	for _, r := range effectiveRules(inst, trigger) {
		if !r.Disabled && r.MatchesTrigger(trigger) {
			out = append(out, r)
		}
	}
	return out
}

// finalSteps returns the IDs of the template's final steps: those no
// transition leaves.
func finalSteps(tmpl *domain.WorkflowTemplate) map[string]bool {
	out := map[string]bool{}
	for _, st := range tmpl.Steps {
		out[st.ID] = true
	}
	for _, t := range tmpl.Transitions {
		delete(out, t.FromStepID)
	}
	return out
}

// activeItem reports whether an item at stepID counts as work in progress:
// past the first step and not at a final step.
func activeItem(first *domain.Step, final map[string]bool, stepID string) bool {
	return (first == nil || stepID != first.ID) && !final[stepID]
}

// readyPriority orders priorities, most urgent first.
func readyPriority(p domain.Priority) int {
	switch p {
	case domain.PriorityCritical:
		return 0
	case domain.PriorityHigh:
		return 1
	case domain.PriorityLow:
		return 3
	}
	return 2
}

// itemFinality tells whether items are at a final step, caching templates.
type itemFinality struct {
	s     *Service
	final map[string]map[string]bool // template ID -> final steps
}

// done reports whether the item is at a final step. A missing item no longer
// blocks anything.
func (f *itemFinality) done(ctx context.Context, w *domain.WorkItem) (bool, error) {
	tmpl, err := f.s.itemTemplate(ctx, w)
	if err != nil {
		return false, err
	}
	if f.final == nil {
		f.final = map[string]map[string]bool{}
	}
	fs, ok := f.final[tmpl.ID]
	if !ok {
		fs = finalSteps(tmpl)
		f.final[tmpl.ID] = fs
	}
	return fs[w.CurrentStepID], nil
}

func (f *itemFinality) doneID(ctx context.Context, id string) (bool, *domain.WorkItem, error) {
	w, err := f.s.store.GetWorkItem(ctx, id)
	if errors.Is(err, domain.ErrNotFound) {
		return true, nil, nil
	}
	if err != nil {
		return false, nil, err
	}
	done, err := f.done(ctx, w)
	return done, w, err
}

// openBlockers returns the IDs of the items blocking id that are not done.
func (s *Service) openBlockers(ctx context.Context, g *domain.BlockGraph, f *itemFinality, id string) ([]string, error) {
	var open []string
	for _, b := range g.Blockers[id] {
		done, _, err := f.doneID(ctx, b)
		if err != nil {
			return nil, err
		}
		if !done {
			open = append(open, b)
		}
	}
	return open, nil
}

// emitWakeEvents fires instance.idle and item.unblocked after a committed
// transition. Failures are logged: the transition already happened.
func (s *Service) emitWakeEvents(ctx context.Context, tmpl *domain.WorkflowTemplate, inst *domain.WorkflowInstance, item *domain.WorkItem, rec *domain.TransitionHistory) {
	if tmpl == nil || item == nil || rec == nil {
		return
	}
	freed := freesMaxWIP(tmpl, inst, rec)
	if freed || s.leavesWorkerStep(tmpl, inst, rec) {
		s.checkAutoStart(ctx, inst.ID)
	}
	if freed {
		s.sweepUnblocked(context.WithoutCancel(ctx), inst.ID, "")
	}
	final := finalSteps(tmpl)
	if final[rec.ToStepID] {
		if err := s.emitUnblocked(ctx, item, rec); err != nil {
			log.Warn("rules: item.unblocked not fired", "work_item", item.ID, "err", err)
		}
		s.reviewFinished(ctx, inst, item)
	}
	if inst != nil && len(rulesOn(inst, domain.TriggerInstanceIdle)) > 0 {
		if err := s.emitIdle(ctx, tmpl, inst, rec); err != nil {
			log.Warn("rules: instance.idle not fired", "instance", inst.ID, "err", err)
		}
	}
}

// emitUnblocked fires item.unblocked for every item that done (now at a final
// step) was the last open blocker of.
func (s *Service) emitUnblocked(ctx context.Context, done *domain.WorkItem, rec *domain.TransitionHistory) error {
	g, err := s.store.GetBlockGraph(ctx)
	if err != nil {
		return err
	}
	if len(g.Blocked[done.ID]) == 0 {
		return nil
	}
	f := &itemFinality{s: s}
	var starts []unblockedItem
	defer func() { s.startUnblocked(ctx, starts) }()
	for _, id := range g.Blocked[done.ID] {
		isDone, w, err := f.doneID(ctx, id)
		if err != nil {
			return err
		}
		if isDone || w == nil {
			continue
		}
		open, err := s.openBlockers(ctx, g, f, w.ID)
		if err != nil {
			return err
		}
		if len(open) > 0 {
			continue
		}
		s.checkAutoStart(ctx, w.InstanceID)
		inst, err := s.store.GetInstance(ctx, w.InstanceID)
		if err != nil {
			return err
		}
		if cfg, ok := runtimeConfig(inst); ok && cfg.AutoStart != autoStartOff && s.workers != nil && inst.Status == domain.InstanceStatusActive {
			blockers := []string{done.ID}
			for _, b := range g.Blockers[w.ID] {
				if b != done.ID {
					blockers = append(blockers, b)
				}
			}
			starts = append(starts, unblockedItem{item: w, inst: inst, cfg: cfg, done: done, blockers: blockers})
		}
		s.reviewUnblocked(ctx, inst, w)
		if !hasRules(inst) {
			continue
		}
		fields := map[string]any{"blocker": done.ID, "blocker_title": cleanText(done.Title, 200), "actor": rec.TriggeredBy, "status": "is now unblocked"}
		if tmpl, err := s.itemTemplate(ctx, w); err == nil {
			fields["step"] = stepKey(tmpl, w.CurrentStepID)
			if isReviewStep(tmpl, w.CurrentStepID) {
				fields["status"] = "is unblocked and waits for review"
			}
		}
		s.emitRuleEvent(ctx, inst, ruleEvent{
			ID: "item.unblocked:" + w.ID + ":" + rec.ID, Trigger: domain.TriggerItemUnblocked, Item: w, Fields: fields,
		})
	}
	return nil
}

// isReviewStep reports whether items at the step wait for a reviewer: a gate, or
// the dual-forge template's local review.
func isReviewStep(tmpl *domain.WorkflowTemplate, stepID string) bool {
	return slices.ContainsFunc(tmpl.Steps, func(st domain.Step) bool {
		return st.ID == stepID && (st.Type == domain.StepTypeGate || st.Key == "local_review")
	})
}

// readyItems returns an instance's items ready to start, in order (see the
// package comment above), and how many there are.
func (s *Service) readyItems(ctx context.Context, tmpl *domain.WorkflowTemplate, inst *domain.WorkflowInstance) ([]*domain.WorkItem, error) {
	first := firstStep(tmpl)
	if first == nil {
		return nil, nil
	}
	items, err := s.store.ListWorkItemsStacked(ctx, domain.WorkItemFilter{InstanceID: inst.ID, StepID: first.ID, Bucket: domain.BucketBacklog})
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, nil
	}
	g, err := s.store.GetBlockGraph(ctx)
	if err != nil {
		return nil, err
	}
	f := &itemFinality{s: s}
	type ranked struct {
		w     *domain.WorkItem
		group int
		pos   int
	}
	var out []ranked
	groups := map[string]int{}
	for i, w := range items {
		group := string(w.Horizon) + "\x00" + w.MilestoneID
		if _, ok := groups[group]; !ok {
			groups[group] = len(groups)
		}
		if waitingOnHuman(w) {
			continue
		}
		open, err := s.openBlockers(ctx, g, f, w.ID)
		if err != nil {
			return nil, err
		}
		if len(open) > 0 {
			continue
		}
		cards, err := s.store.ListGateCardsByWorkItem(ctx, w.ID)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(cards, func(c *domain.GateCard) bool { return c.Status == domain.GateCardOpen }) {
			continue
		}
		out = append(out, ranked{w: w, group: groups[group], pos: i})
	}
	slices.SortStableFunc(out, func(a, b ranked) int {
		if a.group != b.group {
			return a.group - b.group
		}
		if pa, pb := readyPriority(a.w.Priority), readyPriority(b.w.Priority); pa != pb {
			return pa - pb
		}
		return a.pos - b.pos
	})
	ready := make([]*domain.WorkItem, len(out))
	for i, r := range out {
		ready[i] = r.w
	}
	return ready, nil
}

// waitingOnHuman reports whether the item's waiting_on_human field is set
// (true, or a non-empty text other than "false").
func waitingOnHuman(w *domain.WorkItem) bool {
	switch v := decodeFieldsMap(w.Fields)[waitingOnHumanField].(type) {
	case bool:
		return v
	case string:
		v = strings.TrimSpace(strings.ToLower(v))
		return v != "" && v != "false" && v != "no" && v != "0"
	case float64:
		return v != 0
	}
	return false
}

// emitIdle fires instance.idle when the instance's active work is below the
// floor of one of its instance.idle rules and its max_wip.
func (s *Service) emitIdle(ctx context.Context, tmpl *domain.WorkflowTemplate, inst *domain.WorkflowInstance, rec *domain.TransitionHistory) error {
	maxFloor := 0
	for _, r := range rulesOn(inst, domain.TriggerInstanceIdle) {
		maxFloor = max(maxFloor, r.IdleFloor())
	}
	wip, err := s.countActive(ctx, tmpl, inst)
	if err != nil {
		return err
	}
	if wip >= maxFloor || (inst.MaxWIP > 0 && wip >= inst.MaxWIP) {
		return nil
	}
	ready, err := s.readyItems(ctx, tmpl, inst)
	if err != nil {
		return err
	}
	top := ready[:min(len(ready), readyListSize)]
	list := make([]any, 0, len(top))
	var lines []string
	for _, w := range top {
		sc := s.itemScope(ctx, w)
		sc["milestone_id"], sc["horizon"], sc["rank"] = w.MilestoneID, string(w.Horizon), w.Rank
		list = append(list, sc)
		lines = append(lines, fmt.Sprintf("- %s (%s) %s", mdCode(w.ID, 40), w.Priority, cleanText(w.Title, 200)))
	}
	ev := ruleEvent{
		ID: "instance.idle:" + rec.ID, Trigger: domain.TriggerInstanceIdle, WIP: wip, Ready: list,
		Fields: map[string]any{
			"ready_count": len(ready), "ready_text": strings.Join(lines, "\n"),
			"from_step": stepKey(tmpl, rec.FromStepID), "to_step": stepKey(tmpl, rec.ToStepID), "actor": rec.TriggeredBy,
		},
	}
	if len(top) > 0 {
		ev.Item = top[0]
	}
	s.emitRuleEvent(ctx, inst, ev)
	return nil
}

// --- stale sweep ---

// RunStaleSweep checks the item.stale rules of every active instance every
// interval until ctx ends.
func (s *Service) RunStaleSweep(ctx context.Context, interval time.Duration) {
	s.loops.Add(liveness.StaleSweep, interval, liveness.DefaultGrace)
	if interval <= 0 {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		s.SweepStaleItems(ctx, time.Now().UTC())
		s.loops.Beat(liveness.StaleSweep)
	}
}

// exitedWorkerStates are the worker states of a worker that is gone.
var exitedWorkerStates = []string{"exited", "reaped", "missing", "spawn_failed"}

// SweepStaleItems fires the item.stale rules of every active instance for the
// active items that have been without activity, or without a worker, for
// the rule's after at now. Each rule fires once per stale spell: new
// activity, or a new worker exit, starts another.
func (s *Service) SweepStaleItems(ctx context.Context, now time.Time) {
	list, err := s.store.ListInstances(ctx, "")
	if err != nil {
		log.Warn("rules: stale items not checked", "err", err)
		return
	}
	for _, li := range list {
		if li.Status != domain.InstanceStatusActive {
			continue
		}
		inst, err := s.store.GetInstance(ctx, li.ID)
		if err != nil {
			log.Warn("rules: stale items not checked for instance", "instance", li.ID, "err", err)
			continue
		}
		if err := s.sweepInstance(ctx, inst, now); err != nil {
			log.Warn("rules: stale items not checked for instance", "instance", inst.ID, "err", err)
		}
		if err := s.sweepMemoryReview(ctx, inst, now); err != nil {
			log.Warn("memory review: late items not checked; trying again at the next sweep", "instance", inst.ID, "err", err)
		}
	}
}

func (s *Service) sweepInstance(ctx context.Context, inst *domain.WorkflowInstance, now time.Time) error {
	rules := rulesOn(inst, domain.TriggerItemStale)
	if len(rules) == 0 {
		return nil
	}
	tmpl, err := s.store.GetTemplate(ctx, inst.TemplateID)
	if err != nil {
		return err
	}
	items, err := s.store.ListWorkItems(ctx, inst.ID, "", "", "")
	if err != nil {
		return err
	}
	first, final := firstStep(tmpl), finalSteps(tmpl)
	var active []*domain.WorkItem
	for _, w := range items {
		if activeItem(first, final, w.CurrentStepID) {
			active = append(active, w)
		}
	}
	if len(active) == 0 {
		return nil
	}
	records, err := s.handledGitHubEvents(ctx, inst.ID)
	if err != nil {
		log.Debug("rules: CI outcomes not read for the stale sweep", "instance", inst.ID, "err", err)
	}
	workers := map[string]WorkerInfo{}
	if _, ok := runtimeConfig(inst); ok && s.workers != nil {
		infos, err := s.ListWorkers(ctx, ListWorkersFilter{InstanceID: inst.ID})
		if err != nil {
			log.Debug("rules: workers not read for the stale sweep", "instance", inst.ID, "err", err)
		}
		for _, wi := range infos {
			workers[wi.WorkItemID] = wi
		}
	}
	for _, w := range active {
		step := stepKey(tmpl, w.CurrentStepID)
		s.fireStale(ctx, inst, rules, w, domain.StaleReasonStep, w.UpdatedAt, now,
			map[string]any{"step": step, "ci": itemCIOutcome(records, w)})
		if wi, ok := workers[w.ID]; ok && slices.Contains(exitedWorkerStates, wi.State) && !wi.OperatorStopped && !wi.PendingTeardown && wi.SpawnQueue == nil {
			since := w.UpdatedAt
			switch {
			case wi.ExitedAt != nil:
				since = *wi.ExitedAt
			case wi.LastEventAt != nil:
				since = *wi.LastEventAt
			}
			s.fireStale(ctx, inst, rules, w, domain.StaleReasonWorkerExited, since, now, map[string]any{"step": step})
		}
	}
	return nil
}

// fireStale fires each rule whose after has passed since since.
func (s *Service) fireStale(ctx context.Context, inst *domain.WorkflowInstance, rules []domain.InstanceRule, w *domain.WorkItem, reason string, since, now time.Time, extra map[string]any) {
	if since.IsZero() {
		return
	}
	idle := now.Sub(since)
	fields := map[string]any{
		"reason": reason, "idle_since": since.UTC().Format(time.RFC3339),
		"idle_for": humanDuration(idle), "idle_seconds": int64(idle / time.Second),
	}
	for k, v := range extra {
		fields[k] = v
	}
	ev := ruleEvent{ID: fmt.Sprintf("item.stale:%s:%s:%d", w.ID, reason, since.UnixMilli()), Trigger: domain.TriggerItemStale, At: now, Item: w, Fields: fields}
	for _, r := range rules {
		after := r.AfterDuration()
		if after <= 0 || idle < after {
			continue
		}
		launch, err := s.fireRules(ctx, inst, ev, r.Key)
		if err != nil {
			log.Error("rules: could not claim a stale run", "instance", inst.ID, "rule", r.Key, "work_item", w.ID, "err", err)
			continue
		}
		if launch != nil {
			launch()
		}
	}
}

// itemCIOutcome is the CI outcome last reported for the item's pull request
// head ("passed", "failed", "not_passed:..."), or "".
func itemCIOutcome(records []githubEventRecord, w *domain.WorkItem) string {
	head := firstNonEmpty(stringField(w.Fields, "github_pr_head_sha"), stringField(w.Fields, "published_commit"))
	if head == "" {
		return ""
	}
	outcome := ""
	for _, r := range records {
		if r.CommitSHA == head && r.CIOutcome != "" {
			outcome = r.CIOutcome
		}
	}
	return outcome
}

// humanDuration renders d coarsely: "3d 4h", "5h 12m", "12m".
func humanDuration(d time.Duration) string {
	d = d.Round(time.Minute)
	days, hours, mins := int(d/(24*time.Hour)), int(d%(24*time.Hour)/time.Hour), int(d%time.Hour/time.Minute)
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh", days, hours)
	case hours > 0:
		return fmt.Sprintf("%dh %dm", hours, mins)
	}
	return fmt.Sprintf("%dm", mins)
}

// --- restart_worker ---

// ruleRestartWorker restarts the source item's worker, at most once per stay
// of the item at its step.
func (s *Service) ruleRestartWorker(ctx context.Context, inst *domain.WorkflowInstance, st *ruleRunState) (string, bool, error) {
	items, reason, err := s.ruleItems(ctx, inst, st, domain.RuleItemSource, "")
	if err != nil {
		return reason, ruleRetry(err), err
	}
	w, err := s.store.GetWorkItem(ctx, items[0].ID)
	if err != nil {
		return "the work item could not be read", ruleRetry(err), err
	}
	entered := w.CreatedAt
	hist, err := s.store.GetTransitionHistory(ctx, w.ID)
	if err != nil {
		return "the item's history could not be read", true, err
	}
	for _, h := range hist {
		if h.ToStepID == w.CurrentStepID && h.Timestamp.After(entered) {
			entered = h.Timestamp
		}
	}
	events, err := s.store.ListAuditEventsFiltered(ctx, domain.AuditFilter{
		WorkflowID: inst.ID, EventType: string(domain.AuditEventWorkerRestarted), Since: entered,
	})
	if err != nil {
		return "the item's worker restarts could not be read", true, err
	}
	for _, e := range events {
		var p struct {
			WorkItemID string `json:"work_item_id"`
		}
		if json.Unmarshal(e.Payload, &p) == nil && p.WorkItemID == w.ID && e.AgentID == ruleActor(inst) {
			return fmt.Sprintf("the worker of %s was already restarted by a rule since it entered its step; restart it by hand", w.ID),
				false, fmt.Errorf("%w: worker of %s already restarted once", domain.ErrInvalidState, w.ID)
		}
	}
	if _, err := s.RestartItemWorker(ctx, w.ID, ruleActor(inst)); err != nil {
		return fmt.Sprintf("couldn't restart the worker of %s: %s", w.ID, mdCode(err.Error(), 200)), ruleRetry(err), err
	}
	return "", false, nil
}
