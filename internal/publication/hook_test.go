// SPDX-License-Identifier: Apache-2.0
package publication_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// branches stands for Combine's Git side. It has no way to publish, so a hook
// that goes around the publication policy fails.
type branches struct {
	domain.GitForge
	domain.BranchComparer
	tip string
}

func (*branches) Name() string { return "combine" }

func (b *branches) CompareBranch(context.Context, string, string, string) (*domain.BranchComparison, error) {
	return &domain.BranchComparison{BranchExists: b.tip != "", BaseExists: true, Tip: b.tip}, nil
}

type roles struct {
	domain.IdentityProvider
	of map[string]string
}

func (r roles) GetAgentRoles(_ context.Context, agent string) ([]domain.IdentityRole, error) {
	return []domain.IdentityRole{{ID: r.of[agent]}}, nil
}

// gateEnv is newEnv with the item at a publish gate that role may approve.
func gateEnv(t *testing.T, mode flowv1.PublicationApprovalMode, role string) (*env, *workflow.Service, *branches) {
	t.Helper()
	e := newEnv(t, mode, leads, false)
	ctx := t.Context()
	hook := func(id, action string) domain.IntegrationHook {
		return domain.IntegrationHook{ID: id, TemplateID: "tpl-gate", TransitionID: "go", Event: "on_transition", AdapterType: "git-forge", Action: action, Config: json.RawMessage(`{}`)}
	}
	e.must(e.store.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl-gate", Name: "gate", Version: 1,
		Steps: []domain.Step{
			{ID: "gate", TemplateID: "tpl-gate", Key: "gate", Name: "Gate", Type: domain.StepTypeGate, Approval: &domain.ApprovalConfig{Mode: domain.ApprovalModeAny, RequiredApprovers: 1, ApproverRoleID: role}},
			{ID: "open", TemplateID: "tpl-gate", Key: "open", Name: "Open", Type: domain.StepTypeTask, Position: 1},
		},
		Transitions:      []domain.Transition{{ID: "go", TemplateID: "tpl-gate", Key: "go", Name: "Go", FromStepID: "gate", ToStepID: "open"}},
		IntegrationHooks: []domain.IntegrationHook{hook("h1", "publish_branch"), hook("h2", "open_pr")}}))
	e.must(e.store.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins-2", TemplateID: "tpl-gate", TemplateVersion: 1, TeamID: "team-a", ProjectID: "prj_1", Name: "g", Lead: "agt-lead",
		IntegrationConfigs: []domain.IntegrationConfig{
			{ID: "ic2", InstanceID: "ins-2", AdapterType: "combine", Config: json.RawMessage(`{"repo":"orbit"}`)},
			{ID: "ic3", InstanceID: "ins-2", AdapterType: "github", Config: json.RawMessage(`{"repo":"org/orbit"}`)}}}))
	e.must(e.store.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi-2", InstanceID: "ins-2", Title: "secret internal title", CurrentStepID: "gate", Priority: domain.PriorityNormal,
		Fields: json.RawMessage(`{"combine_branch":"wi-2-change","pr_title":"Fix the parser"}`)}))
	_, err := e.store.SetMergePolicy(ctx, "ins-2", 0, leads)
	e.must(err)
	git := &branches{tip: sha1}
	reg := domain.NewForgeRegistry()
	reg.Register(git)
	return e, workflow.New(e.store, roles{of: map[string]string{"lead": "role-lead", "dev": "role-dev"}}).WithForges(reg).WithChangePublisher(e.svc), git
}

func (e *env) allowGate(mode flowv1.PublicationApprovalMode) {
	e.t.Helper()
	_, err := e.store.SetPublicationPolicy(e.t.Context(), "ins-2", 0, &flowv1.PublicationPolicy{ApprovalMode: mode, PublishGrantId: "grant-1", PublishGrantRevision: 2,
		Target: &flowv1.PublicationTarget{Provider: "github", UpstreamRepoId: "gh-900", UpstreamBaseRef: "main"}})
	e.must(err)
}

func approve(svc *workflow.Service, actor *workflow.ActionActor, agent string) (*domain.WorkItem, error) {
	return svc.ApproveItem(context.Background(), workflow.ApproveRequest{WorkItemID: "wi-2", AgentID: agent, Actor: actor})
}

func TestGateWithPublishingOff(t *testing.T) {
	e, svc, _ := gateEnv(t, byHuman, "")
	if _, err := approve(svc, &person, "person-1"); err == nil || len(e.c.pushes) != 0 {
		t.Fatalf("err = %v, pushes = %v", err, e.c.pushes)
	}
	if item, err := e.store.GetWorkItem(t.Context(), "wi-2"); err != nil || item.CurrentStepID != "gate" {
		t.Errorf("item = %+v, %v", item, err)
	}
}

func TestGatePublishesTheReviewedCommit(t *testing.T) {
	e, svc, git := gateEnv(t, byHuman, "")
	e.allowGate(byHuman)
	e.must(patchFields(e, `{"combine_branch":"wi-2-change","pr_title":"Fix the parser","review_flags":{"commit":"`+sha1+`"}}`))

	git.tip = strings.Repeat("b", 40)
	if _, err := approve(svc, &person, "person-1"); !errors.Is(err, domain.ErrInvalidState) || len(e.c.pushes) != 0 {
		t.Fatalf("a commit after the review: err = %v, pushes = %v", err, e.c.pushes)
	}
	git.tip = sha1

	// The push works and the pull request doesn't: the next try only opens it.
	e.c.onPR = func() error { return errors.New("combine is down") }
	if _, err := approve(svc, &person, "person-1"); err == nil {
		t.Fatal("the item moved without a pull request")
	}
	e.c.onPR = nil
	item, err := approve(svc, &person, "person-1")
	if err != nil || item.CurrentStepID != "open" || item.ApprovedCommit != sha1 {
		t.Fatalf("item = %+v, %v", item, err)
	}
	if len(e.c.pushes) != 1 || e.c.pushes[0].GetContext().GetTarget().GetExpectedHeadSha() != sha1 || e.c.pushes[0].GetContext().GetActorSubject() != "person-1" {
		t.Errorf("pushes = %v", e.c.pushes)
	}
	last := e.c.prs[len(e.c.prs)-1].GetContent()
	if last.GetTitle() != "Fix the parser" || strings.Contains(last.GetBody(), "wi-2") {
		t.Errorf("text = %v", last)
	}
	links, err := e.store.ListExternalLinks(t.Context(), "wi-2")
	if err != nil || len(links) != 1 || links[0].ExternalID != "org/orbit#42" {
		t.Errorf("links = %+v, %v", links, err)
	}
}

// Vector first-push, through the gate: only the named commit starts the default
// branch, and it has no pull request.
func TestGatePublishesTheFirstCommit(t *testing.T) {
	e, svc, _ := gateEnv(t, byHuman, "")
	e.allowGate(byHuman)
	first := func(commit string) (*domain.WorkItem, error) {
		return svc.ApproveItem(t.Context(), workflow.ApproveRequest{WorkItemID: "wi-2", AgentID: "person-1", Actor: &person, FirstCommit: commit})
	}
	if _, err := first(sha2); err == nil || len(e.c.pushes) != 0 {
		t.Fatalf("another commit: err = %v, pushes = %v", err, e.c.pushes)
	}
	item, err := first(sha1)
	if err != nil || item.CurrentStepID != "open" {
		t.Fatalf("item = %+v, %v", item, err)
	}
	if len(e.c.pushes) != 1 || len(e.c.prs) != 0 {
		t.Fatalf("pushes = %v, pull requests = %v", e.c.pushes, e.c.prs)
	}
	if p := e.c.pushes[0]; !p.CreateDefaultBranch || p.SourceBranch != "wi-2-change" || p.Context.Target.BaseRef != "main" || p.Context.Target.ExpectedHeadSha != sha1 {
		t.Errorf("push = %v", p)
	}
	var fields map[string]any
	e.must(json.Unmarshal(item.Fields, &fields))
	if fields["combine_branch"] != "wi-2-change" || fields["upstream_branch"] != "main" || fields["published_commit"] != sha1 || fields["github_pr_number"] != nil {
		t.Errorf("fields = %v", fields)
	}
}

func TestGateNeedsAPublicTitle(t *testing.T) {
	e, svc, _ := gateEnv(t, byHuman, "")
	e.allowGate(byHuman)
	e.must(patchFields(e, `{"combine_branch":"wi-2-change","pr_title":""}`))
	if _, err := approve(svc, &person, "person-1"); err == nil || len(e.c.pushes) != 0 {
		t.Fatalf("the internal title was published: %v", err)
	}
}

func TestGateForAgents(t *testing.T) {
	for _, tc := range []struct {
		name, role, agent string
		mode              flowv1.PublicationApprovalMode
		want              bool
	}{
		{"lead with standing consent", "role-lead", "lead", byLead, true},
		{"lead without it", "role-lead", "lead", byHuman, false},
		{"another agent", "role-lead", "dev", byLead, false},
		{"a gate for everybody", "", "lead", byLead, false},
		{"the instance's Lead at a gate for everybody", "", "agt-lead", byLead, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, svc, _ := gateEnv(t, tc.mode, tc.role)
			e.allowGate(tc.mode)
			e.dir.leads = []string{tc.agent}
			agent := lead
			agent.Subject = tc.agent
			_, err := approve(svc, &agent, tc.agent)
			if (err == nil) != tc.want || (len(e.c.pushes) == 1) != tc.want {
				t.Errorf("err = %v, pushes = %v", err, e.c.pushes)
			}
		})
	}
}

func patchFields(e *env, fields string) error {
	_, err := e.store.PatchWorkItem(e.t.Context(), "wi-2", &domain.WorkItemPatch{Fields: json.RawMessage(fields)})
	return err
}
