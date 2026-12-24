// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

var (
	sha1Approved = strings.Repeat("a", 40)
	sha2Pushed   = strings.Repeat("b", 40)
	sha3Pushed   = strings.Repeat("c", 40)
)

// commitForge is a fakePRForge that also lists commits and records merges. Its
// Combine half counts publishes, which re-approval must never cause.
type commitForge struct {
	*fakePRForge
	getErr, listErr, mergeErr error
	commits                   []domain.ForgeCommit
	merged                    []string // SHAs passed to MergePullRequest
	opened                    int
}

func (f *commitForge) GetPullRequest(ctx context.Context, repo string, n int64) (*domain.ForgePullRequest, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	return f.fakePRForge.GetPullRequest(ctx, repo, n)
}

func (f *commitForge) CreatePullRequest(ctx context.Context, in domain.CreatePullRequestInput) (*domain.ForgePullRequest, error) {
	f.opened++
	pr, err := f.fakePRForge.CreatePullRequest(ctx, in)
	if err == nil {
		f.pr.HeadSHA, pr.HeadSHA = sha1Approved, sha1Approved
	}
	return pr, err
}

func (f *commitForge) MergePullRequest(_ context.Context, in domain.MergePullRequestInput) (*domain.MergePullRequestResult, error) {
	f.merged = append(f.merged, in.SHA)
	if f.mergeErr != nil {
		return nil, f.mergeErr
	}
	return &domain.MergePullRequestResult{SHA: "m3rg3d", Merged: true}, nil
}

func (f *commitForge) ListCommitsBetween(_ context.Context, _, base, head string, limit int) ([]domain.ForgeCommit, int, error) {
	if f.listErr != nil {
		return nil, 0, f.listErr
	}
	if base != sha1Approved || head != f.pr.HeadSHA {
		return nil, 0, fmt.Errorf("unexpected range %s...%s", base, head)
	}
	return f.commits[:min(limit, len(f.commits))], len(f.commits), nil
}

type countingPublisher struct {
	domain.GitForge
	calls int
}

func (p *countingPublisher) Name() string { return "combine" }

func (p *countingPublisher) PublishBranch(_ context.Context, in domain.PublishBranchInput) (*domain.PublishBranchResult, error) {
	p.calls++
	return &domain.PublishBranchResult{Branch: in.Branch, UpstreamBranch: in.UpstreamBranch, Commit: strings.ToUpper(sha1Approved)}, nil
}

type commitFixture struct {
	store domain.Store
	svc   *Service
	forge *commitForge
	pub   *countingPublisher
}

// newCommitFixture takes an item through the publish gate, which approves
// sha1Approved.
func newCommitFixture(t *testing.T) *commitFixture {
	t.Helper()
	store, svc, fake := newPRFixture(t, `{"combine_branch":"feat/x","combine_repo":"app","requester":"asker"}`)
	f := &commitFixture{store: store, svc: svc, forge: &commitForge{fakePRForge: fake}, pub: &countingPublisher{}}
	reg := domain.NewForgeRegistry()
	reg.Register(f.forge)
	reg.Register(f.pub)
	svc.WithForges(reg)
	w := f.item(t)
	w.CurrentStepID = "stp_df_publish_gate"
	if err := store.UpdateWorkItem(context.Background(), w); err != nil {
		t.Fatal(err)
	}
	w, err := svc.ApproveItem(context.Background(), ApproveRequest{WorkItemID: "wi_pr", AgentID: "lead"})
	if err != nil {
		t.Fatal(err)
	}
	if w.ApprovedCommit != sha1Approved || w.CurrentStepID != "stp_df_github_pr_open" {
		t.Fatalf("after the gate: approved=%q step=%s", w.ApprovedCommit, w.CurrentStepID)
	}
	return f
}

func (f *commitFixture) item(t *testing.T) *domain.WorkItem {
	t.Helper()
	w, err := f.store.GetWorkItem(context.Background(), "wi_pr")
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func (f *commitFixture) merge() error {
	_, err := f.svc.TransitionItem(context.Background(), TransitionRequest{WorkItemID: "wi_pr", TransitionID: "trn_df_merge"})
	return err
}

func (f *commitFixture) reapprove(commit string, callers ...string) error {
	_, err := f.svc.ApproveCommit(context.Background(), ApproveCommitRequest{WorkItemID: "wi_pr", Commit: commit, CallerIDs: callers})
	return err
}

func (f *commitFixture) assertRefused(t *testing.T, err error, want ...string) {
	t.Helper()
	if !errors.Is(err, domain.ErrHookFailed) {
		t.Fatalf("err = %v, want ErrHookFailed", err)
	}
	for _, s := range want {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("error lacks %q:\n%s", s, err)
		}
	}
	if len(f.forge.merged) != 0 {
		t.Errorf("merge attempted: %v", f.forge.merged)
	}
	w := f.item(t)
	if w.CurrentStepID != "stp_df_github_pr_open" || stringField(w.Fields, "last_hook_error") == "" {
		t.Errorf("step = %s, fields = %s", w.CurrentStepID, w.Fields)
	}
}

func TestMergeApprovedCommit(t *testing.T) {
	f := newCommitFixture(t)
	// The stored head is only informational.
	setPRFields(t, f.store, map[string]string{"github_pr_head_sha": sha3Pushed})
	if err := f.merge(); err != nil {
		t.Fatal(err)
	}
	if len(f.forge.merged) != 1 || f.forge.merged[0] != sha1Approved {
		t.Fatalf("merged = %v, want the approved commit", f.forge.merged)
	}
	if w := f.item(t); w.CurrentStepID != "stp_df_done" {
		t.Fatalf("step = %s", w.CurrentStepID)
	}
}

func TestMergeRefusesUnapprovedCommit(t *testing.T) {
	f := newCommitFixture(t)
	f.forge.pr.HeadSHA = sha2Pushed
	for i := range 12 {
		f.forge.commits = append(f.forge.commits, domain.ForgeCommit{SHA: fmt.Sprintf("%040d", i), Subject: fmt.Sprintf("Fix \x1b %d", i)})
	}
	// Writing the fields, even as the live head, approves nothing.
	setPRFields(t, f.store, map[string]string{"github_pr_head_sha": sha2Pushed, "published_commit": sha2Pushed, "approved_commit": sha2Pushed})
	err := f.merge()
	f.assertRefused(t, err, "Approved commit: "+sha1Approved, "New head: "+sha2Pushed,
		"  0000000 Fix 0\n", "Fix 9\n", "and 2 more", "flow approve wi_pr --commit "+sha2Pushed)
	if !errors.Is(err, domain.ErrCommitNotApproved) || strings.Contains(err.Error(), "Fix 10") {
		t.Errorf("err = %v", err)
	}

	f.forge.listErr = domain.ErrInvalidState
	f.assertRefused(t, f.merge(), "could not be listed", "flow approve wi_pr --commit "+sha2Pushed)
}

func TestMergeRefusesWithoutApprovedCommit(t *testing.T) {
	f := newCommitFixture(t)
	none := ""
	if _, err := f.store.PatchWorkItem(context.Background(), "wi_pr", &domain.WorkItemPatch{ApprovedCommit: &none}); err != nil {
		t.Fatal(err)
	}
	f.assertRefused(t, f.merge(), "none recorded", "flow approve wi_pr --commit "+sha1Approved)
}

func TestMergeRefusesWhenHeadUnknown(t *testing.T) {
	f := newCommitFixture(t)
	f.forge.getErr = errors.New("github down")
	f.assertRefused(t, f.merge(), "could not read its current head", "github down")
	f.forge.getErr, f.forge.pr.HeadSHA = nil, ""
	f.assertRefused(t, f.merge(), "did not report its current head")
}

func TestMergeAlreadyMerged(t *testing.T) {
	f := newCommitFixture(t)
	f.forge.pr.Merged, f.forge.pr.HeadSHA = true, sha2Pushed
	err := f.merge()
	f.assertRefused(t, err, "already merged", "flow items sync wi_pr")
	if strings.Contains(err.Error(), "--commit") {
		t.Errorf("suggests approving a merged pull request: %v", err)
	}
}

// TestUnapprovedPRMergedOnGitHubStillCloses: the merge has already happened, so
// approval no longer matters.
func TestUnapprovedPRMergedOnGitHubStillCloses(t *testing.T) {
	ctx := context.Background()
	f := newCommitFixture(t)
	inst, err := f.store.GetInstance(ctx, "ins_pr")
	if err != nil {
		t.Fatal(err)
	}
	inst.IntegrationConfigs[0].Config = json.RawMessage(`{"repo":"org/app","auto_close_on_pr_merge":true}`)
	if err := f.store.UpdateInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}
	f.forge.pr.Merged, f.forge.pr.State, f.forge.pr.HeadSHA = true, "closed", sha2Pushed
	w, closed, err := f.svc.SyncGitHubPullRequest(ctx, "wi_pr", "system:github-sync")
	if err != nil || !closed || w.CurrentStepID != "stp_df_done" {
		t.Fatalf("closed=%v err=%v item=%+v", closed, err, w)
	}
}

func TestMergeHeadChangedDuringMergeThenSync(t *testing.T) {
	ctx := context.Background()
	f := newCommitFixture(t)
	f.forge.mergeErr = fmt.Errorf("%w: 409", domain.ErrPullRequestChanged)
	err := f.merge()
	if !errors.Is(err, domain.ErrPullRequestChanged) || !strings.Contains(err.Error(), "changed during the merge") || !strings.Contains(err.Error(), "flow items sync wi_pr") {
		t.Fatalf("err = %v", err)
	}

	f.forge.getErr = errors.New("down")
	if _, _, err := f.svc.SyncGitHubPullRequest(ctx, "wi_pr", "x"); err == nil {
		t.Fatal("sync should fail")
	}
	if mergeHookError(f.item(t)) == "" {
		t.Fatal("failed sync cleared the error")
	}
	f.forge.getErr = nil
	w, _, err := f.svc.SyncGitHubPullRequest(ctx, "wi_pr", "x")
	if err != nil || stringField(w.Fields, "last_hook_error") != "" || w.ApprovedCommit != sha1Approved {
		t.Fatalf("after sync: %+v err=%v", w, err)
	}

	setPRFields(t, f.store, map[string]string{"last_hook_error": "close issue org/app#1: boom"})
	if w, _, err = f.svc.SyncGitHubPullRequest(ctx, "wi_pr", "x"); err != nil || stringField(w.Fields, "last_hook_error") == "" {
		t.Fatalf("sync cleared an unrelated error: %+v err=%v", w, err)
	}
}

func TestApproveCommitThenMerge(t *testing.T) {
	f := newCommitFixture(t)
	f.forge.pr.HeadSHA = sha2Pushed
	f.assertRefused(t, f.merge())
	published, opened := f.pub.calls, f.forge.opened

	// Stale: the approver looked at an older head.
	f.forge.pr.HeadSHA = sha3Pushed
	if err := f.reapprove(sha2Pushed, "lead"); !errors.Is(err, domain.ErrInvalidState) || !strings.Contains(err.Error(), sha3Pushed) {
		t.Fatalf("stale commit: err = %v", err)
	}
	if got := f.item(t).ApprovedCommit; got != sha1Approved {
		t.Fatalf("approved = %s after a refusal", got)
	}

	if err := f.reapprove(strings.ToUpper(sha3Pushed), "lead"); err != nil {
		t.Fatal(err)
	}
	w := f.item(t)
	if w.ApprovedCommit != sha3Pushed || stringField(w.Fields, "github_pr_head_sha") != sha3Pushed ||
		w.CurrentStepID != "stp_df_github_pr_open" || stringField(w.Fields, "last_hook_error") != "" {
		t.Fatalf("item = %+v fields=%s", w, w.Fields)
	}
	if f.pub.calls != published || f.forge.opened != opened || f.forge.updates != 0 || len(f.forge.comments) != 0 {
		t.Fatalf("re-approval wrote to a forge: publishes=%d opened=%d", f.pub.calls, f.forge.opened)
	}
	a := prAudits(t, f.store, domain.AuditEventForgeCommitApproved)
	if len(a) != 1 || a[0]["old_commit"] != sha1Approved || a[0]["new_commit"] != sha3Pushed || a[0]["actor"] != "lead" {
		t.Fatalf("audits = %v", a)
	}
	if err := f.merge(); err != nil {
		t.Fatal(err)
	}
	if f.forge.merged[0] != sha3Pushed {
		t.Fatalf("merged = %v", f.forge.merged)
	}
}

// gateStore changes the approval config of every template it returns.
type gateStore struct {
	domain.Store
	change func(*domain.ApprovalConfig)
}

func (s gateStore) GetTemplate(ctx context.Context, id string) (*domain.WorkflowTemplate, error) {
	tmpl, err := s.Store.GetTemplate(ctx, id)
	if err != nil {
		return nil, err
	}
	for _, st := range tmpl.Steps {
		if st.Approval != nil {
			s.change(st.Approval)
		}
	}
	return tmpl, nil
}

func TestApproveCommitRefusals(t *testing.T) {
	ctx := context.Background()
	setRuntime := func(cfg string) func(*testing.T, *commitFixture) {
		return func(t *testing.T, f *commitFixture) {
			inst, err := f.store.GetInstance(ctx, "ins_pr")
			if err != nil {
				t.Fatal(err)
			}
			inst.IntegrationConfigs = append(inst.IntegrationConfigs, domain.IntegrationConfig{
				ID: "ic_rt", InstanceID: "ins_pr", AdapterType: RuntimeAdapterType, Config: json.RawMessage(cfg)})
			if err := f.store.UpdateInstance(ctx, inst); err != nil {
				t.Fatal(err)
			}
		}
	}
	worker := setRuntime(`{"worker_identity":"flow-dev"}`)
	cases := map[string]struct {
		setup  func(*testing.T, *commitFixture)
		commit string
		agent  string
		caller []string
		want   error
	}{
		"worker":                {worker, sha2Pushed, "", []string{"flow-dev"}, domain.ErrPermissionDenied},
		"worker posing as lead": {worker, sha2Pushed, "lead", []string{"flow-dev"}, domain.ErrPermissionDenied},
		"local worker":          {nil, sha2Pushed, "", []string{domain.LocalWorkerPrincipalPrefix + "wi-pr"}, domain.ErrPermissionDenied},
		"seeded local worker": {func(t *testing.T, f *commitFixture) {
			setRuntime(`{}`)(t, f)
			f.svc.WithWorkers(&fakeLauncher{}, WorkerDefaults{AgentProviders: &AgentProviderConfig{APIImage: "native", SeededWorkers: []string{"helper-bot"}}})
		}, sha2Pushed, "", []string{"helper-bot"}, domain.ErrPermissionDenied},
		"worker identity unknown": {setRuntime(`{}`), sha2Pushed, "", []string{"lead"}, domain.ErrPermissionDenied},
		"unauthenticated":         {nil, sha2Pushed, "lead", nil, domain.ErrPermissionDenied},
		"assigned agent": {func(t *testing.T, f *commitFixture) {
			w := f.item(t)
			w.AssignedAgentID = "dev"
			if err := f.store.UpdateWorkItem(ctx, w); err != nil {
				t.Fatal(err)
			}
		}, sha2Pushed, "", []string{"dev"}, domain.ErrPermissionDenied},
		"without the gate's role": {func(_ *testing.T, f *commitFixture) {
			f.svc.store = gateStore{f.store, func(a *domain.ApprovalConfig) { a.ApproverRoleID = "publisher" }}
			f.svc.identity = fakeRoles{roles: map[string]string{"lead": "publisher"}}
		}, sha2Pushed, "lead", []string{"dev"}, domain.ErrPermissionDenied},
		"requester of a gate without self-approval": {func(_ *testing.T, f *commitFixture) {
			f.svc.store = gateStore{f.store, func(a *domain.ApprovalConfig) { a.NoSelfApproval = true }}
		}, sha2Pushed, "", []string{"asker"}, domain.ErrPermissionDenied},
		"short commit": {nil, sha2Pushed[:7], "", []string{"lead"}, domain.ErrValidation},
		"no commit":    {nil, "", "", []string{"lead"}, domain.ErrValidation},
		"closed pull request": {func(_ *testing.T, f *commitFixture) { f.forge.pr.State = "closed" },
			sha2Pushed, "", []string{"lead"}, domain.ErrInvalidState},
		"at the publish gate": {func(t *testing.T, f *commitFixture) {
			w := f.item(t)
			w.CurrentStepID = "stp_df_publish_gate"
			if err := f.store.UpdateWorkItem(ctx, w); err != nil {
				t.Fatal(err)
			}
		}, sha2Pushed, "", []string{"lead"}, domain.ErrInvalidState},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newCommitFixture(t)
			f.forge.pr.HeadSHA = sha2Pushed
			if tc.setup != nil {
				tc.setup(t, f)
			}
			_, err := f.svc.ApproveCommit(ctx, ApproveCommitRequest{WorkItemID: "wi_pr", Commit: tc.commit, AgentID: tc.agent, CallerIDs: tc.caller})
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if got := f.item(t).ApprovedCommit; got != sha1Approved {
				t.Fatalf("approved = %s", got)
			}
			if a := auditTypes(t, f.store, "ins_pr")[domain.AuditEventForgeCommitApproved]; a != 0 {
				t.Fatal("refusal audited as an approval")
			}
		})
	}
}
