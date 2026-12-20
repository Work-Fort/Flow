// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func (f *workerFixture) reviewRework(req TransitionRequest) error {
	req.WorkItemID, req.TransitionID = "wi_wk", "trn_df_review_rework"
	_, err := f.svc.TransitionItem(context.Background(), req)
	return err
}

func leadReview(reason string) TransitionRequest {
	return TransitionRequest{ActorAgentID: "flow-lead", CallerIDs: []string{"flow-lead"}, Reason: reason}
}

func TestReviewRework_SendsBackAndNeedsNewCommits(t *testing.T) {
	ctx := context.Background()
	f := newSentBackFixture(t)
	f.passes(t) // hand in: the item is at local review
	if err := f.reviewRework(leadReview("tests are missing")); err != nil {
		t.Fatal(err)
	}
	w, _ := f.store.GetWorkItem(ctx, "wi_wk")
	if w.CurrentStepID != "stp_df_in_progress" {
		t.Fatalf("step = %s", w.CurrentStepID)
	}
	hist, _ := f.store.GetTransitionHistory(ctx, "wi_wk")
	if h := hist[len(hist)-1]; h.TransitionID != "trn_df_review_rework" || h.Reason != "tests are missing" {
		t.Errorf("history = %+v", h)
	}
	// A hand-in without a new commit is refused; a new one passes.
	f.refused(t, tipA)
	f.push(tipB)
	f.passes(t)
}

func TestReviewRework_Refusals(t *testing.T) {
	f := newSentBackFixture(t)
	f.passes(t)
	for name, req := range map[string]TransitionRequest{
		"no reason":    leadReview(" "),
		"own worker":   {ActorAgentID: "flow-dev", CallerIDs: []string{"flow-dev"}, Reason: "x"},
		"unauthed":     {ActorAgentID: "flow-lead", Reason: "x"},
		"names a lead": {ActorAgentID: "flow-lead", CallerIDs: []string{"flow-dev"}, Reason: "x"},
	} {
		err := f.reviewRework(req)
		want := domain.ErrPermissionDenied
		if name == "no reason" {
			want = domain.ErrValidation
		}
		if !errors.Is(err, want) {
			t.Errorf("%s: err = %v, want %v", name, err, want)
		}
		if w, _ := f.store.GetWorkItem(context.Background(), "wi_wk"); w.CurrentStepID != "stp_df_local_review" {
			t.Errorf("%s: item moved to %s", name, w.CurrentStepID)
		}
	}
	// The assigned agent is refused too.
	w, _ := f.store.GetWorkItem(context.Background(), "wi_wk")
	w.AssignedAgentID = "someone"
	if err := f.store.UpdateWorkItem(context.Background(), w); err != nil {
		t.Fatal(err)
	}
	if err := f.reviewRework(TransitionRequest{ActorAgentID: "someone", CallerIDs: []string{"someone"}, Reason: "x"}); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Errorf("assignee: err = %v", err)
	}
}

func TestReviewRework_RejectNamesTransition(t *testing.T) {
	f := newSentBackFixture(t)
	f.passes(t)
	_, err := f.svc.RejectItem(context.Background(), RejectRequest{WorkItemID: "wi_wk", AgentID: "reviewer", Comment: "no"})
	if !errors.Is(err, domain.ErrNotAtGateStep) || !strings.Contains(err.Error(), "trn_df_review_rework") {
		t.Fatalf("err = %v", err)
	}
}

// The reason is part of the worker's brief for both transitions.
func TestRework_BriefShowsReason(t *testing.T) {
	f := newSentBackFixture(t)
	f.passes(t)
	if err := f.reviewRework(leadReview("tests are missing")); err != nil {
		t.Fatal(err)
	}
	if got := f.briefReason(t); got != "tests are missing" {
		t.Errorf("brief reason after review rework = %q", got)
	}
	f.push(tipB)
	f.passes(t)
	if got := f.briefReason(t); got != "" {
		t.Errorf("brief reason after a later hand-in = %q, want none", got)
	}

	pr := newReworkFixture(t)
	if err := pr.rework(t, leadRework()); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{}
	pr.svc.addReworkReason(mustInst(t, pr), pr.item(t), env)
	if got := env[envReworkReason]; got != "CI failed: lint" {
		t.Errorf("brief reason after pr rework = %q", got)
	}
}

func (f *workerFixture) briefReason(t *testing.T) string {
	t.Helper()
	w, _ := f.store.GetWorkItem(context.Background(), "wi_wk")
	inst, _ := f.store.GetInstance(context.Background(), w.InstanceID)
	cfg, ok := runtimeConfig(inst)
	if !ok {
		t.Fatal("no runtime config")
	}
	return f.svc.workerSpec(cfg, inst, w, nil).Env[envReworkReason]
}

func TestPRRework_RecordCannotBeEdited(t *testing.T) {
	ctx := context.Background()
	f := newReworkFixture(t)
	if err := f.rework(t, leadRework()); err != nil {
		t.Fatal(err)
	}
	// Every way of writing fields leaves the record alone.
	for _, p := range []*domain.WorkItemPatch{
		{Fields: json.RawMessage(`{"pr_rework":false,"pr_rework_head":"` + sha3Pushed + `","combine_branch":"feat/x","combine_repo":"app"}`)},
		{FieldsPatch: map[string]json.RawMessage{"pr_rework": json.RawMessage(`null`), "pr_rework_head": json.RawMessage(`"` + sha3Pushed + `"`)}},
		{Fields: json.RawMessage(`{}`)},
	} {
		if _, err := f.store.PatchWorkItem(ctx, "wi_pr", p); err != nil {
			t.Fatal(err)
		}
		if rw, err := f.store.GetPRRework(ctx, "wi_pr"); err != nil || rw.Head != sha1Approved {
			t.Fatalf("record = %+v, %v", rw, err)
		}
	}
	// Someone pushed to the PR branch, and the worker's edit tried to make
	// that head the known one: the publish is still refused.
	f.toGate(t)
	f.forge.pr.HeadSHA = sha3Pushed
	if _, err := f.svc.ApproveItem(ctx, ApproveRequest{WorkItemID: "wi_pr", AgentID: "lead"}); err == nil || f.pub2.calls != 0 {
		t.Fatalf("err = %v, publishes = %d", err, f.pub2.calls)
	}
}

func TestPRRework_OutsidePush(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		holds    []string
		wantErr  string
		wantLase string
	}{
		{name: "the branch contains the new head", holds: []string{sha3Pushed}},
		{name: "the branch does not", wantErr: "does not contain"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReworkFixture(t)
			if err := f.rework(t, leadRework()); err != nil {
				t.Fatal(err)
			}
			f.toGate(t)
			f.forge.pr.HeadSHA = sha3Pushed
			f.pub2.holds = tc.holds
			w, err := f.svc.ApproveItem(ctx, ApproveRequest{WorkItemID: "wi_pr", AgentID: "lead"})
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || f.pub2.calls != 0 {
					t.Fatalf("err = %v, publishes = %d", err, f.pub2.calls)
				}
				f.assertAt(t, "stp_df_publish_gate")
				return
			}
			if err != nil || w.CurrentStepID != "stp_df_github_pr_open" {
				t.Fatalf("err = %v, item = %+v", err, w)
			}
			if len(f.pub2.leases) != 1 || f.pub2.leases[0] != "" {
				t.Errorf("leases = %q, want a normal push without one", f.pub2.leases)
			}
		})
	}
}

func TestPRRework_RebaseNeedsLease(t *testing.T) {
	ctx := context.Background()
	f := newReworkFixture(t)
	if err := f.rework(t, leadRework()); err != nil {
		t.Fatal(err)
	}
	f.toGate(t)
	f.pub2.holds = nil // rebased: the branch no longer contains the old head
	if _, err := f.svc.ApproveItem(ctx, ApproveRequest{WorkItemID: "wi_pr", AgentID: "lead"}); err != nil {
		t.Fatal(err)
	}
	if len(f.pub2.leases) != 1 || f.pub2.leases[0] != sha1Approved {
		t.Errorf("leases = %q", f.pub2.leases)
	}
}

func TestPRRework_MergedFromEveryStep(t *testing.T) {
	ctx := context.Background()
	for _, step := range []string{"stp_df_in_progress", "stp_df_local_review", "stp_df_publish_gate", "stp_df_triage"} {
		t.Run(step, func(t *testing.T) {
			f := newReworkFixture(t)
			inst := mustInst(t, f)
			inst.IntegrationConfigs[0].Config = json.RawMessage(`{"repo":"org/app","auto_close_on_pr_merge":true}`)
			if err := f.store.UpdateInstance(ctx, inst); err != nil {
				t.Fatal(err)
			}
			if err := f.rework(t, leadRework()); err != nil {
				t.Fatal(err)
			}
			w := f.item(t)
			w.CurrentStepID = step
			if err := f.store.UpdateWorkItem(ctx, w); err != nil {
				t.Fatal(err)
			}
			f.forge.pr.Merged, f.forge.pr.State, f.forge.pr.HeadSHA = true, "closed", sha1Approved
			w, closed, err := f.svc.SyncGitHubPullRequest(ctx, "wi_pr", "system:github-sync")
			if err != nil || !closed || w.CurrentStepID != "stp_df_done" {
				t.Fatalf("closed=%v err=%v item=%+v", closed, err, w)
			}
			if _, err := f.store.GetPRRework(ctx, "wi_pr"); !errors.Is(err, domain.ErrNotFound) {
				t.Errorf("rework record stays after the merge: %v", err)
			}
		})
	}
}

// failStore fails the calls it is told to.
type failStore struct {
	domain.Store
	patch, set, update bool
}

func (s *failStore) PatchWorkItem(ctx context.Context, id string, p *domain.WorkItemPatch) (*domain.WorkItem, error) {
	if s.patch {
		return nil, errors.New("patch failed")
	}
	return s.Store.PatchWorkItem(ctx, id, p)
}

func (s *failStore) SetPRRework(ctx context.Context, r *domain.PRRework) error {
	if s.set {
		return errors.New("set failed")
	}
	return s.Store.SetPRRework(ctx, r)
}

func (s *failStore) UpdateWorkItem(ctx context.Context, w *domain.WorkItem) error {
	if s.update {
		return errors.New("update failed")
	}
	return s.Store.UpdateWorkItem(ctx, w)
}

func TestPRRework_FailedResetNeverLeavesOldApproval(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		fail     failStore
		approved string // the approved commit left at github_pr_open
	}{
		{"patch fails: nothing changed", failStore{patch: true}, sha1Approved},
		{"record fails: approval already gone", failStore{set: true}, ""},
		{"move fails: approval gone, no record", failStore{update: true}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReworkFixture(t)
			fs := tc.fail
			fs.Store = f.svc.store
			f.svc.store = &fs
			if err := f.rework(t, leadRework()); err == nil {
				t.Fatal("rework succeeded")
			}
			w := f.item(t)
			if w.CurrentStepID != "stp_df_github_pr_open" || w.ApprovedCommit != tc.approved {
				t.Errorf("step = %s, approved = %q", w.CurrentStepID, w.ApprovedCommit)
			}
			if _, err := f.store.GetPRRework(ctx, "wi_pr"); !errors.Is(err, domain.ErrNotFound) {
				t.Errorf("a record is left: %v", err)
			}
			hist, _ := f.store.GetTransitionHistory(ctx, "wi_pr")
			for _, h := range hist {
				if h.TransitionID == "trn_df_pr_rework" {
					t.Errorf("history has the failed rework: %+v", h)
				}
			}
		})
	}
}
