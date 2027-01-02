// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
)

// messageChat keeps the plain messages by channel.
type messageChat struct {
	fakeChat
	messages []string
}

func (c *messageChat) PostMessage(_ context.Context, channel, text string, _ json.RawMessage) (int64, error) {
	c.messages = append(c.messages, channel+": "+text)
	return 1, nil
}

// everyRole is an identity provider that gives every agent the roles it lists, even the
// name of a slot.
type everyRole struct{ domain.IdentityProvider }

func (everyRole) GetAgentRoles(context.Context, string) ([]domain.IdentityRole, error) {
	return []domain.IdentityRole{{ID: "slot:approvers"}, {ID: "role_approver"}}, nil
}

// A template with empty slots: what needs one is closed to everybody, and its hooks
// don't look for another channel or job.
func TestEmptySlotsBlock(t *testing.T) {
	for name, identity := range map[string]domain.IdentityProvider{"without Hive": nil, "with Hive": everyRole{}} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			store, err := sqlite.Open("")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			step := func(id string, pos int) domain.Step {
				return domain.Step{ID: id, TemplateID: "tpl_1", Key: id, Name: id, Type: domain.StepTypeTask, Position: pos}
			}
			gate := step("gate", 1)
			gate.Type, gate.Approval = domain.StepTypeGate, &domain.ApprovalConfig{Mode: domain.ApprovalModeAny, RequiredApprovers: 1, ApproverRoleID: "slot:approvers", RejectionStepID: "open"}
			late := step("late", 2)
			late.TimedWake = &domain.StepTimedWake{AtField: "due", AgentID: "slot:agent", Prompt: "x"}
			tr := func(id, from, to, role string) domain.Transition {
				return domain.Transition{ID: id, TemplateID: "tpl_1", Key: id, Name: id, FromStepID: from, ToStepID: to, RequiredRoleID: role}
			}
			hook := func(id, transition, adapter, action, config string) domain.IntegrationHook {
				return domain.IntegrationHook{ID: id, TemplateID: "tpl_1", TransitionID: transition, Event: "on_transition", AdapterType: adapter, Action: action, Config: json.RawMessage(config)}
			}
			tmpl := &domain.WorkflowTemplate{
				ID: "tpl_1", Key: "imported", Name: "Imported", Version: 1, Steps: []domain.Step{step("open", 0), gate, late, step("done", 3)},
				Transitions: []domain.Transition{
					tr("t1_submit", "open", "gate", ""), tr("t2_skip", "open", "done", "slot:approvers"), tr("t3_pass", "gate", "late", "slot:approvers"),
					tr("t4_back", "gate", "open", ""), tr("t5_close", "gate", "done", ""), tr("t6_note", "open", "late", ""),
				},
				IntegrationHooks: []domain.IntegrationHook{
					hook("h1", "t1_submit", "chat", "post_message", `{"channel":"slot:news","template":"x"}`),
					hook("h2", "t1_submit", "nexus", "submit_job", `{"job":"slot:checks"}`),
					hook("h3", "t5_close", "flow", "close_without_publishing", `{}`),
					hook("h4", "t6_note", "chat", "post_message", `{"channel":"news","template":"{{item.title | upper}} {{printf}} {{item.fields.risk}}"}`),
				},
			}
			if err := store.ImportTemplate(ctx, tmpl, &domain.TemplateImport{SourceID: "c", EntryID: "e", EntryDigest: "d", Key: "imported", Kept: []byte("{}")}); err != nil {
				t.Fatal(err)
			}
			if err := store.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_1", Key: "one", Name: "One", TemplateID: "tpl_1", TeamID: "t", Status: domain.InstanceStatusActive}); err != nil {
				t.Fatal(err)
			}
			fields := fmt.Sprintf(`{"notify_channel":"general","risk":"low","due":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
			if err := store.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi_1", InstanceID: "ins_1", Title: "a {{b}}", CurrentStepID: "open", AssignedAgentID: "dev", Priority: domain.PriorityNormal, Fields: json.RawMessage(fields)}); err != nil {
				t.Fatal(err)
			}
			chat := &messageChat{}
			svc := New(store, identity, evaluators.New()).WithChat(chat)
			groups := []string{"slot:approvers", "role_approver"}
			move := func(id string) error {
				_, err := svc.TransitionItem(ctx, TransitionRequest{WorkItemID: "wi_1", TransitionID: id, CallerIDs: []string{"lead"}, CallerGroups: groups, Reason: "r"})
				return err
			}
			refused := func(what string, err error) {
				t.Helper()
				if !errors.Is(err, domain.ErrSlotEmpty) || !errors.Is(err, domain.ErrPermissionDenied) {
					t.Errorf("%s: %v, want the empty slot to refuse it", what, err)
				}
			}
			approve := func(transition string) error {
				_, err := svc.ApproveItem(ctx, ApproveRequest{WorkItemID: "wi_1", CallerID: "lead", Groups: groups, AuthMethod: AuthMethodOIDC, TransitionID: transition})
				return err
			}
			// fill gives the template a role in place of the gate's slot, as PATCH does.
			fill := func(change func(t *domain.WorkflowTemplate)) {
				t.Helper()
				got, err := store.GetTemplate(ctx, "tpl_1")
				if err != nil {
					t.Fatal(err)
				}
				change(got)
				if err := store.UpdateTemplate(ctx, got); err != nil {
					t.Fatal(err)
				}
			}

			refused("transition", move("t2_skip"))
			if err := move("t1_submit"); err != nil {
				t.Fatal(err)
			}
			refused("approval", approve(""))
			_, err = svc.RejectItem(ctx, RejectRequest{WorkItemID: "wi_1", CallerID: "lead", Groups: groups, AuthMethod: AuthMethodOIDC})
			refused("rejection", err)
			refused("close", move("t5_close"))
			fill(func(t *domain.WorkflowTemplate) { t.Steps[1].Approval.ApproverRoleID = "role_approver" })
			refused("approval with an empty transition role", approve(""))
			refused("approval with the transition named", approve("t3_pass"))
			if list, err := store.ListApprovals(ctx, "wi_1", "gate"); err != nil || len(list) != 0 {
				t.Errorf("approvals = %v, %v, want none recorded", list, err)
			}
			w, err := store.GetWorkItem(ctx, "wi_1")
			if err != nil || w.CurrentStepID != "gate" || strings.Contains(string(w.Fields), "last_hook_error") {
				t.Errorf("item = %+v, %v", w, err)
			}
			if len(chat.messages)+len(chat.notices) != 0 {
				t.Errorf("messages = %q %v: a hook with an empty slot ran", chat.messages, chat.notices)
			}

			// Filled, it works like any other.
			fill(func(t *domain.WorkflowTemplate) { t.Transitions[2].RequiredRoleID = "role_approver" })
			if err := approve(""); err != nil {
				t.Fatal(err)
			}
			if w, err = store.GetWorkItem(ctx, "wi_1"); err != nil || w.CurrentStepID != "late" {
				t.Errorf("item = %+v, %v, want it past the gate", w, err)
			}
			if list, err := store.ListSchedules(ctx, domain.ScheduleFilter{WorkItemID: "wi_1"}); err != nil || len(list) != 0 {
				t.Errorf("schedules = %v, %v: the assignee isn't the agent to choose", list, err)
			}

			// A text in no grammar of Flow's stays as it is, and a value is no template.
			w.CurrentStepID = "open"
			if err := store.UpdateWorkItem(ctx, w); err != nil {
				t.Fatal(err)
			}
			fill(func(t *domain.WorkflowTemplate) {
				t.IntegrationHooks[3].Config = json.RawMessage(`{"channel":"news","template":"{{item.title | upper}} {{item.fields.risk}}"}`)
			})
			if err := move("t6_note"); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(chat.messages, "|"); got != "news: A {{B}} low" {
				t.Errorf("messages = %q", got)
			}
		})
	}
}
