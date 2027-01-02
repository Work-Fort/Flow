// SPDX-License-Identifier: Apache-2.0
package bundle_test

import (
	"encoding/json"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/workflow/bundle"
)

// Everything of this fort in the template below has "local" in it.
func localTemplate() (*domain.WorkflowTemplate, []domain.InstanceRule) {
	t := &domain.WorkflowTemplate{
		ID: "tpl_local", Key: "release", Name: "Release", Version: 3, Protected: true,
		Steps: []domain.Step{
			{ID: "stp_local1", Key: "draft", Name: "Draft", Type: domain.StepTypeTask, TimedWake: &domain.StepTimedWake{AtField: "due_on", DefaultTimeUTC: "08:00", AgentID: "agt_local"}},
			{ID: "stp_local2", Key: "Review Gate", Name: "Review", Type: domain.StepTypeGate, Position: 1, Approval: &domain.ApprovalConfig{
				Mode: domain.ApprovalModeAny, RequiredApprovers: 1, RejectionStepID: "stp_local1", HumanOnly: true, NoSelfApproval: true, AllowedApprovers: []string{"local-person"},
			}},
			{ID: "stp_local3", Key: "done", Name: "Done", Type: domain.StepTypeTask, Position: 2},
		},
		Transitions: []domain.Transition{
			{ID: "trn_local1", Key: "submit", Name: "Submit", FromStepID: "stp_local1", ToStepID: "stp_local2", Guard: `item.fields.risk != "high"`, RequiredRoleID: "role_local"},
			{ID: "trn_local2", Key: "release", Name: "Release", FromStepID: "stp_local2", ToStepID: "stp_local3"},
		},
		RoleMappings: []domain.RoleMapping{{RoleID: "role_local", StepID: "stp_local1"}},
		IntegrationHooks: []domain.IntegrationHook{
			{ID: "ih_local1", TransitionID: "trn_local1", AdapterType: "nexus", Action: "submit_job", Config: json.RawMessage(`{"job":{"image":"registry.local/x"},"nexus_url":"https://nexus.local"}`)},
			{ID: "ih_local2", TransitionID: "trn_local1", AdapterType: "combine", Action: "publish_branch", Config: json.RawMessage(`{"repo":"local/repo"}`)},
			{ID: "ih_local3", TransitionID: "trn_local2", AdapterType: "chat", Action: "post_message", Config: json.RawMessage(`{"channel":"local-news","template":"Released {{item.title}}"}`)},
			{ID: "ih_local4", TransitionID: "trn_local2", AdapterType: "chat", Action: "post_message", Config: json.RawMessage(`{"template":"{{if item.fields.local}}x{{end}}"}`)},
			{ID: "ih_local5", TransitionID: "trn_local2", AdapterType: "combine", Action: "promote_release", Config: json.RawMessage(`{"repo":"local/repo"}`)},
			{ID: "ih_local6", TransitionID: "trn_local2", AdapterType: "webhook", Action: "post", Config: json.RawMessage(`{"url":"https://local"}`)},
		},
		UIConfig: json.RawMessage(`{"default_view":"kanban","local_plugin":"x"}`),
	}
	return t, []domain.InstanceRule{
		{Key: "nudge", On: "item.stale", After: "24h", Do: []domain.RuleAction{{Wake: &domain.RuleWake{AgentID: "agt_local", Prompt: "Look at it."}}}},
		{Key: "tell", On: "gate.approved", Do: []domain.RuleAction{{Post: &domain.RulePost{Channel: "local-news", Mentions: []string{"@local-person"}, Text: "{{item.title}}"}}}},
		{Key: "hand-over", On: "item.created", Do: []domain.RuleAction{{CreateItem: &domain.RuleCreateItem{Instance: "local-instance", Title: "x"}}}},
		{Key: "target", On: "item.created", Do: []domain.RuleAction{{UpdateFields: &domain.RuleUpdateFields{Fields: map[string]string{"combine_repo": "local/repo"}}}}},
		{Key: "move", On: "item.unblocked", Do: []domain.RuleAction{{Transition: &domain.RuleTransition{Transition: "trn_local1"}}}},
	}
}

func TestExportHasNothingOfTheFort(t *testing.T) {
	tmpl, rules := localTemplate()
	x, err := checker().Export(tmpl, rules)
	if err != nil {
		t.Fatal(err)
	}
	b, left := x.Bundle, x.Left
	raw, err := bundle.Encode(b)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "local") {
		t.Errorf("the bundle has something of this fort: %s", raw)
	}
	again, err := bundle.Decode(raw)
	if err != nil || !proto.Equal(again, b) {
		t.Errorf("the bundle doesn't read back: %v", err)
	}
	if slot := b.Steps[1].Approval.ApproverRoleSlot; slot == "" || !b.Steps[1].Approval.HumanOnly {
		t.Error("the gate became weaker: its named approvers must become a role to choose")
	}
	if b.Transitions[0].RequiredRoleSlot == "" || b.Transitions[0].Guard == "" {
		t.Error("the transition lost its role or guard")
	}
	if got := len(b.Hooks); got != 3 {
		t.Errorf("%d hooks, want the job, the branch and the plain message", got)
	}
	var keys []string
	for _, r := range b.StarterRules {
		keys = append(keys, r.Key)
	}
	if got := strings.Join(keys, " "); got != "nudge tell move" {
		t.Errorf("rules %s", got)
	}
	parts := map[string]bool{}
	for _, l := range left {
		parts[l.Part] = true
		if strings.Contains(l.Why, "local") {
			t.Errorf("the reason quotes this fort: %s", l.Why)
		}
	}
	for _, want := range []string{
		"role_mappings", "protected", "steps[1].approval.allowed_approvers", "steps[0].timed_wake.agent_id", "transitions[0].required_role_id",
		"integration_hooks[0].config", "integration_hooks[3]", "integration_hooks[4]", "integration_hooks[5]", "ui_config", "rules[2]", "rules[3]",
	} {
		if !parts[want] {
			t.Errorf("%q is not reported as left out: %v", want, left)
		}
	}
}

func TestExportRefusesWhatItCannotKeep(t *testing.T) {
	tmpl, _ := localTemplate()
	tmpl.Transitions[0].Guard = `actor.agent_id == "agt_local"`
	if x, err := checker().Export(tmpl, nil); err == nil {
		t.Errorf("exported without the guard: %v", x.Bundle)
	}
}

func TestExportOfAnImport(t *testing.T) {
	var v vectors
	contract(t, "flow_template_import_v1.json", &v)
	b := decode(t, v.Bundles[1].Canonical)
	tmpl := bundle.Template(b, func(prefix string) string { return prefix + "_" })
	x, err := checker().Export(tmpl, nil)
	if err != nil {
		t.Fatal(err)
	}
	again := x.Bundle
	if len(again.Hooks) != len(b.Hooks) || len(again.PreviewScreens) != 0 || again.Steps[2].Approval.ApproverRoleSlot != again.Transitions[2].RequiredRoleSlot {
		t.Errorf("exported %v", again)
	}
}
