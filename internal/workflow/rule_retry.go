// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"syscall"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/tracescrub"
)

// newRuleRunState saves what a retry of a run for ev needs.
func newRuleRunState(ev ruleEvent, chain []string) *domain.RuleRunState {
	st := &domain.RuleRunState{WIP: ev.WIP, Chain: chain}
	if len(ev.Fields) > 0 {
		st.Fields = mustMarshalJSON(ev.Fields)
	}
	if len(ev.Ready) > 0 {
		st.Ready = mustMarshalJSON(ev.Ready)
	}
	if ev.Item != nil {
		st.ItemID = ev.Item.ID
	}
	return st
}

// markRuleActionDone records that a retry leaves out action i.
func markRuleActionDone(st *domain.RuleRunState, i int, a domain.RuleAction, created *domain.WorkItem) {
	if slices.ContainsFunc(st.Done, func(d domain.RuleRunAction) bool { return d.Index == i }) {
		return
	}
	d := domain.RuleRunAction{Index: i, Action: a}
	if created != nil {
		d.CreatedID = created.ID
	}
	st.Done = append(st.Done, d)
}

// restoreCreated makes id, if any, the item "created" stands for. On failure it
// returns a short reason.
func (s *Service) restoreCreated(ctx context.Context, st *ruleRunState, id string, run *domain.RuleRun) (string, error) {
	if id == "" || (st.created != nil && st.created.ID == id) {
		return "", nil
	}
	w, err := s.store.GetWorkItem(ctx, id)
	if err != nil {
		return "the created item " + mdCode(id, 60) + " could not be read", err
	}
	st.setCreated(s.itemScope(ctx, w), w, run)
	return "", nil
}

// RetryRuleRun starts a run that failed, or succeeded with warnings, again in
// the background. The run keeps its event, and so the IDs of the items it
// creates; actions it is finished with are left out. The rule runs as it is now.
func (s *Service) RetryRuleRun(ctx context.Context, instanceID, runID, actor string) error {
	inst, err := s.store.GetInstance(ctx, instanceID)
	if err != nil {
		return err
	}
	run, err := s.store.GetRuleRunByID(ctx, inst.ID, runID)
	if err != nil {
		return err
	}
	refuse := func(format string, args ...any) error {
		return fmt.Errorf("%w: rule run %s can't be retried: %s", domain.ErrInvalidState, runID, fmt.Sprintf(format, args...))
	}
	if !run.Retryable() {
		return refuse("it is %s; only runs that failed or have warnings can", run.Status)
	}
	if inst.Status != domain.InstanceStatusActive {
		return refuse("the instance is %s", inst.Status)
	}
	rules := effectiveRules(inst, run.Trigger)
	i := slices.IndexFunc(rules, func(r domain.InstanceRule) bool { return r.Key == run.RuleKey })
	if i < 0 {
		return refuse("the instance has no rule %q any more", run.RuleKey)
	}
	rule := rules[i]
	if rule.Disabled {
		return refuse("the rule %q is disabled", run.RuleKey)
	}
	if run.State == nil {
		if run.State = legacyRuleRunState(run); run.State == nil {
			return refuse("Flow did not save the event of runs this old")
		}
	}
	for _, d := range run.State.Done {
		if d.Index >= len(rule.Do) || !bytes.Equal(mustMarshalJSON(rule.Do[d.Index]), mustMarshalJSON(d.Action)) {
			return refuse("action %d of the rule already ran and was changed since", d.Index+1)
		}
	}
	ev, err := s.savedRuleEvent(ctx, run)
	if errors.Is(err, domain.ErrNotFound) {
		return refuse("the event's work item %s is gone", run.State.ItemID)
	}
	if err != nil {
		return err
	}
	scope := s.ruleScope(ctx, inst, &rule, ev)
	ok, err := s.store.RestartRuleRun(ctx, run)
	if err != nil {
		return err
	}
	if !ok {
		return refuse("it was just retried")
	}
	s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventRuleRunRetried, AgentID: actor, WorkflowID: inst.ID,
		Payload: mustMarshalJSON(map[string]any{"rule": rule.Key, "event_id": run.EventID, "trigger": run.Trigger, "run_id": run.ID, "retries": run.Retries})})
	log.Info("rule run retried", "instance", inst.ID, "rule", rule.Key, "event", run.EventID, "run", run.ID, "actor", actor)
	id := inst.ID + "/" + rule.Key
	job := &ruleJob{rule: rule, run: run, ev: ev, scope: scope,
		origin: &domain.RuleOrigin{RunID: id + "/" + run.EventID, Depth: run.Depth, Chain: append(slices.Clone(run.State.Chain), id)}}
	bg := context.WithoutCancel(ctx)
	s.rules.wg.Go(func() { s.runRule(bg, inst, job) })
	return nil
}

// savedRuleEvent is the event of a saved run, with its source item as it is now.
func (s *Service) savedRuleEvent(ctx context.Context, run *domain.RuleRun) (ruleEvent, error) {
	st := run.State
	ev := ruleEvent{ID: run.EventID, Trigger: run.Trigger, WIP: st.WIP}
	if len(st.Fields) > 0 {
		if err := json.Unmarshal(st.Fields, &ev.Fields); err != nil {
			return ev, fmt.Errorf("decode the event of rule run %s: %w", run.ID, err)
		}
	}
	if len(st.Ready) > 0 {
		if err := json.Unmarshal(st.Ready, &ev.Ready); err != nil {
			return ev, fmt.Errorf("decode the event of rule run %s: %w", run.ID, err)
		}
	}
	if st.ItemID != "" {
		w, err := s.store.GetWorkItem(ctx, st.ItemID)
		if err != nil {
			return ev, err
		}
		ev.Item = w
	}
	return ev, nil
}

// legacyRuleRunState rebuilds the event of a run from before Flow saved it, for
// triggers whose event ID says everything; nil for the others.
func legacyRuleRunState(run *domain.RuleRun) *domain.RuleRunState {
	rest, ok := strings.CutPrefix(run.EventID, run.Trigger+":")
	if !ok {
		return nil
	}
	switch run.Trigger {
	case domain.TriggerSchedule:
		return newRuleRunState(ruleEvent{Fields: map[string]any{"slot": rest}}, nil)
	case domain.TriggerPoolReset:
		_, rest, _ = strings.Cut(rest, ":")
		if i := strings.LastIndex(rest, "@"); i > 0 {
			return newRuleRunState(ruleEvent{Fields: map[string]any{"account": inertName(rest[:i], 100), "reset_at": rest[i+1:]}}, nil)
		}
	}
	return nil
}

// postReason says why a chat post failed, for notices and run errors: the
// status and text of the service's answer, without credentials. The address of
// the service stays in the daemon's log.
func postReason(err error) string {
	if ce := (*domain.ChatError)(nil); errors.As(err, &ce) {
		return mdCode(tracescrub.Text(ce.Error(), nil), 300)
	}
	if chatTimedOut(err) {
		return "the chat service did not answer in time"
	}
	if ue := (*url.Error)(nil); errors.As(err, &ue) {
		reason := "the chat service could not be reached"
		if no := syscall.Errno(0); errors.As(err, &no) {
			reason += " (" + no.Error() + ")"
		}
		return reason
	}
	return mdCode(tracescrub.Text(err.Error(), nil), 300)
}

// chatTimedOut reports whether the chat service gave no answer in time.
func chatTimedOut(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	ue := (*url.Error)(nil)
	return errors.As(err, &ue) && ue.Timeout()
}
