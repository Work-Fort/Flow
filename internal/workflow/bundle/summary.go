// SPDX-License-Identifier: Apache-2.0
package bundle

import (
	"maps"
	"slices"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
)

// Permissions that whoever takes a transition needs for an effect.
var effectPermissions = map[string]string{"merge_pr": "forge:merge"}

// Summary says what the workflow in b can do, from its content alone.
func Summary(b *flowv1.WorkflowBundle) *flowv1.TemplateImportSummary {
	s := &flowv1.TemplateImportSummary{
		Name: b.Name, Description: b.Description, Hooks: b.Hooks, StarterRules: b.StarterRules, Slots: b.Slots,
	}
	usedBy := map[string][]string{}
	effect := func(name, source string) {
		if !slices.Contains(usedBy[name], source) {
			usedBy[name] = append(usedBy[name], source)
		}
	}
	prompt := func(source, kind, slot, text string) {
		s.Prompts = append(s.Prompts, &flowv1.TemplateImportPrompt{Source: source, Kind: kind, Slot: slot, Text: text})
	}
	for _, st := range b.Steps {
		if st.Approval != nil {
			s.Gates = append(s.Gates, &flowv1.TemplateImportGate{Step: st.Key, Name: st.Name, Approval: st.Approval})
		}
		if w := st.TimedWake; w != nil {
			effect("wake_agent", "step:"+st.Key)
			prompt("step:"+st.Key, "timed_wake", w.AgentSlot, w.Prompt)
		}
	}
	for _, tr := range b.Transitions {
		if tr.Guard != "" || tr.RequiredRoleSlot != "" {
			s.GuardedTransitions = append(s.GuardedTransitions, tr)
		}
		source := "transition:" + tr.Key
		for _, h := range b.Hooks {
			if h.Transition != tr.Key {
				continue
			}
			switch h.Action {
			case "post_message":
				prompt(source, "message", h.ChannelSlot, h.Text)
				effect(h.Action, source)
			case "comment_issue":
				prompt(source, "issue_comment", "", h.Text)
				effect(h.Action, source)
			case "submit_job", "publish_branch", "open_pr", "merge_pr", "close_issue":
				effect(h.Action, source)
			}
			if h.MentionField != "" {
				effect("wake_agent", source)
			}
		}
	}
	for _, r := range b.StarterRules {
		source := "rule:" + r.Key
		for _, a := range r.Actions {
			switch x := a.Kind.(type) {
			case *flowv1.WorkflowBundleRuleAction_CreateItem:
				effect("create_item", source)
			case *flowv1.WorkflowBundleRuleAction_RestartWorker:
				effect("restart_worker", source)
			case *flowv1.WorkflowBundleRuleAction_Post:
				effect("post_message", source)
				if len(x.Post.MentionSlots) > 0 {
					effect("wake_agent", source)
				}
				prompt(source, "message", x.Post.ChannelSlot, x.Post.Text)
			case *flowv1.WorkflowBundleRuleAction_GateCard:
				effect("gate_card", source)
				prompt(source, "question", x.GateCard.ChannelSlot, x.GateCard.Question)
			case *flowv1.WorkflowBundleRuleAction_Wake:
				effect("wake_agent", source)
				prompt(source, "wake", x.Wake.AgentSlot, x.Wake.Prompt)
			}
		}
		if r.FailureNotice != "" {
			prompt(source, "failure_notice", "", r.FailureNotice)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(usedBy)) {
		s.Capabilities = append(s.Capabilities, &flowv1.TemplateImportCapability{Effect: name, Permission: effectPermissions[name], UsedBy: usedBy[name]})
	}
	return s
}
