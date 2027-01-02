// SPDX-License-Identifier: Apache-2.0
package bundle

import (
	"encoding/json"
	"fmt"

	"google.golang.org/protobuf/proto"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Config keys of hooks in a template.
type hookConfig struct {
	Channel      string `json:"channel,omitempty"`
	Template     string `json:"template,omitempty"`
	MentionField string `json:"mention_field,omitempty"`
	Job          string `json:"job,omitempty"`
}

// Template makes a template from a bundle that Check found nothing wrong with. newID
// gives an ID with a prefix. Every slot stays empty: domain.SlotRef stands where the
// template has an ID. IDs sort in the order of the bundle, which is how the stores list
// transitions and hooks.
func Template(b *flowv1.WorkflowBundle, newID func(prefix string) string) *domain.WorkflowTemplate {
	t := &domain.WorkflowTemplate{ID: newID("tpl"), Key: b.Key, Name: b.Name, Description: b.Description, Version: 1, Imported: true}
	ids := func(prefix string) func(i int) string {
		base := newID(prefix)
		return func(i int) string { return fmt.Sprintf("%s%03d", base, i) }
	}
	stepID, transitionID, hookID := ids("stp"), ids("trn"), ids("ih")
	steps, transitions := map[string]string{}, map[string]string{}
	for i, s := range b.Steps {
		steps[s.Key] = stepID(i)
	}
	for i, s := range b.Steps {
		step := domain.Step{ID: stepID(i), TemplateID: t.ID, Key: s.Key, Name: s.Name, Type: domain.StepType(s.Type), Position: i}
		if a := s.Approval; a != nil {
			step.Approval = &domain.ApprovalConfig{
				Mode: domain.ApprovalMode(a.Mode), RequiredApprovers: int(a.RequiredApprovers), ApproverRoleID: slotOr(a.ApproverRoleSlot),
				RejectionStepID: steps[a.RejectionStep], NoSelfApproval: a.NoSelfApproval, HumanOnly: a.HumanOnly,
				RequireSignature: a.RequireSignature, AllowNonApproverClose: a.AllowNonApproverClose,
			}
			if a.SubjectKind != "" {
				step.Approval.Subject = &domain.GateSubjectConfig{Kind: a.SubjectKind}
			}
		}
		if w := s.TimedWake; w != nil {
			step.TimedWake = &domain.StepTimedWake{
				AtField: w.AtField, DefaultTimeUTC: w.DefaultTimeUtc, AgentID: slotOr(w.AgentSlot), Prompt: w.Prompt, OnlyInStep: w.OnlyInStep,
			}
		}
		t.Steps = append(t.Steps, step)
	}
	for i, tr := range b.Transitions {
		transitions[tr.Key] = transitionID(i)
		t.Transitions = append(t.Transitions, domain.Transition{
			ID: transitionID(i), TemplateID: t.ID, Key: tr.Key, Name: tr.Name, FromStepID: steps[tr.FromStep], ToStepID: steps[tr.ToStep],
			Guard: tr.Guard, RequiredRoleID: slotOr(tr.RequiredRoleSlot),
		})
	}
	for i, h := range b.Hooks {
		cfg, _ := json.Marshal(hookConfig{Channel: slotOr(h.ChannelSlot), Template: h.Text, MentionField: h.MentionField, Job: slotOr(h.JobSlot)}) // strings only
		t.IntegrationHooks = append(t.IntegrationHooks, domain.IntegrationHook{
			ID: hookID(i), TemplateID: t.ID, TransitionID: transitions[h.Transition], Event: "on_transition",
			AdapterType: h.AdapterType, Action: h.Action, Config: cfg, Imported: true,
		})
	}
	if b.UiConfig != nil {
		t.UIConfig, _ = wire.Marshal(b.UiConfig) // decoded from JSON before
	}
	return t
}

func slotOr(key string) string {
	if key == "" {
		return ""
	}
	return domain.SlotRef(key)
}

// Kept is the part of b that a template has no place for and that stays with it: the
// slots and the suggested rules. The preview isn't kept.
func Kept(b *flowv1.WorkflowBundle) (json.RawMessage, error) {
	return wire.Marshal(&flowv1.WorkflowBundle{
		SchemaVersion: b.SchemaVersion, Key: b.Key, Name: b.Name, Slots: b.Slots, StarterRules: b.StarterRules,
	})
}

// Setup is what someone here still has to decide about an imported template: the slots
// that the workflow declares and its suggested rules, from what Kept kept. A rule has
// domain.SlotRef where it needs a slot, as the template does; an instance with such a
// rule is refused until the slot is filled.
func Setup(kept json.RawMessage) ([]*flowv1.WorkflowBundleSlot, []domain.InstanceRule, error) {
	var b flowv1.WorkflowBundle
	if err := wire.Unmarshal(kept, &b); err != nil {
		return nil, nil, fmt.Errorf("read what an import kept: %w", err)
	}
	var rules []domain.InstanceRule
	for _, r := range b.StarterRules {
		rule, err := Rule(r, slotOr)
		if err != nil {
			return nil, nil, fmt.Errorf("suggested rule %q: %w", r.Key, err)
		}
		rules = append(rules, rule)
	}
	return b.Slots, rules, nil
}

// Rule makes an instance rule from a suggested one. fill gives what a slot stands for.
func Rule(r *flowv1.WorkflowBundleRule, fill func(slot string) string) (domain.InstanceRule, error) {
	out := domain.InstanceRule{
		Key: r.Key, On: r.On, Schedule: r.Schedule, When: r.When, Vars: r.Vars, FailureNotice: r.FailureNotice,
		Cooldown: r.Cooldown, After: r.After, Floor: int(r.Floor),
	}
	for i, a := range r.Actions {
		act := domain.RuleAction{Optional: a.Optional}
		switch x := a.Kind.(type) {
		case *flowv1.WorkflowBundleRuleAction_CreateItem:
			act.CreateItem = &domain.RuleCreateItem{Title: x.CreateItem.Title, Description: x.CreateItem.Description, Priority: x.CreateItem.Priority, Fields: x.CreateItem.Fields}
		case *flowv1.WorkflowBundleRuleAction_Transition:
			act.Transition = &domain.RuleTransition{Item: x.Transition.Item, Transition: x.Transition.Transition, LinkType: x.Transition.LinkType}
		case *flowv1.WorkflowBundleRuleAction_UpdateFields:
			act.UpdateFields = &domain.RuleUpdateFields{Item: x.UpdateFields.Item, LinkType: x.UpdateFields.LinkType, Fields: x.UpdateFields.Fields}
		case *flowv1.WorkflowBundleRuleAction_Post:
			// Not nil, which would mention whom the instance names.
			mentions := []string{}
			for _, s := range x.Post.MentionSlots {
				mentions = append(mentions, fill(s))
			}
			act.Post = &domain.RulePost{Channel: fill(x.Post.ChannelSlot), Mentions: mentions, Text: x.Post.Text}
		case *flowv1.WorkflowBundleRuleAction_Link:
			act.Link = &domain.RuleLink{From: x.Link.From, To: x.Link.To, Type: x.Link.Type}
		case *flowv1.WorkflowBundleRuleAction_GateCard:
			g := &domain.RuleGateCard{Channel: fill(x.GateCard.ChannelSlot), Question: x.GateCard.Question, AllowOther: proto.Bool(x.GateCard.AllowOther)}
			if x.GateCard.AllowOther {
				g.OtherAction = "reject"
			}
			for _, o := range x.GateCard.Options {
				g.Options = append(g.Options, domain.RuleGateCardOption{Label: o.Label, Action: o.Action, Transition: o.Transition})
			}
			act.GateCard = g
		case *flowv1.WorkflowBundleRuleAction_RestartWorker:
			act.RestartWorker = &domain.RuleRestartWorker{}
		case *flowv1.WorkflowBundleRuleAction_Wake:
			act.Wake = &domain.RuleWake{AgentID: fill(x.Wake.AgentSlot), Prompt: x.Wake.Prompt}
		default:
			return out, fmt.Errorf("actions[%d] has no kind that Flow knows", i)
		}
		out.Do = append(out.Do, act)
	}
	return out, nil
}
