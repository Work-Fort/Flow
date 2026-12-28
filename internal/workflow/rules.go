// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/liveness"
)

// The rules engine runs instance rules (domain.InstanceRule): when a trigger event
// happens and a rule's filter passes, Flow claims a rule run for (instance,
// rule, event) and runs the rule's actions in the background.
//
// Guarantees:
//   - At most once per (instance, rule, event): the claim in rule_runs.
//     Created items get IDs derived from (rule, event), so a retry finds
//     the item it already created. A person can retry a run that failed or
//     has warnings (RetryRuleRun); it goes on with the actions not done.
//   - Replayed history (backfill) and upstream events from before Flow
//     started watching never fire rules; schedule slots before the engine
//     started never fire either.
//   - Each action is tried at most ruleAttempts times. A failed run posts
//     one notice to the instance's channel and records an audit event.
//   - Events caused by a rule's actions carry the run (domain.RuleOrigin):
//     a rule never fires on events its own chain caused, and chains stop
//     at domain.MaxRuleChainDepth.
//   - Rules act as the instance's service identity (ruleActor), and create
//     items in another instance only if it lists the instance in
//     accepts_items_from.

const (
	// ruleAttempts is how often an action is tried at most.
	ruleAttempts = 3
	// ruleMaxField bounds a templated field value.
	ruleMaxField = 2000
	// ruleMaxText bounds a posted message.
	ruleMaxText = 4000
	// DefaultRuleScheduleInterval is how often schedule rules are checked.
	DefaultRuleScheduleInterval = 30 * time.Second
	// ruleMaxSlots bounds the slots scanned per check of one schedule.
	ruleMaxSlots = 10000
)

// ruleDelays are the pauses before an action's second and third attempt.
var ruleDelays = []time.Duration{time.Second, 3 * time.Second}

// ruleEngine runs rule runs in the background.
type ruleEngine struct {
	delays []time.Duration
	// create replaces the store's CreateWorkItem in tests.
	create func(ctx context.Context, w *domain.WorkItem) error
	wg     sync.WaitGroup
}

func (e *ruleEngine) delay(attempt int) time.Duration {
	delays := ruleDelays
	if e.delays != nil {
		delays = e.delays
	}
	if attempt-1 < len(delays) {
		return delays[attempt-1]
	}
	return 0
}

// WaitRules waits for the rule runs in progress.
func (s *Service) WaitRules() { s.rules.wg.Wait() }

// ruleActorPrefix starts the name of every ruleActor.
const ruleActorPrefix = "system:instance:"

// ruleActor is the service identity rules of inst act as.
func ruleActor(inst *domain.WorkflowInstance) string {
	return ruleActorPrefix + cmp.Or(inst.Key, inst.ID)
}

// ruleEvent is one trigger event.
type ruleEvent struct {
	// ID identifies the event among the events of its trigger.
	ID      string
	Trigger string
	// At is when the event happened, for cooldowns; zero is now.
	At time.Time
	// Fields are the event's fields (see domain.RuleEventFields).
	Fields map[string]any
	// Item is the event's source work item, if any.
	Item *domain.WorkItem
	// Subject is what rule cooldowns count per; empty is Item's ID.
	Subject string
	// WIP (instance.idle, item.created) and Ready (instance.idle) are the
	// wip and ready of the rule's scope.
	WIP   int
	Ready []any
}

// subject returns what cooldowns of the event count per.
func (ev *ruleEvent) subject() string {
	if ev.Subject == "" && ev.Item != nil {
		return ev.Item.ID
	}
	return ev.Subject
}

// at returns when the event happened.
func (ev *ruleEvent) at() time.Time {
	if ev.At.IsZero() {
		return time.Now().UTC()
	}
	return ev.At
}

// effectiveRules returns the instance's rules for trigger, with its presets
// (the release_hook config and the wake presets); a declared rule with a
// preset's key replaces it. Disabled rules are included: callers skip them.
func effectiveRules(inst *domain.WorkflowInstance, trigger string) []domain.InstanceRule {
	out := slices.Clone(inst.Rules)
	declared := func(key string) bool {
		return slices.ContainsFunc(inst.Rules, func(r domain.InstanceRule) bool { return r.Key == key })
	}
	for _, p := range wakePresets(inst) {
		if p.MatchesTrigger(trigger) && !declared(p.Key) {
			out = append(out, p)
		}
	}
	if trigger != domain.TriggerReleaseReady {
		return out
	}
	if p, ok := releaseHookPreset(inst); ok && !declared(p.Key) {
		out = append(out, p)
	}
	return out
}

// ruleJob is one claimed rule run.
type ruleJob struct {
	rule   domain.InstanceRule
	run    *domain.RuleRun
	ev     ruleEvent
	scope  map[string]any
	origin *domain.RuleOrigin
	// done are the actions an earlier attempt of the run finished.
	done []domain.RuleRunAction
}

// emitRuleEvent fires the instance's rules for a Flow event and starts the
// runs. Failures are logged: the event itself already happened.
func (s *Service) emitRuleEvent(ctx context.Context, inst *domain.WorkflowInstance, ev ruleEvent) {
	if !hasRules(inst) {
		return
	}
	launch, err := s.fireRules(ctx, inst, ev, "")
	if err != nil {
		log.Error("rules: could not claim rule runs; the event fires no rules", "instance", inst.ID, "trigger", ev.Trigger, "event", ev.ID, "err", err)
		return
	}
	if launch != nil {
		launch()
	}
}

// fireRules claims a run of every rule of inst that matches ev (only the
// rule with key only, when set) and returns the function that starts them;
// nil when nothing was claimed. An error means a claim could not be
// recorded.
func (s *Service) fireRules(ctx context.Context, inst *domain.WorkflowInstance, ev ruleEvent, only string) (func(), error) {
	parent := domain.RuleOriginFrom(ctx)
	depth := 1
	var chain []string
	if parent != nil {
		depth, chain = parent.Depth+1, parent.Chain
	}
	var jobs []*ruleJob
	for _, r := range effectiveRules(inst, ev.Trigger) {
		if r.Disabled || (only != "" && r.Key != only) || !r.MatchesTrigger(ev.Trigger) {
			continue
		}
		if ev.Trigger == domain.TriggerInstanceIdle && ev.WIP >= r.IdleFloor() {
			continue
		}
		id := inst.ID + "/" + r.Key
		if parent.Caused(id) {
			log.Debug("rules: a rule never fires on events its chain caused", "instance", inst.ID, "rule", r.Key, "event", ev.ID)
			continue
		}
		if depth > domain.MaxRuleChainDepth {
			log.Warn("rules: chain too deep; rule not run", "instance", inst.ID, "rule", r.Key, "event", ev.ID, "depth", depth)
			s.auditRuleSkipped(ctx, inst, r.Key, ev, "the chain of rules is deeper than "+strconv.Itoa(domain.MaxRuleChainDepth))
			continue
		}
		scope := s.ruleScope(ctx, inst, &r, ev)
		ok, err := s.evaluators.EvaluateRuleFilter(&r, scope)
		if err != nil {
			// Such as a field the item doesn't have; has() guards those.
			log.Warn("rules: filter failed; rule not run", "instance", inst.ID, "rule", r.Key, "event", ev.ID, "err", err)
			continue
		}
		if !ok {
			continue
		}
		run := &domain.RuleRun{InstanceID: inst.ID, RuleKey: r.Key, EventID: ev.ID, Trigger: ev.Trigger, Depth: depth,
			State: newRuleRunState(ev, chain)}
		var cooldown *domain.RuleCooldown
		if period := r.CooldownDuration(); period > 0 {
			cooldown = &domain.RuleCooldown{Subject: ev.subject(), Now: ev.at(), Period: period}
		}
		claimed, err := s.store.ClaimRuleRun(ctx, run, cooldown)
		if err != nil {
			return nil, err
		}
		if !claimed {
			log.Debug("rules: event already handled, or rule in its cooldown; not run", "instance", inst.ID, "rule", r.Key, "event", ev.ID, "subject", ev.subject())
			continue
		}
		jobs = append(jobs, &ruleJob{rule: r, run: run, ev: ev, scope: scope,
			origin: &domain.RuleOrigin{RunID: id + "/" + ev.ID, Depth: depth, Chain: append(slices.Clone(chain), id)}})
	}
	if len(jobs) == 0 {
		return nil, nil
	}
	bg := context.WithoutCancel(ctx)
	return func() {
		for _, j := range jobs {
			s.rules.wg.Add(1)
			go func() {
				defer s.rules.wg.Done()
				s.runRule(bg, inst, j)
			}()
		}
	}, nil
}

func (s *Service) auditRuleSkipped(ctx context.Context, inst *domain.WorkflowInstance, rule string, ev ruleEvent, reason string) {
	s.metrics.RuleRun(domain.RunSkipped)
	s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventRuleSkipped, AgentID: ruleActor(inst), WorkflowID: inst.ID,
		Payload: mustMarshalJSON(map[string]any{"rule": rule, "event_id": ev.ID, "trigger": ev.Trigger, "reason": reason})})
}

// ruleScope is what the rule's filter and templates see.
func (s *Service) ruleScope(ctx context.Context, inst *domain.WorkflowInstance, r *domain.InstanceRule, ev ruleEvent) map[string]any {
	scope := map[string]any{}
	event := map[string]any{}
	for _, name := range domain.RuleEventFields {
		event[name] = ""
	}
	maps.Copy(event, ev.Fields)
	event["id"], event["trigger"], event["backfill"] = ev.ID, ev.Trigger, false
	for _, name := range domain.RuleEventFields {
		scope[name] = event[name]
	}
	scope["event"] = event
	vars := map[string]any{}
	for k, v := range r.Vars {
		vars[k], scope[k] = v, v
	}
	scope["vars"] = vars
	scope["instance"] = map[string]any{"id": inst.ID, "key": inst.Key, "name": inst.Name}
	scope["rule"] = map[string]any{"key": r.Key}
	ready := ev.Ready
	if ready == nil {
		ready = []any{}
	}
	scope[domain.RuleVarWIP], scope[domain.RuleVarReady] = int64(ev.WIP), ready
	if ev.Trigger == domain.TriggerInstanceIdle {
		event["floor"] = r.IdleFloor()
		scope["floor"] = event["floor"]
	}
	src := s.itemScope(ctx, ev.Item)
	scope["source"], scope["item"], scope["created"] = src, src, map[string]any{}
	scope["error"] = map[string]any{}
	return scope
}

// itemScope is a work item as rules see it; empty for nil.
func (s *Service) itemScope(ctx context.Context, w *domain.WorkItem) map[string]any {
	if w == nil {
		return map[string]any{}
	}
	fields := decodeFieldsMap(w.Fields)
	if fields == nil {
		fields = map[string]any{}
	}
	step := w.CurrentStepID
	if tmpl, err := s.itemTemplate(ctx, w); err == nil {
		step = stepKey(tmpl, w.CurrentStepID)
	}
	return map[string]any{
		"id": w.ID, "title": w.Title, "description": w.Description, "priority": string(w.Priority),
		"step": step, "step_id": w.CurrentStepID, "instance_id": w.InstanceID,
		"assigned_agent_id": w.AssignedAgentID, "fields": fields,
	}
}

// stepKey returns the key of a step, or its ID when it has none.
func stepKey(tmpl *domain.WorkflowTemplate, stepID string) string {
	for i := range tmpl.Steps {
		if tmpl.Steps[i].ID == stepID {
			return cmp.Or(tmpl.Steps[i].Key, stepID)
		}
	}
	return stepID
}

// ruleRunState is what a run's actions share.
type ruleRunState struct {
	scope   map[string]any
	source  *domain.WorkItem
	created *domain.WorkItem
	// warnings are what went wrong without failing an action.
	warnings []string
}

// runRule runs the actions of one claimed run in order, records the
// outcome, and posts one notice to the instance's channel when it failed.
// Optional actions after the last required one can't change the outcome, so
// they run after it is recorded (a release hook's mention follows its
// recorded queueing, as before the rules engine).
func (s *Service) runRule(ctx context.Context, inst *domain.WorkflowInstance, j *ruleJob) {
	actx := domain.WithRuleOrigin(ctx, j.origin)
	st := &ruleRunState{scope: j.scope, source: j.ev.Item}
	s.addDeployChanges(ctx, inst, j)
	run := j.run
	j.done = slices.Clone(run.State.Done)
	trailing := len(j.rule.Do)
	for trailing > 0 && j.rule.Do[trailing-1].Optional {
		trailing--
	}
	reason, failed := s.runRuleActions(actx, inst, j, st, 0, trailing)
	run.Warnings = st.warnings
	if !failed {
		// The actions after the outcome run once: a retry leaves them out.
		for i := trailing; i < len(j.rule.Do); i++ {
			markRuleActionDone(run.State, i, j.rule.Do[i], nil)
		}
	}

	payload := map[string]any{"rule": j.rule.Key, "event_id": run.EventID, "trigger": run.Trigger,
		"attempts": run.Attempts, "depth": run.Depth}
	if j.rule.Preset != "" {
		payload["preset"] = j.rule.Preset
	}
	if len(run.ItemIDs) > 0 {
		payload["work_item_ids"] = run.ItemIDs
	}
	if len(run.Warnings) > 0 {
		payload["warnings"] = run.Warnings
	}
	if run.Retries > 0 {
		payload["retries"] = run.Retries
	}
	if failed {
		run.Status, run.Error = domain.RuleRunFailed, reason
		s.metrics.RuleRun(domain.RunFailed)
		payload["error"] = reason
		log.Error("rule run failed", "instance", inst.ID, "rule", j.rule.Key, "event", run.EventID, "err", reason)
		s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventRuleRunFailed, AgentID: ruleActor(inst), WorkflowID: inst.ID, Payload: mustMarshalJSON(payload)})
	} else {
		run.Status, run.Error = domain.RuleRunSucceeded, ""
		s.metrics.RuleRun(domain.RunSucceeded)
		log.Info("rule run succeeded", "instance", inst.ID, "rule", j.rule.Key, "event", run.EventID, "work_items", run.ItemIDs, "warnings", len(run.Warnings))
		s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventRuleRunSucceeded, AgentID: ruleActor(inst), WorkflowID: inst.ID, Payload: mustMarshalJSON(payload)})
	}
	if j.rule.Preset == ReleaseHookAdapterType {
		s.auditReleaseHook(ctx, inst, j, failed, reason)
	}
	if err := s.store.FinishRuleRun(ctx, run); err != nil {
		log.Error("rules: could not record the outcome", "instance", inst.ID, "rule", j.rule.Key, "event", run.EventID, "err", err)
	}
	if failed {
		s.postRuleFailure(ctx, inst, j, st, reason)
		return
	}
	if len(run.Warnings) > 0 {
		s.postRuleWarnings(ctx, inst, j)
	}
	s.runRuleActions(actx, inst, j, st, trailing, len(j.rule.Do))
}

// runRuleActions runs actions [from, to) of the run, each at most
// ruleAttempts times, and stops at the first required one that fails,
// returning its reason.
func (s *Service) runRuleActions(ctx context.Context, inst *domain.WorkflowInstance, j *ruleJob, st *ruleRunState, from, to int) (string, bool) {
	run := j.run
	for i := from; i < to; i++ {
		a := j.rule.Do[i]
		if d := slices.IndexFunc(j.done, func(d domain.RuleRunAction) bool { return d.Index == i }); d >= 0 {
			if msg, err := s.restoreCreated(ctx, st, j.done[d].CreatedID, run); err != nil {
				return msg, true
			}
			continue
		}
		warnings := len(st.warnings)
		var (
			msg   string
			retry bool
			err   error
		)
		for attempt := 1; attempt <= ruleAttempts; attempt++ {
			if attempt > 1 {
				select {
				case <-ctx.Done():
				case <-time.After(s.rules.delay(attempt - 1)):
				}
			}
			run.Attempts = max(run.Attempts, attempt)
			msg, retry, err = s.runRuleAction(ctx, inst, j, st, i, a)
			if err == nil {
				break
			}
			log.Warn("rules: action failed", "instance", inst.ID, "rule", j.rule.Key, "event", run.EventID,
				"action", a.Kind(), "attempt", attempt, "err", err)
			if !retry {
				break
			}
		}
		if err == nil {
			if len(st.warnings) == warnings {
				markRuleActionDone(run.State, i, a, st.created)
			}
			continue
		}
		if a.Optional {
			markRuleActionDone(run.State, i, a, st.created)
			log.Warn("rules: optional action failed; the run goes on", "instance", inst.ID, "rule", j.rule.Key, "event", run.EventID, "action", a.Kind(), "err", err)
			continue
		}
		return msg, true
	}
	return "", false
}

// auditReleaseHook records the release hook's own audit events for runs of
// its preset, as before the rules engine, so their readers keep working.
func (s *Service) auditReleaseHook(ctx context.Context, inst *domain.WorkflowInstance, j *ruleJob, failed bool, reason string) {
	tag, _ := j.scope["tag"].(string)
	payload := map[string]any{"event_id": j.run.EventID, "tool": j.rule.Vars["tool"],
		"tag": strings.TrimPrefix(tag, j.rule.Vars["strip_prefix"]), "attempts": j.run.Attempts,
		"target_instance": j.rule.Vars["target_instance"]}
	typ := domain.AuditEventReleaseHookQueued
	if failed {
		typ = domain.AuditEventReleaseHookFailed
		payload["error"] = reason
	} else if len(j.run.ItemIDs) > 0 {
		payload["work_item_id"] = j.run.ItemIDs[0]
	}
	s.recordAudit(ctx, inst, domain.AuditEvent{Type: typ, AgentID: githubEventsActor, WorkflowID: inst.ID, Payload: mustMarshalJSON(payload)})
}

// postRuleFailure posts the failure notice to the instance's channel.
func (s *Service) postRuleFailure(ctx context.Context, inst *domain.WorkflowInstance, j *ruleJob, st *ruleRunState, reason string) {
	if s.chat == nil {
		return
	}
	text := fmt.Sprintf("⚠️ Rule %s failed on %s (event %s): %s.", mdCode(j.rule.Key, 60), mdCode(j.run.Trigger, 60), mdCode(j.run.EventID, 100), reason)
	if j.rule.FailureNotice != "" {
		scope := maps.Clone(st.scope)
		scope["error"] = reason
		text = truncate(domain.RenderRuleTemplate(j.rule.FailureNotice, scope), ruleMaxText)
	}
	s.postRuleNotice(ctx, inst, j, "rule-failed", text)
}

// postRuleWarnings tells the instance's channel that a run succeeded with
// warnings: how many, the first one, and how to retry.
func (s *Service) postRuleWarnings(ctx context.Context, inst *domain.WorkflowInstance, j *ruleJob) {
	if s.chat == nil {
		return
	}
	count := "a warning"
	if n := len(j.run.Warnings); n > 1 {
		count = strconv.Itoa(n) + " warnings, the first"
	}
	text := fmt.Sprintf("⚠️ Rule %s ran on %s (event %s) with %s: %s. Try what is missing again with %s.",
		mdCode(j.rule.Key, 60), mdCode(j.run.Trigger, 60), mdCode(j.run.EventID, 100), count, j.run.Warnings[0],
		mdCode("flow instances rule-runs retry "+cmp.Or(inst.Key, inst.ID)+" "+j.run.ID, 200))
	s.postRuleNotice(ctx, inst, j, "rule-warned", text)
}

// postRuleNotice posts a notice about a run to the instance's channel, once per
// kind and retry.
func (s *Service) postRuleNotice(ctx context.Context, inst *domain.WorkflowInstance, j *ruleJob, kind, text string) {
	key := kind + ":" + inst.ID + ":" + j.rule.Key + ":" + j.run.EventID
	if j.run.Retries > 0 {
		key += ":retry-" + strconv.Itoa(j.run.Retries)
	}
	n := &githubNotice{key: key, wake: true, text: text}
	for _, t := range s.noticeTargets(ctx, inst, n) {
		if _, err := s.sendNotice(ctx, inst, domain.ChatNotice{
			Channel: t.Channel, Content: n.text, Mentions: t.Mentions, IdempotencyKey: noticeKey(n.key, t.Channel),
		}, map[string]any{"rule": j.rule.Key, "event_id": j.run.EventID}); err != nil {
			log.Error("rule notice not posted", "instance", inst.ID, "channel", t.Channel, "rule", j.rule.Key, "event", j.run.EventID, "err", err)
		}
	}
}

// ruleRetry reports whether another attempt may help after err.
func ruleRetry(err error) bool {
	for _, permanent := range []error{
		domain.ErrNotFound, domain.ErrValidation, domain.ErrInvalidTransition, domain.ErrGuardDenied,
		domain.ErrInvalidGuard, domain.ErrPermissionDenied, domain.ErrGateRequiresApproval,
		domain.ErrInvalidState, domain.ErrHandInRefused, domain.ErrAlreadyExists, ErrAttachmentTooLarge,
	} {
		if errors.Is(err, permanent) {
			return false
		}
	}
	return true
}

// runRuleAction makes one attempt at action i. On failure it returns a
// short reason for the notice and whether another attempt may help.
func (s *Service) runRuleAction(ctx context.Context, inst *domain.WorkflowInstance, j *ruleJob, st *ruleRunState, i int, a domain.RuleAction) (string, bool, error) {
	switch {
	case a.CreateItem != nil:
		return s.ruleCreateItem(ctx, inst, j, st, i, a.CreateItem)
	case a.Transition != nil:
		return s.ruleTransition(ctx, inst, j, st, a.Transition)
	case a.UpdateFields != nil:
		return s.ruleUpdateFields(ctx, inst, st, a.UpdateFields)
	case a.Post != nil:
		return s.rulePost(ctx, inst, j, st, i, a.Post)
	case a.Link != nil:
		return s.ruleLink(ctx, inst, st, a.Link)
	case a.GateCard != nil:
		return s.ruleGateCard(ctx, inst, st, a.GateCard)
	case a.RestartWorker != nil:
		return s.ruleRestartWorker(ctx, inst, st)
	case a.MemoryReview != nil:
		return s.ruleMemoryReview(ctx, inst, j, st)
	case a.Wake != nil:
		return s.ruleWake(ctx, inst, j, st, i, a.Wake)
	}
	return "the action has no kind", false, fmt.Errorf("%w: action %d has no kind", domain.ErrValidation, i)
}

// ruleItemID derives a created item's ID from the rule, the event and the
// action, so a replay or retry finds the item. The release_hook preset keeps
// the IDs the release hook gave its items.
func ruleItemID(inst *domain.WorkflowInstance, r *domain.InstanceRule, eventID string, action int) string {
	if r.Preset == ReleaseHookAdapterType {
		return releaseHookItemID(inst.ID, eventID)
	}
	sum := sha256.Sum256([]byte("rule\n" + inst.ID + "\n" + r.Key + "\n" + eventID + "\n" + strconv.Itoa(action)))
	return "wi_" + hex.EncodeToString(sum[:6])
}

// ruleInstance looks an instance up by key, or else by ID.
func (s *Service) ruleInstance(ctx context.Context, ref string) (*domain.WorkflowInstance, error) {
	inst, err := s.store.GetInstanceByKey(ctx, ref)
	if errors.Is(err, domain.ErrNotFound) {
		inst, err = s.store.GetInstance(ctx, ref)
	}
	return inst, err
}

func (s *Service) ruleCreateItem(ctx context.Context, inst *domain.WorkflowInstance, j *ruleJob, st *ruleRunState, i int, c *domain.RuleCreateItem) (string, bool, error) {
	target := inst
	if c.Instance != "" && c.Instance != inst.Key && c.Instance != inst.ID {
		var err error
		target, err = s.ruleInstance(ctx, c.Instance)
		if errors.Is(err, domain.ErrNotFound) {
			return "target instance " + mdCode(c.Instance, 60) + " not found", false, err
		}
		if err != nil {
			return "the target instance could not be read", true, err
		}
		// The release_hook preset predates accepts_items_from.
		if j.rule.Preset == "" && !target.AcceptsItemsFromInstance(inst) {
			return fmt.Sprintf("instance %s does not accept items from %s (accepts_items_from)", mdCode(target.Key, 60), mdCode(inst.Key, 60)),
				false, fmt.Errorf("%w: instance %s does not accept items from %s", domain.ErrPermissionDenied, target.Key, inst.Key)
		}
	}
	id := ruleItemID(inst, &j.rule, j.ev.ID, i)
	// An earlier attempt, or an earlier run of a replayed event, may have
	// created the item.
	if existing, err := s.store.GetWorkItem(ctx, id); err == nil {
		st.setCreated(s.itemScope(ctx, existing), existing, j.run)
		return "", false, nil
	}
	tmpl, err := s.store.GetTemplate(ctx, target.TemplateID)
	if err != nil {
		return "the target instance's template could not be read", true, err
	}
	first := firstStep(tmpl)
	if first == nil {
		return "the target instance's template has no steps", false, fmt.Errorf("%w: template %s has no steps", domain.ErrValidation, tmpl.ID)
	}
	fields := map[string]string{}
	for k, v := range c.Fields {
		fields[k] = truncate(domain.RenderRuleTemplate(v, st.scope), ruleMaxField)
	}
	item := &domain.WorkItem{
		ID: id, InstanceID: target.ID, CurrentStepID: first.ID,
		Priority:    domain.Priority(cmp.Or(c.Priority, string(domain.PriorityNormal))),
		Title:       cmp.Or(cleanText(domain.RenderRuleTemplate(c.Title, st.scope), 200), "Work item from rule "+j.rule.Key),
		Description: truncate(domain.RenderRuleTemplate(c.Description, st.scope), ruleMaxText),
		Fields:      mustMarshalJSON(fields),
	}
	if err := CheckTimedWake(tmpl, item, first.ID); err != nil {
		return "the new item's fields don't fit its first step: " + mdCode(err.Error(), 200), false, err
	}
	templates := append(slices.Collect(maps.Values(c.Fields)), c.Title, c.Description)
	if err := s.markOutsideText(ctx, inst, st, item.ID, templates); err != nil {
		return "whether outside accounts wrote the source could not be read", ruleRetry(err), err
	}
	create := s.store.CreateWorkItem
	if s.rules.create != nil {
		create = s.rules.create
	}
	if err := create(ctx, item); err != nil {
		if errors.Is(err, domain.ErrAlreadyExists) {
			if existing, gerr := s.store.GetWorkItem(ctx, id); gerr == nil {
				st.setCreated(s.itemScope(ctx, existing), existing, j.run)
				return "", false, nil
			}
		}
		return "the work item could not be saved", true, err
	}
	s.syncItemSchedules(ctx, tmpl, item, true)
	st.setCreated(s.itemScope(ctx, item), item, j.run)
	s.emitItemCreated(ctx, target, item)
	return "", false, nil
}

func (st *ruleRunState) setCreated(scope map[string]any, item *domain.WorkItem, run *domain.RuleRun) {
	st.created = item
	st.scope["created"], st.scope["item"] = scope, scope
	if !slices.Contains(run.ItemIDs, item.ID) {
		run.ItemIDs = append(run.ItemIDs, item.ID)
	}
}

// ruleItems resolves an action's item reference. Rules only act on items of
// their own instance or of instances that accept items from it.
func (s *Service) ruleItems(ctx context.Context, inst *domain.WorkflowInstance, st *ruleRunState, ref, linkType string) ([]*domain.WorkItem, string, error) {
	switch ref {
	case "", domain.RuleItemSource:
		if st.source == nil {
			return nil, "the event has no source item", fmt.Errorf("%w: the event has no source item", domain.ErrValidation)
		}
		return []*domain.WorkItem{st.source}, "", nil
	case domain.RuleItemCreated:
		if st.created == nil {
			return nil, "no item was created", fmt.Errorf("%w: no item was created", domain.ErrValidation)
		}
		return []*domain.WorkItem{st.created}, "", nil
	case domain.RuleItemLinked:
		if st.source == nil {
			return nil, "the event has no source item", fmt.Errorf("%w: the event has no source item", domain.ErrValidation)
		}
		links, err := s.store.ListExternalLinks(ctx, st.source.ID)
		if err != nil {
			return nil, "the linked items could not be read", err
		}
		var out []*domain.WorkItem
		for _, l := range links {
			if l.Adapter != domain.RuleLinkAdapter || (linkType != "" && l.ServiceType != linkType) {
				continue
			}
			w, err := s.store.GetWorkItem(ctx, l.ExternalID)
			if errors.Is(err, domain.ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, "the linked items could not be read", err
			}
			if ok, err := s.mayActOn(ctx, inst, w); err != nil {
				return nil, "the linked items could not be read", err
			} else if ok {
				out = append(out, w)
			}
		}
		return out, "", nil
	}
	return nil, "unknown item " + mdCode(ref, 60), fmt.Errorf("%w: unknown item %q", domain.ErrValidation, ref)
}

// mayActOn reports whether rules of inst may change w.
func (s *Service) mayActOn(ctx context.Context, inst *domain.WorkflowInstance, w *domain.WorkItem) (bool, error) {
	if w.InstanceID == inst.ID {
		return true, nil
	}
	other, err := s.store.GetInstance(ctx, w.InstanceID)
	if errors.Is(err, domain.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return other.AcceptsItemsFromInstance(inst), nil
}

func (s *Service) ruleTransition(ctx context.Context, inst *domain.WorkflowInstance, j *ruleJob, st *ruleRunState, t *domain.RuleTransition) (string, bool, error) {
	items, reason, err := s.ruleItems(ctx, inst, st, t.Item, t.LinkType)
	if err != nil {
		return reason, ruleRetry(err), err
	}
	transition := strings.TrimSpace(domain.RenderRuleTemplate(t.Transition, st.scope))
	for _, w := range items {
		moved, err := s.TransitionItem(ctx, TransitionRequest{
			WorkItemID: w.ID, TransitionID: transition, ActorAgentID: ruleActor(inst), Reason: "rule " + j.rule.Key,
		})
		if err != nil {
			if t.Item == domain.RuleItemLinked && errors.Is(err, domain.ErrInvalidTransition) {
				continue // linked items elsewhere in their workflow are left alone
			}
			return fmt.Sprintf("couldn't move %s through %s: %s", w.ID, mdCode(transition, 60), mdCode(err.Error(), 200)), ruleRetry(err), err
		}
		s.refreshRuleItem(ctx, st, moved)
	}
	return "", false, nil
}

// refreshRuleItem updates the run's view of an item it changed.
func (s *Service) refreshRuleItem(ctx context.Context, st *ruleRunState, w *domain.WorkItem) {
	if w == nil {
		return
	}
	if st.source != nil && st.source.ID == w.ID {
		st.source = w
		st.scope["source"] = s.itemScope(ctx, w)
		if st.created == nil {
			st.scope["item"] = st.scope["source"]
		}
	}
	if st.created != nil && st.created.ID == w.ID {
		st.created = w
		st.scope["created"] = s.itemScope(ctx, w)
		st.scope["item"] = st.scope["created"]
	}
}

func (s *Service) ruleUpdateFields(ctx context.Context, inst *domain.WorkflowInstance, st *ruleRunState, u *domain.RuleUpdateFields) (string, bool, error) {
	items, reason, err := s.ruleItems(ctx, inst, st, u.Item, u.LinkType)
	if err != nil {
		return reason, ruleRetry(err), err
	}
	patch := map[string]json.RawMessage{}
	for k, v := range u.Fields {
		patch[k] = mustMarshalJSON(truncate(domain.RenderRuleTemplate(v, st.scope), ruleMaxField))
	}
	for _, w := range items {
		if err := s.markOutsideText(ctx, inst, st, w.ID, slices.Collect(maps.Values(u.Fields))); err != nil {
			return "whether outside accounts wrote the source could not be read", ruleRetry(err), err
		}
		updated, err := s.PatchWorkItem(ctx, w.ID, &domain.WorkItemPatch{FieldsPatch: patch})
		if err != nil {
			return fmt.Sprintf("couldn't update the fields of %s: %s", w.ID, mdCode(err.Error(), 200)), ruleRetry(err), err
		}
		s.refreshRuleItem(ctx, st, updated)
	}
	return "", false, nil
}

func (s *Service) rulePost(ctx context.Context, inst *domain.WorkflowInstance, j *ruleJob, st *ruleRunState, i int, p *domain.RulePost) (string, bool, error) {
	// Wake presets are on by default: where they have nowhere to post,
	// they stay quiet instead of failing.
	quiet := isWakePreset(j.rule.Preset)
	if s.chat == nil && quiet {
		return "", false, nil
	}
	if s.chat == nil {
		return "no chat provider is configured", false, fmt.Errorf("%w: no chat provider", domain.ErrInvalidState)
	}
	target := inst
	if p.Instance != "" && p.Instance != inst.Key {
		var err error
		if target, err = s.ruleInstance(ctx, p.Instance); err != nil {
			if errors.Is(err, domain.ErrNotFound) {
				return "instance " + mdCode(p.Instance, 60) + " not found", false, err
			}
			return "the instance could not be read", true, err
		}
	}
	channel := strings.TrimPrefix(strings.TrimSpace(domain.RenderRuleTemplate(p.Channel, st.scope)), "#")
	if channel == "" {
		cfg, _ := runtimeConfig(target)
		channel = s.workerNotifyChannel(ctx, target, cfg, &domain.WorkItem{})
	}
	if channel == "" && quiet {
		log.Debug("rules: no channel for a wake preset; not posted", "instance", target.ID, "rule", j.rule.Key)
		return "", false, nil
	}
	if channel == "" {
		return "no channel for the message", false, fmt.Errorf("%w: no channel resolves", domain.ErrValidation)
	}
	var mentions []string
	if p.Mentions == nil {
		mentions = notifyMentions(target, nil)
	} else {
		raw := make([]any, 0, len(p.Mentions))
		for _, m := range p.Mentions {
			raw = append(raw, domain.RenderRuleTemplate(m, st.scope))
		}
		mentions = toHandles(raw)
	}
	text := truncate(domain.RenderRuleTemplate(p.Text, st.scope), ruleMaxText)
	_, err := s.postNotice(ctx, target, domain.ChatNotice{
		Channel: channel, Content: text, Mentions: mentions,
		IdempotencyKey: noticeKey("rule:"+j.origin.RunID+":"+strconv.Itoa(i), channel),
	}, map[string]any{"rule": j.rule.Key, "event_id": j.ev.ID})
	if err != nil {
		return "the message to " + mdCode(channel, 60) + " could not be posted: " + postReason(err), ruleRetry(err), err
	}
	return "", false, nil
}

func (s *Service) ruleLink(ctx context.Context, inst *domain.WorkflowInstance, st *ruleRunState, l *domain.RuleLink) (string, bool, error) {
	resolve := func(ref, def string) (*domain.WorkItem, string, error) {
		ref = strings.TrimSpace(domain.RenderRuleTemplate(cmp.Or(ref, def), st.scope))
		switch ref {
		case domain.RuleItemSource, domain.RuleItemCreated:
			items, reason, err := s.ruleItems(ctx, inst, st, ref, "")
			if err != nil {
				return nil, reason, err
			}
			return items[0], "", nil
		}
		w, err := s.store.GetWorkItem(ctx, ref)
		if err != nil {
			return nil, "work item " + mdCode(ref, 60) + " could not be read", err
		}
		if ok, err := s.mayActOn(ctx, inst, w); err != nil {
			return nil, "work item " + mdCode(ref, 60) + " could not be read", err
		} else if !ok {
			return nil, "work item " + mdCode(ref, 60) + " is in an instance that doesn't accept items from this one",
				fmt.Errorf("%w: work item %s", domain.ErrPermissionDenied, ref)
		}
		return w, "", nil
	}
	from, reason, err := resolve(l.From, domain.RuleItemSource)
	if err != nil {
		return reason, ruleRetry(err), err
	}
	to, reason, err := resolve(l.To, domain.RuleItemCreated)
	if err != nil {
		return reason, ruleRetry(err), err
	}
	if from.ID == to.ID {
		return "an item can't be linked to itself", false, fmt.Errorf("%w: self link", domain.ErrValidation)
	}
	typ := cmp.Or(l.Type, domain.DefaultRuleLinkType)
	if err := s.LinkItems(ctx, from.ID, to.ID, typ); err != nil {
		if errors.Is(err, domain.ErrValidation) {
			return "the link was refused: " + mdCode(err.Error(), 300), false, err
		}
		return "the link could not be saved", ruleRetry(err), err
	}
	return "", false, nil
}

// --- events ---

// upstreamRuleEvent is the rule event of an upstream (Combine feed) event,
// with item (nil when none matched) as its source. workflow_run events count
// as ci events.
func upstreamRuleEvent(inst *domain.WorkflowInstance, ev *domain.UpstreamEvent, item *domain.WorkItem) ruleEvent {
	typ := ev.Type
	if typ == "workflow_run" {
		typ = "ci"
	}
	return ruleEvent{
		ID: ev.ID, Trigger: "upstream." + typ + "." + ev.Action, Item: item,
		Fields: map[string]any{
			"type": typ, "action": ev.Action, "result": ev.Result,
			"tag": cleanText(ev.Tag, 200), "repo": eventRepo(inst, ev), "upstream_repo": cleanText(ev.UpstreamRepo, 200),
			"commit_sha": cleanText(ev.CommitSHA, 64), "branch": cleanText(ev.Branch, 200),
			"target_branch": cleanText(ev.TargetBranch, 200), "head_repo": cleanText(ev.HeadRepo, 200),
			"number": ev.Number, "url": safeURL(ev.URL, ""), "title": cleanText(ev.Title, 200),
			"actor": cleanText(ev.Actor, 100), "author_association": ev.AuthorAssociation, "run_id": ev.RunID,
		},
	}
}

// eventRepo is the GitHub repository of an upstream event, preferring the
// configured spelling; "" when the instance has none.
func eventRepo(inst *domain.WorkflowInstance, ev *domain.UpstreamEvent) string {
	gh := instanceConfig(inst, "github")
	repo := strings.TrimSpace(ev.UpstreamRepo)
	if !githubRepoName.MatchString(repo) || strings.EqualFold(repo, gh.Repo) {
		repo = strings.TrimSpace(gh.Repo)
	}
	return repo
}

// emitItemCreated fires item.created for a stored item of inst, with the
// number of active items inst has now.
func (s *Service) emitItemCreated(ctx context.Context, inst *domain.WorkflowInstance, w *domain.WorkItem) {
	if len(rulesOn(inst, domain.TriggerItemCreated)) == 0 {
		return
	}
	tmpl, err := s.store.GetTemplate(ctx, inst.TemplateID)
	if err != nil {
		log.Warn("rules: item.created not fired", "work_item", w.ID, "err", err)
		return
	}
	wip, err := s.countActive(ctx, tmpl, inst)
	if err != nil {
		log.Warn("rules: item.created not fired", "work_item", w.ID, "err", err)
		return
	}
	s.emitRuleEvent(ctx, inst, ruleEvent{ID: "item.created:" + w.ID, Trigger: domain.TriggerItemCreated, Item: w, WIP: wip})
}

// ruleItemCreated fires item.created for an item stored outside the
// rules engine.
func (s *Service) ruleItemCreated(ctx context.Context, w *domain.WorkItem) {
	inst, err := s.store.GetInstance(ctx, w.InstanceID)
	if err != nil {
		log.Warn("rules: item.created not fired", "work_item", w.ID, "err", err)
		return
	}
	s.emitItemCreated(ctx, inst, w)
}

// emitTransitionRuleEvents fires item.left_step and item.entered_step for
// a committed transition.
func (s *Service) emitTransitionRuleEvents(ctx context.Context, tmpl *domain.WorkflowTemplate, inst *domain.WorkflowInstance, item *domain.WorkItem, rec *domain.TransitionHistory) {
	if !hasRules(inst) {
		return
	}
	transition := rec.TransitionID
	for i := range tmpl.Transitions {
		if tmpl.Transitions[i].ID == rec.TransitionID {
			transition = cmp.Or(tmpl.Transitions[i].Key, rec.TransitionID)
		}
	}
	fields := map[string]any{
		"from_step": stepKey(tmpl, rec.FromStepID), "to_step": stepKey(tmpl, rec.ToStepID),
		"transition": transition, "actor": rec.TriggeredBy,
	}
	moved := *item
	moved.CurrentStepID = rec.ToStepID
	left := maps.Clone(fields)
	left["step"] = fields["from_step"]
	s.emitRuleEvent(ctx, inst, ruleEvent{ID: "item.left_step:" + rec.ID, Trigger: domain.TriggerItemLeftStep, Fields: left, Item: &moved})
	entered := maps.Clone(fields)
	entered["step"] = fields["to_step"]
	s.emitRuleEvent(ctx, inst, ruleEvent{ID: "item.entered_step:" + rec.ID, Trigger: domain.TriggerItemEnteredStep, Fields: entered, Item: &moved})
}

// emitGateRuleEvent fires gate.approved or gate.rejected for a recorded
// approval decision.
func (s *Service) emitGateRuleEvent(ctx context.Context, inst *domain.WorkflowInstance, tmpl *domain.WorkflowTemplate, a *domain.Approval) {
	if !hasRules(inst) {
		return
	}
	trigger := domain.TriggerGateApproved
	if a.Decision == domain.ApprovalDecisionRejected {
		trigger = domain.TriggerGateRejected
	}
	item, err := s.store.GetWorkItem(ctx, a.WorkItemID)
	if err != nil {
		log.Warn("rules: "+trigger+" not fired", "work_item", a.WorkItemID, "err", err)
		return
	}
	s.emitRuleEvent(ctx, inst, ruleEvent{ID: trigger + ":" + a.ID, Trigger: trigger, Item: item,
		Fields: map[string]any{"step": stepKey(tmpl, a.StepID), "actor": a.AgentID, "comment": cleanText(a.Comment, 500)}})
}

// --- schedules ---

// RunRuleSchedules fires the schedule rules of every active instance until
// ctx ends: each rule at most once per cron slot. Slots before the call
// never fire.
func (s *Service) RunRuleSchedules(ctx context.Context, interval time.Duration) {
	s.loops.Add(liveness.RuleSchedules, interval, liveness.DefaultGrace)
	if interval <= 0 {
		return
	}
	from := time.Now().UTC()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		to := time.Now().UTC()
		s.FireRuleSchedules(ctx, from, to)
		s.loops.Beat(liveness.RuleSchedules)
		from = to
	}
}

// FireRuleSchedules fires every schedule rule of every active instance
// whose cron has a slot in (from, to]: once, for the latest such slot.
func (s *Service) FireRuleSchedules(ctx context.Context, from, to time.Time) {
	list, err := s.store.ListInstances(ctx, "")
	if err != nil {
		log.Warn("rules: schedules not checked", "err", err)
		return
	}
	type dueRule struct {
		key  string
		slot string
	}
	for _, inst := range list {
		if inst.Status != domain.InstanceStatusActive {
			continue
		}
		var due []dueRule
		for _, r := range inst.Rules {
			if r.On != domain.TriggerSchedule || r.Disabled {
				continue
			}
			sch, err := s.evaluators.ParseCron(r.Schedule)
			if err != nil {
				continue
			}
			var slot time.Time
			for t, n := sch.Next(from), 0; !t.IsZero() && !t.After(to) && n < ruleMaxSlots; t, n = sch.Next(t), n+1 {
				slot = t
			}
			if slot.IsZero() {
				continue
			}
			due = append(due, dueRule{key: r.Key, slot: slot.UTC().Format(time.RFC3339)})
		}
		if len(due) == 0 {
			continue
		}
		// ListInstances leaves out IntegrationConfigs; the rules need them
		// (runtime notify channel and mentions for post and failure notices).
		full, err := s.store.GetInstance(ctx, inst.ID)
		if err != nil {
			log.Warn("rules: schedules not checked for instance", "instance", inst.ID, "err", err)
			continue
		}
		for _, d := range due {
			launch, err := s.fireRules(ctx, full, ruleEvent{ID: "schedule:" + d.slot, Trigger: domain.TriggerSchedule,
				Fields: map[string]any{"slot": d.slot}}, d.key)
			if err != nil {
				log.Error("rules: could not claim a schedule run", "instance", inst.ID, "rule", d.key, "slot", d.slot, "err", err)
				continue
			}
			if launch != nil {
				launch()
			}
		}
	}
}

// --- validation ---

// CheckInstanceRules checks an instance's rules and accepts_items_from
// before they are stored: the rules on their own (domain.Evaluators.ValidateRules), and
// that every other instance they create items in exists and lists inst in
// its accepts_items_from. inst.Key must be the key the instance will have.
func (s *Service) CheckInstanceRules(ctx context.Context, inst *domain.WorkflowInstance) error {
	seen := map[string]bool{}
	for _, k := range inst.AcceptsItemsFrom {
		if err := domain.ValidateKey(k); err != nil {
			return fmt.Errorf("accepts_items_from: %w", err)
		}
		if seen[k] {
			return fmt.Errorf("%w: accepts_items_from lists %q twice", domain.ErrValidation, k)
		}
		seen[k] = true
	}
	if err := s.evaluators.ValidateRules(inst.Rules); err != nil {
		return err
	}
	for _, key := range domain.CreateTargets(inst.Rules) {
		if key == inst.Key {
			continue
		}
		target, err := s.store.GetInstanceByKey(ctx, key)
		if errors.Is(err, domain.ErrNotFound) {
			return fmt.Errorf("%w: rules create items in instance %q, which does not exist", domain.ErrValidation, key)
		}
		if err != nil {
			return err
		}
		if !target.AcceptsItemsFromInstance(inst) {
			return fmt.Errorf("%w: rules create items in instance %q, which does not accept items from %q: add %q to its accepts_items_from",
				domain.ErrValidation, key, inst.Key, inst.Key)
		}
	}
	return nil
}

// ruleGateCard posts a gate card for the source item.
func (s *Service) ruleGateCard(ctx context.Context, inst *domain.WorkflowInstance, st *ruleRunState, g *domain.RuleGateCard) (string, bool, error) {
	items, reason, err := s.ruleItems(ctx, inst, st, domain.RuleItemSource, "")
	if err != nil {
		return reason, ruleRetry(err), err
	}
	w := items[0]
	render := func(t string) string { return strings.TrimSpace(domain.RenderRuleTemplate(t, st.scope)) }
	req := CreateGateCardRequest{
		WorkItemID: w.ID, Channel: render(g.Channel), Question: truncate(render(g.Question), maxGateCardQuestion),
		AllowOther: g.AllowOther, OtherAction: g.OtherAction, Actor: ruleActor(inst),
	}
	for _, f := range g.For {
		req.For = append(req.For, splitRuleList(render(f))...)
	}
	for _, a := range g.AttachmentIDs {
		req.AttachmentIDs = append(req.AttachmentIDs, splitRuleList(render(a))...)
	}
	for _, a := range g.ItemAttachmentIDs {
		req.ItemAttachmentIDs = append(req.ItemAttachmentIDs, splitRuleList(render(a))...)
	}
	for _, o := range g.Options {
		req.Options = append(req.Options, domain.GateCardOption{
			ID: render(o.ID), Label: truncate(render(o.Label), maxGateCardLabel), Action: o.Action,
			TransitionID: render(o.Transition), AttachmentID: render(o.AttachmentID),
		})
	}
	chatIDs := slices.Clone(g.AttachmentIDs)
	for _, o := range g.Options {
		chatIDs = append(chatIDs, o.AttachmentID)
	}
	if outside, err := s.usesOutsideText(ctx, inst, st, chatIDs); err != nil {
		return "whether outside accounts wrote the item could not be read", ruleRetry(err), err
	} else if outside {
		return "couldn't post a gate card for " + w.ID + ": " + outsideAttachmentRefused, false,
			fmt.Errorf("%w: %s", domain.ErrPermissionDenied, outsideAttachmentRefused)
	}
	card, err := s.CreateGateCard(ctx, req)
	if err != nil {
		return fmt.Sprintf("couldn't post a gate card for %s: %s", w.ID, mdCode(err.Error(), 200)), ruleRetry(err), err
	}
	log.Info("rules: gate card posted", "instance", inst.ID, "work_item", w.ID, "gate_card", card.ID, "channel", card.Channel)
	return "", false, nil
}

// splitRuleList splits a rendered list on commas and white space.
func splitRuleList(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
}

// LinkItems links two work items both ways with a link of type typ (adapter
// flow); the reverse link has the inverse type (blocks <-> blocked_by). A
// blocking link that would close a cycle is refused.
func (s *Service) LinkItems(ctx context.Context, fromID, toID, typ string) error {
	return s.store.LinkWorkItems(ctx, &domain.ExternalLink{
		WorkItemID: fromID, ServiceType: cmp.Or(typ, domain.DefaultRuleLinkType), Adapter: domain.RuleLinkAdapter, ExternalID: toID,
	})
}
