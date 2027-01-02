// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
)

func openHumanStore(t *testing.T) domain.Store {
	t.Helper()
	s, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := SeedBuiltinTemplates(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	return s
}

// roleIdentity is an IdentityProvider whose GetAgentRoles answers from roles
// and counts its calls; unknown agents get err.
type roleIdentity struct {
	roles map[string][]string
	err   error
	calls int
}

func (r *roleIdentity) ResolveAgent(context.Context, string) (*domain.IdentityAgent, error) {
	return nil, domain.ErrNotFound
}
func (r *roleIdentity) ResolveRole(context.Context, string) (*domain.IdentityRole, error) {
	return nil, domain.ErrNotFound
}
func (r *roleIdentity) GetTeamMembers(context.Context, string) ([]domain.IdentityAgent, error) {
	return nil, nil
}
func (r *roleIdentity) GetAgentRoles(_ context.Context, agentID string) ([]domain.IdentityRole, error) {
	r.calls++
	ids, ok := r.roles[agentID]
	if !ok && r.err != nil {
		return nil, r.err
	}
	out := make([]domain.IdentityRole, 0, len(ids))
	for _, id := range ids {
		out = append(out, domain.IdentityRole{ID: id})
	}
	return out, nil
}

func TestRenderTemplate_ItemFields(t *testing.T) {
	item := &domain.WorkItem{ID: "wi_1", Title: "Sign NDA", Priority: domain.PriorityHigh,
		Fields: json.RawMessage(`{"response":"signed","count":3,"due_at":null}`)}
	for tmpl, want := range map[string]string{
		"{{item.id}} {{item.title}} ({{item.priority}})":                                                        "wi_1 Sign NDA (high)",
		"r={{item.fields.response}} c={{item.fields.count}} d={{item.fields.due_at}} m={{item.fields.missing}}": "r=signed c=3 d= m=",
		"x{{if item.fields.response}} — {{item.fields.response}}{{end}}":                                        "x — signed",
		"x{{if item.fields.missing}} — {{item.fields.missing}}{{end}}":                                          "x",
		"plain {{.Broken": "plain {{.Broken",
	} {
		if got := renderTemplate(tmpl, item, ""); got != want {
			t.Errorf("renderTemplate(%q) = %q, want %q", tmpl, got, want)
		}
	}
}

func TestHumanAction_BuiltinTemplate(t *testing.T) {
	s := openHumanStore(t)
	tpl, err := s.GetTemplate(context.Background(), BuiltinHumanActionTemplateID)
	if err != nil {
		t.Fatal(err)
	}
	if tpl.Key != "human-action" || tpl.Name != "human-action" || len(tpl.Steps) != 4 || len(tpl.Transitions) != 6 {
		t.Fatalf("template = %+v", tpl)
	}
	for _, st := range tpl.Steps {
		if st.Type != domain.StepTypeTask {
			t.Errorf("step %s type = %s", st.ID, st.Type)
		}
	}
	if tr := findTransition(tpl, "complete"); tr == nil || tr.ID != "trn_ha_complete" || tr.FromStepID != "stp_ha_open" || tr.ToStepID != "stp_ha_done" {
		t.Errorf("complete = %+v", tr)
	}
	if tr := findTransition(tpl, "decline"); tr == nil || tr.ToStepID != "stp_ha_declined" {
		t.Errorf("decline = %+v", tr)
	}
}

func humanActionItem(t *testing.T, s domain.Store, instConfig, fields string) (*Service, *recordingChat, *domain.WorkItem) {
	t.Helper()
	ctx := context.Background()
	inst := &domain.WorkflowInstance{
		ID: "ins_ha", TemplateID: BuiltinHumanActionTemplateID, TemplateVersion: 1, TeamID: "team",
		Name: "asks", Status: domain.InstanceStatusActive,
	}
	if instConfig != "" {
		inst.IntegrationConfigs = []domain.IntegrationConfig{{ID: "ic_ha", InstanceID: "ins_ha", AdapterType: "chat", Config: json.RawMessage(instConfig)}}
	}
	if err := s.CreateInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}
	w := &domain.WorkItem{ID: "wi_ha", InstanceID: "ins_ha", Title: "Approve the budget", CurrentStepID: "stp_ha_open",
		Priority: domain.PriorityNormal, Fields: json.RawMessage(fields)}
	if err := s.CreateWorkItem(ctx, w); err != nil {
		t.Fatal(err)
	}
	chat := &recordingChat{}
	return New(s, nil, evaluators.New()).WithChat(chat), chat, w
}

func TestHumanAction_OutcomeNoticeMentionsRequester(t *testing.T) {
	for _, tc := range []struct {
		name, instConfig, fields, transition string
		channel, content                     string
		mentions                             []string
	}{
		{"complete with response", "", `{"requester":"@agent-x","notify_channel":"ops","response":"Approved, see doc"}`, "trn_ha_complete",
			"ops", "@agent-x Human action wi_ha completed: Approve the budget\n\nResponse: Approved, see doc", []string{"agent-x"}},
		{"decline without response", "", `{"requester":"agent-x","notify_channel":"ops"}`, "trn_ha_decline",
			"ops", "@agent-x Human action wi_ha declined: Approve the budget", []string{"agent-x"}},
		{"requested_by fallback, reply channel", "", `{"requested_by":["a1","a2"],"reply_channel":"dm-here"}`, "trn_ha_complete",
			"dm-here", "@a1 @a2 Human action wi_ha completed: Approve the budget", []string{"a1", "a2"}},
		{"instance channel", `{"channel":"general"}`, `{"requester":"agent-x"}`, "trn_ha_complete",
			"general", "@agent-x Human action wi_ha completed: Approve the budget", []string{"agent-x"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openHumanStore(t)
			svc, chat, w := humanActionItem(t, s, tc.instConfig, tc.fields)
			if _, err := svc.TransitionItem(context.Background(), TransitionRequest{WorkItemID: w.ID, TransitionID: tc.transition, ActorAgentID: "kaz"}); err != nil {
				t.Fatal(err)
			}
			if len(chat.notices) != 1 {
				t.Fatalf("notices = %+v msgs = %v", chat.notices, chat.msgs)
			}
			n := chat.notices[0]
			if n.Channel != tc.channel || n.Content != tc.content || !slices.Equal(n.Mentions, tc.mentions) {
				t.Errorf("notice = %+v", n)
			}
		})
	}
}

// Blocking needs a reason, which the requester gets; unblocking tells the
// assignee, also when they are a person.
func TestHumanAction_BlockAndUnblock(t *testing.T) {
	ctx := context.Background()
	s := openHumanStore(t)
	svc, chat, w := humanActionItem(t, s, "", `{"requester":"flow-dev","notify_channel":"ops"}`)
	svc.WithPrincipals(testDirectory)
	assignee := "sub-kaz"
	if _, err := s.PatchWorkItem(ctx, w.ID, &domain.WorkItemPatch{AssignedAgentID: &assignee}); err != nil {
		t.Fatal(err)
	}
	move := func(transition, reason, step string) domain.ChatNotice {
		t.Helper()
		before := len(chat.notices)
		got, err := svc.TransitionItem(ctx, TransitionRequest{WorkItemID: w.ID, TransitionID: transition, Reason: reason, ActorAgentID: "kaz"})
		if err != nil || got.CurrentStepID != step {
			t.Fatalf("%s: item = %+v, err = %v", transition, got, err)
		}
		if len(chat.notices) != before+1 {
			t.Fatalf("%s: notices = %+v msgs = %v", transition, chat.notices, chat.msgs)
		}
		return chat.notices[before]
	}

	for _, reason := range []string{"", "  \n"} {
		if _, err := svc.TransitionItem(ctx, TransitionRequest{WorkItemID: w.ID, TransitionID: "block", Reason: reason}); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("block with reason %q: err = %v", reason, err)
		}
	}
	if got, _ := s.GetWorkItem(ctx, w.ID); got.CurrentStepID != "stp_ha_open" || len(chat.notices)+len(chat.msgs) != 0 {
		t.Fatalf("refused block: item = %+v, notices = %+v", got, chat.notices)
	}

	n := move("block", "Needs the webhook URL from @someone {{item.id}}", "stp_ha_blocked")
	if want := "@flow-dev Human action wi_ha blocked: Approve the budget\n\nReason: Needs the webhook URL from @\u200bsomeone {{item.id}}"; n.Channel != "ops" || n.Content != want || !slices.Equal(n.Mentions, []string{"flow-dev"}) {
		t.Errorf("block notice = %+v", n)
	}
	n = move("unblock", "", "stp_ha_open")
	if n.Channel != "ops" || n.Content != "@kaz Human action wi_ha unblocked: Approve the budget" || !slices.Equal(n.Mentions, []string{"kaz"}) {
		t.Errorf("unblock notice = %+v", n)
	}
	move("block", "Again", "stp_ha_blocked")
	if n = move("complete_blocked", "", "stp_ha_done"); !strings.Contains(n.Content, "wi_ha completed") {
		t.Errorf("complete notice = %+v", n)
	}
}

func TestHumanAction_DeclineBlocked(t *testing.T) {
	s := openHumanStore(t)
	svc, chat, w := humanActionItem(t, s, "", `{"requester":"agent-x","notify_channel":"ops"}`)
	for _, m := range []string{"block", "decline_blocked"} {
		if _, err := svc.TransitionItem(context.Background(), TransitionRequest{WorkItemID: w.ID, TransitionID: m, Reason: "no"}); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := s.GetWorkItem(context.Background(), w.ID); got.CurrentStepID != "stp_ha_declined" || len(chat.notices) != 2 || !strings.Contains(chat.notices[1].Content, "wi_ha declined") {
		t.Errorf("item = %+v, notices = %+v", got, chat.notices)
	}
}

// An unassigned item has nobody to tell, so unblocking it only posts.
func TestHumanAction_UnblockUnassigned(t *testing.T) {
	s := openHumanStore(t)
	svc, chat, w := humanActionItem(t, s, "", `{"notify_channel":"ops"}`)
	for _, m := range []string{"block", "unblock"} {
		if _, err := svc.TransitionItem(context.Background(), TransitionRequest{WorkItemID: w.ID, TransitionID: m, Reason: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	if len(chat.notices) != 0 || len(chat.msgs) != 2 || !strings.Contains(chat.msgs[1], "wi_ha unblocked") {
		t.Errorf("notices = %+v, msgs = %v", chat.notices, chat.msgs)
	}
}

// Blocking is no progress: an instance at its max_wip doesn't refuse it, and
// neither does a missing approval.
func TestHumanAction_BlockedIsNotActive(t *testing.T) {
	s := openHumanStore(t)
	tpl, err := s.GetTemplate(context.Background(), BuiltinHumanActionTemplateID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(inactiveSteps(tpl), "stp_ha_blocked") || startsActive(tpl, &domain.WorkItem{CurrentStepID: "stp_ha_open"}, "stp_ha_blocked") {
		t.Error("blocked counts as active")
	}
	for id, want := range map[string]bool{"block": false, "unblock": false, "complete_blocked": true, "complete": true} {
		if got := goesForward(tpl, findTransition(tpl, id)); got != want {
			t.Errorf("goesForward(%s) = %v, want %v", id, got, want)
		}
	}
}

// A person is not pinged for being the requester; an agent still is.
func TestHumanAction_OutcomeNoticeSkipsPeople(t *testing.T) {
	for requester, want := range map[string][]string{"kaz": nil, "@Kaz": nil, "flow-dev": {"flow-dev"}} {
		t.Run(requester, func(t *testing.T) {
			s := openHumanStore(t)
			svc, chat, w := humanActionItem(t, s, "", `{"requester":"`+requester+`","notify_channel":"ops"}`)
			svc.WithPrincipals(testDirectory)
			if _, err := svc.TransitionItem(context.Background(), TransitionRequest{WorkItemID: w.ID, TransitionID: "complete"}); err != nil {
				t.Fatal(err)
			}
			if want == nil {
				if len(chat.notices) != 0 || len(chat.msgs) != 1 || strings.Contains(chat.msgs[0], "@") {
					t.Errorf("notices = %+v msgs = %v", chat.notices, chat.msgs)
				}
				return
			}
			if len(chat.notices) != 1 || !slices.Equal(chat.notices[0].Mentions, want) {
				t.Errorf("notices = %+v", chat.notices)
			}
		})
	}
}

func TestHumanAction_NoRequesterPostsPlainMessage(t *testing.T) {
	s := openHumanStore(t)
	svc, chat, w := humanActionItem(t, s, "", `{"notify_channel":"ops"}`)
	if _, err := svc.TransitionItem(context.Background(), TransitionRequest{WorkItemID: w.ID, TransitionID: "complete"}); err != nil {
		t.Fatal(err)
	}
	if len(chat.notices) != 0 || len(chat.msgs) != 1 || !strings.Contains(chat.msgs[0], "Human action wi_ha completed") {
		t.Errorf("notices = %+v msgs = %v", chat.notices, chat.msgs)
	}
}

// gateFixture stores a template whose gate requires role reviewers and an
// item waiting at it.
func gateFixture(t *testing.T, s domain.Store, guard string, noSelf bool) *domain.WorkItem {
	t.Helper()
	ctx := context.Background()
	if err := s.CreateTemplate(ctx, &domain.WorkflowTemplate{
		ID: "tpl_g", Name: "gated", Version: 1,
		Steps: []domain.Step{
			{ID: "stp_g_work", TemplateID: "tpl_g", Key: "work", Name: "Work", Type: domain.StepTypeTask, Position: 0},
			{ID: "stp_g_gate", TemplateID: "tpl_g", Key: "gate", Name: "Gate", Type: domain.StepTypeGate, Position: 1,
				Approval: &domain.ApprovalConfig{Mode: domain.ApprovalModeAny, RequiredApprovers: 1, ApproverRoleID: "reviewers",
					RejectionStepID: "stp_g_work", NoSelfApproval: noSelf}},
			{ID: "stp_g_done", TemplateID: "tpl_g", Key: "done", Name: "Done", Type: domain.StepTypeTask, Position: 2},
		},
		Transitions: []domain.Transition{
			{ID: "trn_g_submit", TemplateID: "tpl_g", Key: "submit", FromStepID: "stp_g_work", ToStepID: "stp_g_gate"},
			{ID: "trn_g_pass", TemplateID: "tpl_g", Key: "pass", FromStepID: "stp_g_gate", ToStepID: "stp_g_done", Guard: guard},
			{ID: "trn_g_back", TemplateID: "tpl_g", Key: "back", FromStepID: "stp_g_gate", ToStepID: "stp_g_work"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_g", TemplateID: "tpl_g", TemplateVersion: 1, TeamID: "team", Name: "g"}); err != nil {
		t.Fatal(err)
	}
	w := &domain.WorkItem{ID: "wi_g", InstanceID: "ins_g", Title: "gated", CurrentStepID: "stp_g_gate", Priority: domain.PriorityNormal,
		Fields: json.RawMessage(`{"requester":"kaz"}`)}
	if err := s.CreateWorkItem(ctx, w); err != nil {
		t.Fatal(err)
	}
	return w
}

func TestApproveItem_ApproverRoleByCallerKind(t *testing.T) {
	notFound := errors.New("hive: agent not found")
	for _, tc := range []struct {
		name     string
		identity bool
		req      ApproveRequest
		wantErr  error
		hive     int // expected GetAgentRoles calls
	}{
		{"human in group, Hive not asked", true, ApproveRequest{AgentID: "sub-ann", AuthMethod: "oidc", Groups: []string{"staff", "reviewers"}}, nil, 0},
		{"human not in group", true, ApproveRequest{AgentID: "sub-ann", AuthMethod: "oidc", Groups: []string{"staff"}}, domain.ErrPermissionDenied, 0},
		{"human without Hive still checked", false, ApproveRequest{AgentID: "sub-ann", AuthMethod: "oidc"}, domain.ErrPermissionDenied, 0},
		{"agent with group", true, ApproveRequest{AgentID: "bot", AuthMethod: "mtls", Groups: []string{"reviewers"}}, nil, 0},
		{"agent with Hive role", true, ApproveRequest{AgentID: "agent-r", AuthMethod: "mtls"}, nil, 1},
		{"agent without role", true, ApproveRequest{AgentID: "agent-x", AuthMethod: "key", Groups: []string{"other"}}, domain.ErrPermissionDenied, 1},
		{"agent without Hive", false, ApproveRequest{AgentID: "agent-x", AuthMethod: "key"}, domain.ErrPermissionDenied, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openHumanStore(t)
			w := gateFixture(t, s, "", false)
			id := &roleIdentity{roles: map[string][]string{"agent-r": {"reviewers"}, "agent-x": {"devs"}}, err: notFound}
			svc := New(s, nil, evaluators.New())
			if tc.identity {
				svc = New(s, id, evaluators.New())
			}
			req := tc.req
			req.WorkItemID = w.ID
			_, err := svc.ApproveItem(context.Background(), req)
			if !errors.Is(err, tc.wantErr) && (tc.wantErr != nil || err != nil) {
				t.Errorf("err = %v, want %v", err, tc.wantErr)
			}
			if id.calls != tc.hive {
				t.Errorf("GetAgentRoles calls = %d, want %d", id.calls, tc.hive)
			}
			// Rejecting follows the same rule.
			if tc.wantErr != nil {
				rej := RejectRequest{WorkItemID: w.ID, AgentID: req.AgentID, AuthMethod: req.AuthMethod, Groups: req.Groups}
				if _, err := svc.RejectItem(context.Background(), rej); !errors.Is(err, tc.wantErr) {
					t.Errorf("reject err = %v, want %v", err, tc.wantErr)
				}
			}
		})
	}
}

func TestApproveItem_GuardSeesActorGroups(t *testing.T) {
	s := openHumanStore(t)
	w := gateFixture(t, s, `"leads" in actor.groups`, false)
	svc := New(s, nil, evaluators.New())
	ctx := context.Background()
	_, err := svc.ApproveItem(ctx, ApproveRequest{WorkItemID: w.ID, AgentID: "ann", AuthMethod: "oidc", Groups: []string{"reviewers"}})
	if !errors.Is(err, domain.ErrGuardDenied) {
		t.Fatalf("err = %v, want guard denied", err)
	}
	got, err := svc.ApproveItem(ctx, ApproveRequest{WorkItemID: w.ID, AgentID: "ann", AuthMethod: "oidc", Groups: []string{"reviewers", "leads"}})
	if err != nil || got.CurrentStepID != "stp_g_done" {
		t.Fatalf("item = %+v, err = %v", got, err)
	}
	// A guard on actor.groups evaluates (to false) when no groups are known.
	if err := evaluators.New().EvaluateGuard(`"x" in actor.groups`, domain.GuardContext{}); !errors.Is(err, domain.ErrGuardDenied) {
		t.Errorf("nil groups: err = %v", err)
	}
}

func TestTransitionItem_GuardSeesCallerGroups(t *testing.T) {
	s := openHumanStore(t)
	gateFixture(t, s, "", false)
	ctx := context.Background()
	if err := s.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi_t", InstanceID: "ins_g", Title: "t", CurrentStepID: "stp_g_work", Priority: domain.PriorityNormal}); err != nil {
		t.Fatal(err)
	}
	tpl, _ := s.GetTemplate(ctx, "tpl_g")
	for i := range tpl.Transitions {
		if tpl.Transitions[i].ID == "trn_g_submit" {
			tpl.Transitions[i].Guard = `"ops" in actor.groups`
		}
	}
	if err := s.UpdateTemplate(ctx, tpl); err != nil {
		t.Fatal(err)
	}
	svc := New(s, nil, evaluators.New())
	if _, err := svc.TransitionItem(ctx, TransitionRequest{WorkItemID: "wi_t", TransitionID: "submit", CallerGroups: []string{"dev"}}); !errors.Is(err, domain.ErrGuardDenied) {
		t.Fatalf("err = %v, want guard denied", err)
	}
	if _, err := svc.TransitionItem(ctx, TransitionRequest{WorkItemID: "wi_t", TransitionID: "submit", CallerGroups: []string{"ops"}}); err != nil {
		t.Fatal(err)
	}
}

func TestActionChecker_AwaitsApproval(t *testing.T) {
	ctx := context.Background()
	human := func(groups ...string) ActionCaller {
		return ActionCaller{IDs: []string{"ann", "sub-ann"}, AuthMethod: "oidc", Groups: groups}
	}
	for _, tc := range []struct {
		name     string
		guard    string
		noSelf   bool
		caller   ActionCaller
		approved string // an earlier approval by
		assignee string
		identity bool
		want     bool
	}{
		{"role held", "", false, human("reviewers"), "", "", false, true},
		{"role not held", "", false, human("staff"), "", "", false, false},
		{"already decided", "", false, human("reviewers"), "sub-ann", "", false, false},
		{"other approver decided", "", false, human("reviewers"), "bob", "", false, true},
		{"self approval refused", "", true, ActionCaller{IDs: []string{"kaz"}, AuthMethod: "oidc", Groups: []string{"reviewers"}}, "", "", false, false},
		{"guard denies caller", `actor.agent_id == "bob"`, false, human("reviewers"), "", "", false, false},
		{"guard allows caller", `actor.agent_id == "ann"`, false, human("reviewers"), "", "", false, true},
		{"assigned gate without role", "", false, human(), "", "ann", false, true},
		{"agent Hive role", "", false, ActionCaller{IDs: []string{"agent-r"}, AuthMethod: "mtls"}, "", "", true, true},
		{"agent without Hive is strict", "", false, ActionCaller{IDs: []string{"agent-r"}, AuthMethod: "mtls"}, "", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openHumanStore(t)
			w := gateFixture(t, s, tc.guard, tc.noSelf)
			if tc.assignee != "" {
				w.AssignedAgentID = tc.assignee
				if err := s.UpdateWorkItem(ctx, w); err != nil {
					t.Fatal(err)
				}
			}
			if tc.approved != "" {
				if err := s.RecordApproval(ctx, &domain.Approval{ID: "apr_1", WorkItemID: w.ID, StepID: w.CurrentStepID,
					AgentID: tc.approved, Decision: domain.ApprovalDecisionApproved}); err != nil {
					t.Fatal(err)
				}
			}
			var svc *Service
			if tc.identity {
				svc = New(s, &roleIdentity{roles: map[string][]string{"agent-r": {"reviewers"}}}, evaluators.New())
			} else {
				svc = New(s, nil, evaluators.New())
			}
			tpl, _ := s.GetTemplate(ctx, "tpl_g")
			got, err := svc.NewActionChecker(tc.caller).AwaitsApproval(ctx, tpl, w)
			if err != nil || got != tc.want {
				t.Errorf("AwaitsApproval = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

func TestActionChecker_UnassignedGateWithoutRoleTargetsNobody(t *testing.T) {
	s := openHumanStore(t)
	ctx := context.Background()
	tpl, err := s.GetTemplate(ctx, BuiltinDualForgeSDLCTemplateID)
	if err != nil {
		t.Fatal(err)
	}
	var gate *domain.Step
	for i := range tpl.Steps {
		if tpl.Steps[i].ID == "stp_df_publish_gate" {
			gate = &tpl.Steps[i]
		}
	}
	c := New(s, nil, evaluators.New()).NewActionChecker(ActionCaller{IDs: []string{"kaz"}, AuthMethod: "oidc", Groups: []string{"admins", "reviewers"}})
	if c.TargetsCaller(ctx, gate, &domain.WorkItem{CurrentStepID: gate.ID}) {
		t.Error("publish gate targets the caller")
	}
	if !c.TargetsCaller(ctx, gate, &domain.WorkItem{CurrentStepID: gate.ID, AssignedAgentID: "KAZ"}) {
		t.Error("assigned publish gate does not target the assignee")
	}
}
