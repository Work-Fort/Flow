// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// rePublisher is a Combine that publishes sha2Pushed, and is as strict as the
// real one: a lease must name the upstream head, and without a lease the
// upstream branch is only replaced by a branch that contains its head. It also
// knows which commits its branch holds.
type rePublisher struct {
	domain.GitForge
	calls  int
	leases []string
	commit string
	// upstream is the head of the branch on GitHub; holds are the commits the
	// Combine branch contains.
	upstream func() string
	holds    []string
	// err, when set, fails every publish; pushed counts those that succeeded.
	err    error
	pushed int
}

func (p *rePublisher) Name() string { return "combine" }

func (p *rePublisher) PublishBranch(_ context.Context, in domain.PublishBranchInput) (*domain.PublishBranchResult, error) {
	p.calls++
	p.leases = append(p.leases, in.ForceWithLease)
	if p.err != nil {
		return nil, p.err
	}
	head := p.upstream()
	if in.ForceWithLease != "" && in.ForceWithLease != head {
		return nil, fmt.Errorf("%w: stale lease: upstream branch is at %s, not the expected %s", domain.ErrInvalidState, head, in.ForceWithLease)
	}
	if in.ForceWithLease == "" && head != "" && head != p.commit && !slices.Contains(p.holds, head) {
		return nil, fmt.Errorf("%w: non-fast-forward: upstream branch is at %s", domain.ErrInvalidState, head)
	}
	p.pushed++
	return &domain.PublishBranchResult{Branch: in.Branch, UpstreamBranch: in.UpstreamBranch, Commit: p.commit}, nil
}

func (p *rePublisher) CompareBranch(_ context.Context, _, branch, _ string) (*domain.BranchComparison, error) {
	return &domain.BranchComparison{BranchExists: true, BaseExists: true, HasNewCommits: true, Tip: p.commit}, nil
}

func (p *rePublisher) BranchTip(context.Context, string, string) (string, error) {
	return p.commit, nil
}

func (p *rePublisher) BranchContains(_ context.Context, _, _, commit string) (bool, error) {
	return slices.Contains(p.holds, commit), nil
}

type reworkFixture struct {
	*commitFixture
	pub2 *rePublisher
}

// newReworkFixture has an item at github_pr_open with an open PR at
// sha1Approved, approved at the publish gate.
func newReworkFixture(t *testing.T) *reworkFixture {
	t.Helper()
	f := newCommitFixture(t)
	p := &rePublisher{commit: sha2Pushed, upstream: func() string { return f.forge.pr.HeadSHA }}
	reg := domain.NewForgeRegistry()
	reg.Register(f.forge)
	reg.Register(p)
	f.svc.WithForges(reg)
	return &reworkFixture{commitFixture: f, pub2: p}
}

func leadRework() TransitionRequest {
	return TransitionRequest{WorkItemID: "wi_pr", TransitionID: "trn_df_pr_rework", ActorAgentID: "lead", CallerIDs: []string{"lead"}, Reason: "CI failed: lint"}
}

func (f *reworkFixture) rework(t *testing.T, req TransitionRequest) error {
	t.Helper()
	_, err := f.svc.TransitionItem(context.Background(), req)
	return err
}

func (f *reworkFixture) assertAt(t *testing.T, step string) {
	t.Helper()
	if got := f.item(t).CurrentStepID; got != step {
		t.Errorf("step = %s, want %s", got, step)
	}
}

// toGate moves the reworked item to the publish gate, as a hand-in and the
// review would.
func (f *reworkFixture) toGate(t *testing.T) {
	t.Helper()
	w := f.item(t)
	w.CurrentStepID = "stp_df_publish_gate"
	if err := f.store.UpdateWorkItem(context.Background(), w); err != nil {
		t.Fatal(err)
	}
}

func TestPRRework_Template(t *testing.T) {
	tmpl := builtinDualForgeSDLCTemplate()
	want := map[string][2]string{
		"trn_df_pr_rework":      {"stp_df_github_pr_open", "stp_df_in_progress"},
		"trn_df_review_rework":  {"stp_df_local_review", "stp_df_in_progress"},
		"trn_df_requeue":        {"stp_df_in_progress", "stp_df_triage"},
		"trn_df_review_requeue": {"stp_df_local_review", "stp_df_triage"},
	}
	for _, tr := range tmpl.Transitions {
		if w, ok := want[tr.ID]; ok {
			if tr.FromStepID != w[0] || tr.ToStepID != w[1] {
				t.Errorf("%s: %s -> %s", tr.ID, tr.FromStepID, tr.ToStepID)
			}
			delete(want, tr.ID)
		}
	}
	if len(want) != 0 {
		t.Errorf("missing %v", want)
	}
	if !reworksOpenPR(tmpl, "trn_df_pr_rework") || reworksOpenPR(tmpl, "trn_df_rework") || closesWithoutPublishing(tmpl, "trn_df_pr_rework") {
		t.Error("only trn_df_pr_rework carries the rework mark")
	}
}

func TestPRRework_KeepsPRAndResetsApproval(t *testing.T) {
	f := newReworkFixture(t)
	if err := f.rework(t, leadRework()); err != nil {
		t.Fatal(err)
	}
	w := f.item(t)
	if w.CurrentStepID != "stp_df_in_progress" || w.ApprovedCommit != "" {
		t.Fatalf("step=%s approved=%q", w.CurrentStepID, w.ApprovedCommit)
	}
	if stringField(w.Fields, "combine_branch") != "feat/x" || stringField(w.Fields, "combine_repo") != "app" {
		t.Errorf("branch fields lost: %s", w.Fields)
	}
	if stringField(w.Fields, "github_pr_head_sha") != "" || stringField(w.Fields, "published_commit") != "" {
		t.Errorf("fields = %s", w.Fields)
	}
	if rw, err := f.store.GetPRRework(context.Background(), "wi_pr"); err != nil || rw.Reason != "CI failed: lint" || rw.Head != sha1Approved {
		t.Errorf("rework = %+v, %v", rw, err)
	}
	links, _ := f.store.ListExternalLinks(context.Background(), "wi_pr")
	found := false
	for _, l := range links {
		found = found || l.ServiceType == "pull_request"
	}
	if !found {
		t.Error("the PR link was removed")
	}
	hist, _ := f.store.GetTransitionHistory(context.Background(), "wi_pr")
	if h := hist[len(hist)-1]; h.TransitionID != "trn_df_pr_rework" || h.Reason != "CI failed: lint" {
		t.Errorf("history = %+v", h)
	}
}

func TestPRRework_Refusals(t *testing.T) {
	with := func(change func(*TransitionRequest)) TransitionRequest {
		r := leadRework()
		change(&r)
		return r
	}
	cases := []struct {
		name  string
		req   TransitionRequest
		setup func(f *reworkFixture)
		want  error
		text  string
	}{
		{"no reason", with(func(r *TransitionRequest) { r.Reason = "" }), nil, domain.ErrValidation, "reason"},
		{"unauthenticated", with(func(r *TransitionRequest) { r.CallerIDs = nil }), nil, domain.ErrPermissionDenied, ""},
		{"assignee", with(func(r *TransitionRequest) { r.CallerIDs = []string{"dev"} }), nil, domain.ErrPermissionDenied, ""},
		{"merged", leadRework(), func(f *reworkFixture) { f.forge.pr.Merged, f.forge.pr.State = true, "closed" }, domain.ErrInvalidState, "flow items sync wi_pr"},
		{"closed", leadRework(), func(f *reworkFixture) { f.forge.pr.State = "closed" }, domain.ErrInvalidState, "closed"},
		{"github down", leadRework(), func(f *reworkFixture) { f.forge.getErr = errors.New("down") }, domain.ErrHookFailed, "has not moved"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newReworkFixture(t)
			w := f.item(t)
			w.AssignedAgentID = "dev"
			if err := f.store.UpdateWorkItem(context.Background(), w); err != nil {
				t.Fatal(err)
			}
			if tc.setup != nil {
				tc.setup(f)
			}
			err := f.rework(t, tc.req)
			if !errors.Is(err, tc.want) || !strings.Contains(err.Error(), tc.text) {
				t.Fatalf("err = %v, want %v with %q", err, tc.want, tc.text)
			}
			f.assertAt(t, "stp_df_github_pr_open")
			if f.item(t).ApprovedCommit != sha1Approved {
				t.Error("a refusal cleared the approved commit")
			}
		})
	}
}

func TestPRRework_RepublishUpdatesSamePR(t *testing.T) {
	ctx := context.Background()
	f := newReworkFixture(t)
	if err := f.rework(t, leadRework()); err != nil {
		t.Fatal(err)
	}
	f.toGate(t)
	// The earlier approval does not count at the gate any more.
	w := f.item(t)
	tmpl, _ := f.store.GetTemplate(ctx, BuiltinDualForgeSDLCTemplateID)
	if a, r, err := f.svc.approvalCounts(ctx, tmpl, w, nil); err != nil || a != 0 || r != 0 {
		t.Fatalf("approvals after rework = %d/%d, %v", a, r, err)
	}
	opened := f.forge.opened
	w, err := f.svc.ApproveItem(ctx, ApproveRequest{WorkItemID: "wi_pr", AgentID: "lead"})
	if err != nil {
		t.Fatal(err)
	}
	if w.CurrentStepID != "stp_df_github_pr_open" || w.ApprovedCommit != sha2Pushed {
		t.Fatalf("step=%s approved=%q", w.CurrentStepID, w.ApprovedCommit)
	}
	if f.forge.opened != opened {
		t.Errorf("a second PR was opened")
	}
	if got := f.pub2.leases; len(got) != 1 || got[0] != sha1Approved {
		t.Errorf("lease = %v, want only the head Flow knew", got)
	}
	if _, err := f.store.GetPRRework(ctx, "wi_pr"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("the rework record stays after publishing: %v", err)
	}
	if stringField(w.Fields, "github_pr_head_sha") != sha2Pushed || int64Field(w.Fields, "github_pr_number") == 0 {
		t.Errorf("fields = %s", w.Fields)
	}
}

func TestPRRework_RefusesToReplaceUnknownCommits(t *testing.T) {
	ctx := context.Background()
	f := newReworkFixture(t)
	if err := f.rework(t, leadRework()); err != nil {
		t.Fatal(err)
	}
	f.toGate(t)
	f.forge.pr.HeadSHA = sha3Pushed // someone pushed to the PR branch
	_, err := f.svc.ApproveItem(ctx, ApproveRequest{WorkItemID: "wi_pr", AgentID: "lead"})
	if err == nil || !strings.Contains(err.Error(), "Flow does not know") && !strings.Contains(err.Error(), "does not know") {
		t.Fatalf("err = %v", err)
	}
	if f.pub2.calls != 0 {
		t.Error("the branch was published over unknown commits")
	}
	f.assertAt(t, "stp_df_publish_gate")

	// A PR closed meanwhile is not published to either.
	f.forge.pr.HeadSHA, f.forge.pr.State = sha1Approved, "closed"
	if _, err := f.svc.ApproveItem(ctx, ApproveRequest{WorkItemID: "wi_pr", AgentID: "lead"}); !errors.Is(err, domain.ErrHookFailed) || f.pub2.calls != 0 {
		t.Fatalf("err = %v, publishes = %d", err, f.pub2.calls)
	}
}

// GitHub can still report the old pull request head after the upstream branch
// moved. The refused lease is then followed by a normal push, which only
// succeeds when the Combine branch has what is upstream.
func TestPRRework_StalePRHead(t *testing.T) {
	cases := []struct {
		name     string
		upstream string
		holds    []string
		setup    func(f *reworkFixture)
		leases   []string
		want     string // part of the error; empty when publishing succeeds
	}{
		{name: "already at the branch tip", upstream: sha2Pushed, leases: []string{sha1Approved, ""}},
		{name: "at a commit the branch contains", upstream: sha3Pushed, holds: []string{sha3Pushed}, leases: []string{sha1Approved, ""}},
		{name: "at an unknown commit", upstream: sha3Pushed, leases: []string{sha1Approved, ""}, want: "non-fast-forward"},
		{
			name: "PR closed meanwhile", upstream: sha2Pushed, leases: []string{sha1Approved}, want: "was closed during the rework",
			setup: func(f *reworkFixture) {
				f.pub2.upstream = func() string { f.forge.pr.State = "closed"; return sha2Pushed }
			},
		},
		{
			name: "other failure is not retried", upstream: sha2Pushed, leases: []string{sha1Approved}, want: "combine down",
			setup: func(f *reworkFixture) { f.pub2.err = errors.New("combine down") },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newReworkFixture(t)
			if err := f.rework(t, leadRework()); err != nil {
				t.Fatal(err)
			}
			f.toGate(t)
			// The PR keeps reporting sha1Approved, the head Flow knew.
			f.pub2.upstream = func() string { return tc.upstream }
			f.pub2.holds = tc.holds
			if tc.setup != nil {
				tc.setup(f)
			}
			w, err := f.svc.ApproveItem(context.Background(), ApproveRequest{WorkItemID: "wi_pr", AgentID: "lead"})
			if !slices.Equal(f.pub2.leases, tc.leases) {
				t.Errorf("leases = %q, want %q", f.pub2.leases, tc.leases)
			}
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("err = %v, want it to contain %q", err, tc.want)
				}
				if f.pub2.pushed != 0 {
					t.Error("the branch was published")
				}
				f.assertAt(t, "stp_df_publish_gate")
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if w.CurrentStepID != "stp_df_github_pr_open" || w.ApprovedCommit != sha2Pushed || stringField(w.Fields, "github_pr_head_sha") != sha2Pushed {
				t.Errorf("step=%s approved=%q fields=%s", w.CurrentStepID, w.ApprovedCommit, w.Fields)
			}
		})
	}
}

func TestPRRework_OldApprovalCannotMergeNewCommit(t *testing.T) {
	f := newReworkFixture(t)
	if err := f.rework(t, leadRework()); err != nil {
		t.Fatal(err)
	}
	// Put the item back at the open PR without publishing, with the PR at
	// a new head: nothing approved it.
	w := f.item(t)
	w.CurrentStepID = "stp_df_github_pr_open"
	if err := f.store.UpdateWorkItem(context.Background(), w); err != nil {
		t.Fatal(err)
	}
	f.forge.pr.HeadSHA = sha2Pushed
	f.assertRefused(t, f.merge(), "none recorded", "flow approve wi_pr --commit "+sha2Pushed)
}

func TestPRRework_MergedDuringRework(t *testing.T) {
	ctx := context.Background()
	f := newReworkFixture(t)
	inst, _ := f.store.GetInstance(ctx, "ins_pr")
	inst.IntegrationConfigs[0].Config = json.RawMessage(`{"repo":"org/app","auto_close_on_pr_merge":true}`)
	if err := f.store.UpdateInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}
	if err := f.rework(t, leadRework()); err != nil {
		t.Fatal(err)
	}
	f.forge.pr.Merged, f.forge.pr.State, f.forge.pr.HeadSHA = true, "closed", sha1Approved
	w, closed, err := f.svc.SyncGitHubPullRequest(ctx, "wi_pr", "system:github-sync")
	if err != nil || !closed || w.CurrentStepID != "stp_df_done" {
		t.Fatalf("closed=%v err=%v item=%+v", closed, err, w)
	}
	hist, _ := f.store.GetTransitionHistory(ctx, "wi_pr")
	if h := hist[len(hist)-1]; h.FromStepID != "stp_df_in_progress" || h.ToStepID != "stp_df_done" {
		t.Errorf("history = %+v", h)
	}
}

func TestPRRework_ClosedDuringReworkStaysAndShows(t *testing.T) {
	ctx := context.Background()
	f := newReworkFixture(t)
	if err := f.rework(t, leadRework()); err != nil {
		t.Fatal(err)
	}
	f.forge.pr.State = "closed"
	w, closed, err := f.svc.SyncGitHubPullRequest(ctx, "wi_pr", "system:github-sync")
	if err != nil || closed || w.CurrentStepID != "stp_df_in_progress" || stringField(w.Fields, "github_pr_state") != "closed" {
		t.Fatalf("closed=%v err=%v item=%+v", closed, err, w)
	}
}

func TestPRRework_CINoticeNamesTransition(t *testing.T) {
	f := newReworkFixture(t)
	hint := f.svc.reworkHint(context.Background(), mustInst(t, f), []*domain.WorkItem{f.item(t)})
	if !strings.Contains(hint, "trn_df_pr_rework") || !strings.Contains(hint, "wi_pr") {
		t.Errorf("hint = %q", hint)
	}
	if err := f.rework(t, leadRework()); err != nil {
		t.Fatal(err)
	}
	if hint := f.svc.reworkHint(context.Background(), mustInst(t, f), []*domain.WorkItem{f.item(t)}); hint != "" {
		t.Errorf("hint after rework = %q", hint)
	}
}

func mustInst(t *testing.T, f *reworkFixture) *domain.WorkflowInstance {
	t.Helper()
	inst, err := f.store.GetInstance(context.Background(), "ins_pr")
	if err != nil {
		t.Fatal(err)
	}
	return inst
}

func TestRequeue_AndStartAgain(t *testing.T) {
	for _, tc := range []struct{ from, tr string }{
		{"stp_df_in_progress", "trn_df_requeue"},
		{"stp_df_local_review", "trn_df_review_requeue"},
	} {
		t.Run(tc.tr, func(t *testing.T) {
			f := newReworkFixture(t)
			w := f.item(t)
			w.CurrentStepID = tc.from
			if err := f.store.UpdateWorkItem(context.Background(), w); err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{tc.tr, "trn_df_start"} {
				if _, err := f.svc.TransitionItem(context.Background(), TransitionRequest{WorkItemID: "wi_pr", TransitionID: id, ActorAgentID: "lead", CallerIDs: []string{"lead"}}); err != nil {
					t.Fatalf("%s: %v", id, err)
				}
				if id == tc.tr {
					f.assertAt(t, "stp_df_triage")
					if stringField(f.item(t).Fields, "combine_branch") != "feat/x" {
						t.Error("the branch was lost")
					}
				}
			}
			f.assertAt(t, "stp_df_in_progress")
		})
	}
}

// While a rework is open, closing without publishing is held to the rule of
// trn_df_pr_close from every step: the publish role, and a closed PR.
func TestPRRework_CloseFromEveryStepChecksPR(t *testing.T) {
	ctx := context.Background()
	for _, step := range []string{"stp_df_local_review", "stp_df_publish_gate", "stp_df_triage"} {
		closeReq := TransitionRequest{WorkItemID: "wi_pr", TransitionID: closeTransitions[step], ActorAgentID: "lead", CallerIDs: []string{"lead"}, Reason: "obsolete"}
		cases := []struct {
			name  string
			setup func(f *reworkFixture)
			req   func(r *TransitionRequest)
			want  error
		}{
			{"open", nil, nil, domain.ErrInvalidState},
			{"unreadable", func(f *reworkFixture) { f.forge.getErr = errors.New("down") }, nil, domain.ErrHookFailed},
			{"no publish role", func(f *reworkFixture) { f.forge.pr.State = "closed" }, func(r *TransitionRequest) { r.CallerIDs = []string{"nobody"} }, domain.ErrPermissionDenied},
			{"closed", func(f *reworkFixture) { f.forge.pr.State = "closed" }, nil, nil},
		}
		for _, tc := range cases {
			t.Run(step+"/"+tc.name, func(t *testing.T) {
				f := newReworkFixture(t)
				if err := f.rework(t, leadRework()); err != nil {
					t.Fatal(err)
				}
				// Only now the publish role is required, and only "lead" has it.
				tmpl, err := f.store.GetTemplate(ctx, BuiltinDualForgeSDLCTemplateID)
				if err != nil {
					t.Fatal(err)
				}
				for i := range tmpl.Steps {
					if tmpl.Steps[i].Approval != nil {
						tmpl.Steps[i].Approval.ApproverRoleID = "publisher"
					}
				}
				if err := f.store.UpdateTemplate(ctx, tmpl); err != nil {
					t.Fatal(err)
				}
				f.svc.identity = fakeRoles{roles: map[string]string{"lead": "publisher"}}
				w := f.item(t)
				w.CurrentStepID = step
				if err := f.store.UpdateWorkItem(ctx, w); err != nil {
					t.Fatal(err)
				}
				if tc.setup != nil {
					tc.setup(f)
				}
				req := closeReq
				if tc.req != nil {
					tc.req(&req)
				}
				_, err = f.svc.TransitionItem(ctx, req)
				if tc.want != nil {
					if !errors.Is(err, tc.want) {
						t.Fatalf("err = %v, want %v", err, tc.want)
					}
					f.assertAt(t, step)
					if rw, _ := f.store.GetPRRework(ctx, "wi_pr"); rw == nil {
						t.Error("a refused close removed the rework record")
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				f.assertAt(t, "stp_df_done")
				if _, err := f.store.GetPRRework(ctx, "wi_pr"); !errors.Is(err, domain.ErrNotFound) {
					t.Errorf("rework record after close: %v", err)
				}
			})
		}
	}
}

// A merge reported for an item that is already done records nothing.
func TestPRRework_MergeOfDoneItemRecordsNothing(t *testing.T) {
	ctx := context.Background()
	f := newReworkFixture(t)
	inst, _ := f.store.GetInstance(ctx, "ins_pr")
	inst.IntegrationConfigs[0].Config = json.RawMessage(`{"repo":"org/app","auto_close_on_pr_merge":true}`)
	if err := f.store.UpdateInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}
	if err := f.rework(t, leadRework()); err != nil {
		t.Fatal(err)
	}
	w := f.item(t)
	w.CurrentStepID = "stp_df_done"
	if err := f.store.UpdateWorkItem(ctx, w); err != nil {
		t.Fatal(err)
	}
	before, _ := f.store.GetTransitionHistory(ctx, "wi_pr")
	f.forge.pr.Merged, f.forge.pr.State, f.forge.pr.HeadSHA = true, "closed", sha1Approved
	if _, closed, err := f.svc.SyncGitHubPullRequest(ctx, "wi_pr", "system:github-sync"); err != nil || closed {
		t.Fatalf("closed=%v err=%v", closed, err)
	}
	after, _ := f.store.GetTransitionHistory(ctx, "wi_pr")
	if len(after) != len(before) {
		t.Errorf("history grew from %d to %d", len(before), len(after))
	}
}
