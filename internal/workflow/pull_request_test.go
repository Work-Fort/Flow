// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
)

// fakePRForge is an in-memory "github" forge holding one pull request, org/app#5.
// Methods it does not override panic through the nil embedded interface.
type fakePRForge struct {
	domain.GitForge
	pr         domain.ForgePullRequest
	comments   []string
	updates    int
	mergeTitle string
	failUpdate error
	checks     []domain.CommitCheck
	checksErr  error
	checkedSHA string

	// The checks of the base commit, baseSHA.
	baseChecks    []domain.CommitCheck
	baseChecksErr error
}

const baseSHA = "ba5e"

func (f *fakePRForge) ListCommitChecks(_ context.Context, _, sha string) ([]domain.CommitCheck, error) {
	if sha == baseSHA {
		return f.baseChecks, f.baseChecksErr
	}
	f.checkedSHA = sha
	return f.checks, f.checksErr
}

func (f *fakePRForge) Name() string { return "github" }

func (f *fakePRForge) check(repo string, n int64) error {
	if repo != "org/app" || n != f.pr.Number {
		return domain.ErrNotFound
	}
	return nil
}

func (f *fakePRForge) CreatePullRequest(_ context.Context, in domain.CreatePullRequestInput) (*domain.ForgePullRequest, error) {
	f.pr = domain.ForgePullRequest{Number: 5, Title: in.Title, Body: in.Body, State: "open", HeadSHA: "c0ffee", TargetBranch: in.TargetBranch, BaseSHA: baseSHA}
	pr := f.pr
	return &pr, nil
}

func (f *fakePRForge) GetPullRequest(_ context.Context, repo string, n int64) (*domain.ForgePullRequest, error) {
	if err := f.check(repo, n); err != nil {
		return nil, err
	}
	pr := f.pr
	return &pr, nil
}

func (f *fakePRForge) UpdatePullRequest(_ context.Context, in domain.UpdatePullRequestInput) (*domain.ForgePullRequest, error) {
	if err := f.check(in.Repo, in.Number); err != nil {
		return nil, err
	}
	if f.failUpdate != nil {
		return nil, f.failUpdate
	}
	f.updates++
	if in.Title != nil {
		f.pr.Title = *in.Title
	}
	if in.Body != nil {
		f.pr.Body = *in.Body
	}
	if in.State != nil {
		f.pr.State = *in.State
	}
	pr := f.pr
	return &pr, nil
}

func (f *fakePRForge) AddComment(_ context.Context, repo string, n int64, body string) error {
	if err := f.check(repo, n); err != nil {
		return err
	}
	f.comments = append(f.comments, body)
	return nil
}

func (f *fakePRForge) MergePullRequest(_ context.Context, in domain.MergePullRequestInput) (*domain.MergePullRequestResult, error) {
	f.mergeTitle = in.CommitTitle
	return &domain.MergePullRequestResult{SHA: "m3rg3d", Merged: true}, nil
}

const internalNote = "INTERNAL: see #secret-channel"

func newPRFixture(t *testing.T, fields string) (domain.Store, *Service, *fakePRForge) {
	t.Helper()
	ctx := context.Background()
	store, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := SeedBuiltinTemplates(ctx, store); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateInstance(ctx, &domain.WorkflowInstance{
		ID: "ins_pr", TemplateID: BuiltinDualForgeSDLCTemplateID, TemplateVersion: 1, TeamID: "team_1", Name: "sdlc",
		IntegrationConfigs: []domain.IntegrationConfig{
			{ID: "ic_pr_gh", InstanceID: "ins_pr", AdapterType: "github", Config: json.RawMessage(`{"repo":"org/app"}`)},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateWorkItem(ctx, &domain.WorkItem{
		ID: "wi_pr", InstanceID: "ins_pr", Title: "Item title", Description: internalNote,
		CurrentStepID: "stp_df_github_pr_open", Fields: json.RawMessage(fields),
	}); err != nil {
		t.Fatal(err)
	}
	forge := &fakePRForge{}
	reg := domain.NewForgeRegistry()
	reg.Register(forge)
	return store, New(store, nil, evaluators.New()).WithForges(reg), forge
}

// openPR runs the open_pr hook, as approving the publish gate does.
func openPR(t *testing.T, store domain.Store, svc *Service) {
	t.Helper()
	ctx := context.Background()
	item, err := store.GetWorkItem(ctx, "wi_pr")
	if err != nil {
		t.Fatal(err)
	}
	inst, err := store.GetInstance(ctx, "ins_pr")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.fireForgeHook(ctx, inst, domain.IntegrationHook{AdapterType: "github", Action: "open_pr"}, item, hookOverrides{}); err != nil {
		t.Fatalf("open_pr: %v", err)
	}
}

func setPRFields(t *testing.T, store domain.Store, patch map[string]string) {
	t.Helper()
	raw := map[string]json.RawMessage{}
	for k, v := range patch {
		raw[k] = mustMarshalJSON(v)
	}
	if _, err := store.PatchWorkItem(context.Background(), "wi_pr", &domain.WorkItemPatch{FieldsPatch: raw}); err != nil {
		t.Fatal(err)
	}
}

// prAudits returns the decoded payloads of the events of one type.
func prAudits(t *testing.T, store domain.Store, typ domain.AuditEventType) []map[string]any {
	t.Helper()
	evs, err := store.ListAuditEventsByWorkflow(context.Background(), "ins_pr")
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, e := range evs {
		if e.Type != typ {
			continue
		}
		if e.AgentID != "lead" {
			t.Errorf("%s audit agent = %q, want lead", typ, e.AgentID)
		}
		var p map[string]any
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

func TestOpenPR_PublishesOnlyPublicText(t *testing.T) {
	for name, tc := range map[string]struct{ fields, title, body string }{
		"generated":     {`{"combine_branch":"feat/x"}`, "Item title", "Item title\n\nWork item: wi_pr"},
		"title only":    {`{"combine_branch":"feat/x","pr_title":"Public"}`, "Public", "Public\n\nWork item: wi_pr"},
		"title, body":   {`{"combine_branch":"feat/x","pr_title":"Public","pr_body":"Public body"}`, "Public", "Public body"},
		"blank, number": {`{"combine_branch":"feat/x","pr_title":7,"pr_body":"  "}`, "Item title", "Item title\n\nWork item: wi_pr"},
	} {
		t.Run(name, func(t *testing.T) {
			store, svc, forge := newPRFixture(t, tc.fields)
			openPR(t, store, svc)
			if forge.pr.Title != tc.title || forge.pr.Body != tc.body {
				t.Fatalf("published %q / %q, want %q / %q", forge.pr.Title, forge.pr.Body, tc.title, tc.body)
			}
		})
	}
}

func TestMergePR_CommitTitleIsPublicTitle(t *testing.T) {
	store, svc, forge := newPRFixture(t, `{"combine_branch":"feat/x","pr_title":"Public"}`)
	openPR(t, store, svc)
	approved := forge.pr.HeadSHA
	if _, err := store.PatchWorkItem(context.Background(), "wi_pr", &domain.WorkItemPatch{ApprovedCommit: &approved}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.TransitionItem(context.Background(), TransitionRequest{WorkItemID: "wi_pr", TransitionID: "trn_df_merge"}); err != nil {
		t.Fatal(err)
	}
	if forge.mergeTitle != "Public (#5)" {
		t.Fatalf("merge commit title = %q", forge.mergeTitle)
	}
}

func TestUpdatePullRequest(t *testing.T) {
	ctx := context.Background()
	store, svc, forge := newPRFixture(t, `{"combine_branch":"feat/x"}`)
	openPR(t, store, svc)
	forge.pr.Body = internalNote // as published by an older Flow
	setPRFields(t, store, map[string]string{"pr_title": "Public", "pr_body": "Public body"})
	req := UpdatePullRequestRequest{WorkItemID: "wi_pr", ActorAgentID: "lead", DryRun: true}

	res, err := svc.UpdatePullRequest(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	want := PullRequestUpdate{
		WorkItemID: "wi_pr", Repo: "org/app", Number: 5, DryRun: true, Changed: true,
		Old: PullRequestText{Title: "Item title", Body: internalNote},
		New: PullRequestText{Title: "Public", Body: "Public body"},
	}
	if *res != want {
		t.Fatalf("dry run = %+v, want %+v", *res, want)
	}
	if forge.updates != 0 {
		t.Fatal("dry run changed the pull request")
	}

	req.DryRun = false
	if _, err := svc.UpdatePullRequest(ctx, req); err != nil {
		t.Fatal(err)
	}
	if forge.pr.Title != "Public" || forge.pr.Body != "Public body" || forge.pr.State != "open" {
		t.Fatalf("pr = %+v", forge.pr)
	}

	// Nothing left to change: no second call to GitHub.
	if res, err = svc.UpdatePullRequest(ctx, req); err != nil || res.Changed || forge.updates != 1 {
		t.Fatalf("res=%+v err=%v updates=%d", res, err, forge.updates)
	}

	audits := prAudits(t, store, domain.AuditEventForgePRUpdated)
	if len(audits) != 3 {
		t.Fatalf("audits = %d, want 3", len(audits))
	}
	if audits[0]["dry_run"] != true || audits[1]["dry_run"] != false {
		t.Fatalf("dry_run not audited: %v", audits)
	}
	oldText, _ := audits[1]["old"].(map[string]any)
	newText, _ := audits[1]["new"].(map[string]any)
	if oldText["body"] != internalNote || newText["body"] != "Public body" {
		t.Fatalf("audit = %v", audits[1])
	}
}

func TestUpdatePullRequest_ForgeFailureIsAudited(t *testing.T) {
	store, svc, forge := newPRFixture(t, `{"combine_branch":"feat/x"}`)
	openPR(t, store, svc)
	setPRFields(t, store, map[string]string{"pr_title": "Public"})
	forge.failUpdate = errors.New("boom")
	_, err := svc.UpdatePullRequest(context.Background(), UpdatePullRequestRequest{WorkItemID: "wi_pr", ActorAgentID: "lead"})
	if !errors.Is(err, domain.ErrHookFailed) {
		t.Fatalf("err = %v, want ErrHookFailed", err)
	}
	if a := prAudits(t, store, domain.AuditEventForgePRUpdated); len(a) != 1 || a[0]["error"] != "boom" {
		t.Fatalf("audits = %v", a)
	}
}

func TestClosePullRequest(t *testing.T) {
	ctx := context.Background()
	store, svc, forge := newPRFixture(t, `{"combine_branch":"feat/x"}`)
	openPR(t, store, svc)
	req := ClosePullRequestRequest{WorkItemID: "wi_pr", ActorAgentID: "lead", Comment: " "}
	if _, err := svc.ClosePullRequest(ctx, req); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("blank comment: err = %v, want ErrValidation", err)
	}
	req.Comment = "Superseded"
	res, err := svc.ClosePullRequest(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if res.State != "closed" || forge.pr.State != "closed" || len(forge.comments) != 1 || forge.comments[0] != "Superseded" {
		t.Fatalf("res=%+v pr=%+v comments=%v", res, forge.pr, forge.comments)
	}
	item, _ := store.GetWorkItem(ctx, "wi_pr")
	if stringField(item.Fields, "github_pr_state") != "closed" || item.CurrentStepID != "stp_df_github_pr_open" {
		t.Fatalf("item step=%s fields=%s", item.CurrentStepID, item.Fields)
	}
	a := prAudits(t, store, domain.AuditEventForgePRClosed)
	if len(a) != 1 || a[0]["old_state"] != "open" || a[0]["new_state"] != "closed" || a[0]["comment"] != "Superseded" {
		t.Fatalf("audits = %v", a)
	}
}

// TestPullRequest_Refusals checks that neither call touches a PR that is
// merged, closed or not linked to the item.
func TestPullRequest_Refusals(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		fields string
		setup  func(*testing.T, domain.Store, *Service, *fakePRForge)
		want   error
		msg    string
	}{
		"merged": {`{"combine_branch":"feat/x"}`, func(t *testing.T, st domain.Store, s *Service, f *fakePRForge) {
			openPR(t, st, s)
			f.pr.State, f.pr.Merged = "closed", true
		}, domain.ErrInvalidState, "already merged"},
		"closed": {`{"combine_branch":"feat/x"}`, func(t *testing.T, st domain.Store, s *Service, f *fakePRForge) {
			openPR(t, st, s)
			f.pr.State = "closed"
		}, domain.ErrInvalidState, "not open"},
		"only named in fields": {`{"github_repo":"org/app","github_pr_number":5}`, func(_ *testing.T, _ domain.Store, _ *Service, f *fakePRForge) {
			f.pr = domain.ForgePullRequest{Number: 5, State: "open"}
		}, domain.ErrNotFound, "no linked"},
	} {
		t.Run(name, func(t *testing.T) {
			store, svc, forge := newPRFixture(t, tc.fields)
			tc.setup(t, store, svc, forge)
			_, updErr := svc.UpdatePullRequest(ctx, UpdatePullRequestRequest{WorkItemID: "wi_pr", ActorAgentID: "lead"})
			_, closeErr := svc.ClosePullRequest(ctx, ClosePullRequestRequest{WorkItemID: "wi_pr", ActorAgentID: "lead", Comment: "x"})
			for _, err := range []error{updErr, closeErr} {
				if !errors.Is(err, tc.want) || !strings.Contains(err.Error(), tc.msg) {
					t.Errorf("err = %v, want %v (%q)", err, tc.want, tc.msg)
				}
			}
			if forge.updates != 0 || len(forge.comments) != 0 {
				t.Errorf("pull request touched: updates=%d comments=%v", forge.updates, forge.comments)
			}
		})
	}
}

type fakeRoles struct {
	domain.IdentityProvider
	roles map[string]string
}

func (f fakeRoles) GetAgentRoles(_ context.Context, agentID string) ([]domain.IdentityRole, error) {
	return []domain.IdentityRole{{ID: f.roles[agentID]}}, nil
}

// TestPullRequest_RequiresPublishRole checks that editing a PR needs the same
// approver role as publishing it.
func TestPullRequest_RequiresPublishRole(t *testing.T) {
	svc := New(nil, fakeRoles{roles: map[string]string{"lead": "publisher", "dev": "developer"}}, evaluators.New())
	tmpl := builtinDualForgeSDLCTemplate()
	if err := svc.checkPublishRole(context.Background(), tmpl, "dev"); err != nil {
		t.Fatalf("no role configured: %v", err)
	}
	for i := range tmpl.Steps {
		if tmpl.Steps[i].Approval != nil {
			tmpl.Steps[i].Approval.ApproverRoleID = "publisher"
		}
	}
	if err := svc.checkPublishRole(context.Background(), tmpl, "lead"); err != nil {
		t.Fatalf("lead: %v", err)
	}
	if err := svc.checkPublishRole(context.Background(), tmpl, "dev"); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Fatalf("dev: err = %v, want ErrPermissionDenied", err)
	}
}
