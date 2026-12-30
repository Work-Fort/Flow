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
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
)

// closeTransitions maps each step an item can be closed from to its transition.
var closeTransitions = map[string]string{
	"stp_df_triage":         "trn_df_triage_close",
	"stp_df_in_progress":    "trn_df_progress_close",
	"stp_df_local_review":   "trn_df_review_close",
	"stp_df_publish_gate":   "trn_df_gate_close",
	"stp_df_github_pr_open": "trn_df_pr_close",
}

// newCloseFixture has an item at step, assigned to "dev" and linked to an open
// issue. Its forges panic on any issue call.
func newCloseFixture(t *testing.T, step string) *commitFixture {
	t.Helper()
	store, svc, fake := newPRFixture(t, `{"combine_branch":"feat/x","combine_repo":"app","github_issue_number":3,"github_issues":[4]}`)
	f := &commitFixture{store: store, svc: svc, forge: &commitForge{fakePRForge: fake}, pub: &countingPublisher{}}
	reg := domain.NewForgeRegistry()
	reg.Register(f.forge)
	reg.Register(f.pub)
	svc.WithForges(reg)
	f.moveTo(t, step)
	return f
}

func (f *commitFixture) moveTo(t *testing.T, step string) {
	t.Helper()
	w := f.item(t)
	w.CurrentStepID, w.AssignedAgentID = step, "dev"
	if err := f.store.UpdateWorkItem(context.Background(), w); err != nil {
		t.Fatal(err)
	}
}

func (f *commitFixture) link(t *testing.T, externalID string) {
	t.Helper()
	if err := f.store.UpsertExternalLink(context.Background(), &domain.ExternalLink{
		WorkItemID: "wi_pr", ServiceType: "pull_request", Adapter: "github", ExternalID: externalID,
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *commitFixture) close(t *testing.T, req TransitionRequest) error {
	t.Helper()
	req.WorkItemID, req.TransitionID = "wi_pr", closeTransitions[f.item(t).CurrentStepID]
	_, err := f.svc.TransitionItem(context.Background(), req)
	return err
}

// assertAt checks the item's step and that nothing was written to a forge.
func (f *commitFixture) assertAt(t *testing.T, step string) {
	t.Helper()
	if got := f.item(t).CurrentStepID; got != step {
		t.Errorf("step = %s, want %s", got, step)
	}
	if f.pub.calls != 0 || f.forge.opened != 0 || f.forge.updates != 0 || len(f.forge.comments) != 0 || len(f.forge.merged) != 0 {
		t.Errorf("forge writes: publish=%d open=%d update=%d comments=%v merged=%v", f.pub.calls, f.forge.opened, f.forge.updates, f.forge.comments, f.forge.merged)
	}
}

func leadClose() TransitionRequest {
	return TransitionRequest{ActorAgentID: "lead", CallerIDs: []string{"lead", "usr-lead"}, Reason: "Superseded by wi_other"}
}

func TestClose_FromEachStep(t *testing.T) {
	for step, trID := range closeTransitions {
		t.Run(step, func(t *testing.T) {
			f := newCloseFixture(t, step)
			if err := f.close(t, leadClose()); err != nil {
				t.Fatal(err)
			}
			f.assertAt(t, "stp_df_done")
			hist, err := f.store.GetTransitionHistory(context.Background(), "wi_pr")
			if err != nil || len(hist) != 1 {
				t.Fatalf("history = %v, %v", hist, err)
			}
			if h := hist[0]; h.TransitionID != trID || h.FromStepID != step || h.Reason != "Superseded by wi_other" || h.TriggeredBy != "lead" {
				t.Errorf("history = %+v", h)
			}
		})
	}
}

func TestClose_TemplateTransitions(t *testing.T) {
	tmpl := builtinDualForgeSDLCTemplate()
	keys, marked := map[string]bool{}, map[string]string{}
	for _, tr := range tmpl.Transitions {
		if keys[tr.Key] {
			t.Errorf("duplicate key %q", tr.Key)
		}
		keys[tr.Key] = true
		if closesWithoutPublishing(tmpl, tr.ID) {
			marked[tr.FromStepID] = tr.ID
			if tr.ToStepID != "stp_df_done" || tr.Name != "Close Without Publishing" {
				t.Errorf("transition = %+v", tr)
			}
		}
	}
	if fmt.Sprint(marked) != fmt.Sprint(closeTransitions) {
		t.Errorf("marked = %v, want %v", marked, closeTransitions)
	}
}

func TestClose_Refusals(t *testing.T) {
	with := func(change func(*TransitionRequest)) TransitionRequest {
		req := leadClose()
		change(&req)
		return req
	}
	cases := []struct {
		name string
		req  TransitionRequest
		want error
	}{
		{"missing reason", with(func(r *TransitionRequest) { r.Reason = "" }), domain.ErrValidation},
		{"blank reason", with(func(r *TransitionRequest) { r.Reason = " \n\t" }), domain.ErrValidation},
		{"unauthenticated", with(func(r *TransitionRequest) { r.CallerIDs = nil }), domain.ErrPermissionDenied},
		{"assignee", with(func(r *TransitionRequest) { r.CallerIDs = []string{"dev"} }), domain.ErrPermissionDenied},
		{"assignee by subject", with(func(r *TransitionRequest) { r.CallerIDs = []string{"Some Name", "dev"} }), domain.ErrPermissionDenied},
		{"worker naming the lead", with(func(r *TransitionRequest) { r.CallerIDs = []string{"flow-worker"} }), domain.ErrPermissionDenied},
		{"local worker", with(func(r *TransitionRequest) { r.CallerIDs = []string{domain.LocalWorkerPrincipalPrefix + "wi_pr"} }), domain.ErrPermissionDenied},
	}
	for step := range closeTransitions {
		for _, tc := range cases {
			t.Run(step+"/"+tc.name, func(t *testing.T) {
				f := newCloseFixture(t, step)
				f.setRuntime(t, `{"worker_identity":"flow-worker"}`)
				if err := f.close(t, tc.req); !errors.Is(err, tc.want) {
					t.Fatalf("err = %v, want %v", err, tc.want)
				}
				f.assertAt(t, step)
			})
		}
	}
}

func (f *commitFixture) setRuntime(t *testing.T, cfg string) {
	t.Helper()
	ctx := context.Background()
	inst, err := f.store.GetInstance(ctx, "ins_pr")
	if err != nil {
		t.Fatal(err)
	}
	inst.IntegrationConfigs = append(inst.IntegrationConfigs, domain.IntegrationConfig{
		ID: "ic_pr_rt", InstanceID: "ins_pr", AdapterType: RuntimeAdapterType, Config: json.RawMessage(cfg)})
	if err := f.store.UpdateInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}
}

// TestClose_RequiresGateRole checks that the role goes by the authenticated
// caller, and is needed only where an item is published or about to be.
func TestClose_RequiresGateRole(t *testing.T) {
	for step := range closeTransitions {
		t.Run(step, func(t *testing.T) {
			f := newCloseFixture(t, step)
			f.svc = New(gateStore{f.store, func(a *domain.ApprovalConfig) { a.ApproverRoleID = "publisher" }},
				fakeRoles{roles: map[string]string{"lead": "publisher", "other": "developer"}}, evaluators.New()).WithForges(f.svc.forges)
			req := leadClose()
			req.CallerIDs = []string{"other"} // still names the lead as the actor
			err := f.close(t, req)
			if step == "stp_df_triage" || step == "stp_df_in_progress" || step == "stp_df_local_review" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, domain.ErrPermissionDenied) {
				t.Fatalf("err = %v, want ErrPermissionDenied", err)
			}
			f.assertAt(t, step)
			if err := f.close(t, leadClose()); err != nil {
				t.Fatalf("with the role: %v", err)
			}
			f.assertAt(t, "stp_df_done")
		})
	}
}

func TestClose_ChecksLivePullRequest(t *testing.T) {
	const step = "stp_df_github_pr_open"
	pr := func(state string, merged bool) func(*testing.T, *commitFixture) {
		return func(t *testing.T, f *commitFixture) {
			f.forge.pr = domain.ForgePullRequest{Number: 5, State: state, Merged: merged}
			f.link(t, "org/app#5")
			// The fields lag behind and must not matter.
			setPRFields(t, f.store, map[string]string{"github_pr_state": "closed"})
		}
	}
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, *commitFixture)
		want  error
		text  string
	}{
		{"open", pr("open", false), domain.ErrInvalidState, "flow items close-pr wi_pr"},
		{"merged", pr("closed", true), domain.ErrInvalidState, "flow items sync wi_pr"},
		{"closed", pr("closed", false), nil, ""},
		{"no state", pr("", false), domain.ErrInvalidState, "did not report"},
		{"absent", func(*testing.T, *commitFixture) {}, nil, ""},
		{"unreadable", func(t *testing.T, f *commitFixture) {
			pr("closed", false)(t, f)
			f.forge.getErr = errors.New("github is down")
		}, domain.ErrHookFailed, "github is down"},
		{"not found on GitHub", func(t *testing.T, f *commitFixture) { f.link(t, "org/app#99") }, domain.ErrHookFailed, "org/app#99"},
		{"GitHub not configured", func(t *testing.T, f *commitFixture) {
			pr("closed", false)(t, f)
			f.svc.WithForges(nil)
		}, domain.ErrRuntimeUnavailable, "not configured"},
		{"malformed link", func(t *testing.T, f *commitFixture) { f.link(t, "nonsense") }, domain.ErrInvalidState, "nonsense"},
		{"open, link not stored", func(t *testing.T, f *commitFixture) {
			f.forge.pr = domain.ForgePullRequest{Number: 5, State: "open"}
			if _, err := f.store.PatchWorkItem(context.Background(), "wi_pr", &domain.WorkItemPatch{
				FieldsPatch: map[string]json.RawMessage{"github_pr_number": json.RawMessage(`5`)}}); err != nil {
				t.Fatal(err)
			}
		}, domain.ErrInvalidState, "still open"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCloseFixture(t, step)
			tc.setup(t, f)
			err := f.close(t, leadClose())
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if tc.want == nil {
				f.assertAt(t, "stp_df_done")
				return
			}
			if !strings.Contains(err.Error(), tc.text) {
				t.Errorf("error %q does not mention %q", err, tc.text)
			}
			f.assertAt(t, step)
		})
	}
}

// TestClose_GateDecisionsUnchanged checks that approving and rejecting the
// publish gate never take its close transition, and that nothing else leaves
// the gate directly.
func TestClose_GateDecisionsUnchanged(t *testing.T) {
	ctx := context.Background()
	lastTransition := func(t *testing.T, f *commitFixture) string {
		t.Helper()
		hist, err := f.store.GetTransitionHistory(ctx, "wi_pr")
		if err != nil || len(hist) == 0 {
			t.Fatalf("history = %v, %v", hist, err)
		}
		return hist[len(hist)-1].TransitionID
	}
	t.Run("approve publishes", func(t *testing.T) {
		f := newCloseFixture(t, "stp_df_publish_gate")
		w, err := f.svc.ApproveItem(ctx, ApproveRequest{WorkItemID: "wi_pr", AgentID: "lead"})
		if err != nil {
			t.Fatal(err)
		}
		if w.CurrentStepID != "stp_df_github_pr_open" || f.pub.calls != 1 || f.forge.opened != 1 || lastTransition(t, f) != "trn_df_publish" {
			t.Errorf("step=%s publishes=%d opened=%d transition=%s", w.CurrentStepID, f.pub.calls, f.forge.opened, lastTransition(t, f))
		}
	})
	t.Run("reject reworks", func(t *testing.T) {
		f := newCloseFixture(t, "stp_df_publish_gate")
		if _, err := f.svc.RejectItem(ctx, RejectRequest{WorkItemID: "wi_pr", AgentID: "lead", Comment: "no"}); err != nil {
			t.Fatal(err)
		}
		f.assertAt(t, "stp_df_in_progress")
		if got := lastTransition(t, f); got != "trn_df_rework" {
			t.Errorf("transition = %s", got)
		}
	})
	for _, trID := range []string{"trn_df_publish", "trn_df_rework"} {
		t.Run(trID+" refused", func(t *testing.T) {
			f := newCloseFixture(t, "stp_df_publish_gate")
			req := leadClose()
			req.WorkItemID, req.TransitionID = "wi_pr", trID
			if _, err := f.svc.TransitionItem(ctx, req); !errors.Is(err, domain.ErrGateRequiresApproval) {
				t.Fatalf("err = %v, want ErrGateRequiresApproval", err)
			}
			f.assertAt(t, "stp_df_publish_gate")
		})
	}
}

// TestClose_PullRequestMergeUnchanged checks that a merged pull request closes
// an item from the same steps, by the same transition, as before.
func TestClose_PullRequestMergeUnchanged(t *testing.T) {
	tmpl := builtinDualForgeSDLCTemplate()
	for _, st := range tmpl.Steps {
		t.Run(st.ID, func(t *testing.T) {
			want, wantID := st.ID, ""
			if st.ID == "stp_df_github_pr_open" {
				want, wantID = "stp_df_done", "trn_df_merge_close"
			}
			if tr := findCloseTransition(tmpl, st.ID, ""); (tr == nil) != (wantID == "") || (tr != nil && tr.ID != wantID) {
				t.Errorf("close transition = %+v, want %q", tr, wantID)
			}
			for _, tr := range tmpl.Transitions {
				if got := findCloseTransition(tmpl, st.ID, tr.Key); got != nil && closesWithoutPublishing(tmpl, got.ID) {
					t.Errorf("close_transition_key %q picked %s", tr.Key, got.ID)
				}
			}

			ctx := context.Background()
			f := newCloseFixture(t, st.ID)
			inst, err := f.store.GetInstance(ctx, "ins_pr")
			if err != nil {
				t.Fatal(err)
			}
			inst.IntegrationConfigs[0].Config = json.RawMessage(`{"auto_close_on_pr_merge":true}`)
			if err := f.store.UpdateInstance(ctx, inst); err != nil {
				t.Fatal(err)
			}
			// Without a repo, the close_issue hook of merge_close has no issue to close.
			w, moved, err := f.svc.HandleGitHubPRState(ctx, "wi_pr", &domain.ForgePullRequest{Number: 5, State: "closed", Merged: true}, "system:test")
			if err != nil {
				t.Fatal(err)
			}
			if w.CurrentStepID != want || moved != (wantID != "") {
				t.Errorf("step = %s moved = %v, want %s", w.CurrentStepID, moved, want)
			}
		})
	}
}

// TestClose_MarkedTransitionNeverChosen covers templates where the marked
// transition is the only candidate.
func TestClose_MarkedTransitionNeverChosen(t *testing.T) {
	ctx := context.Background()
	f := newCloseFixture(t, "stp_df_triage")
	const id = "tpl_custom"
	if err := f.store.CreateTemplate(ctx, &domain.WorkflowTemplate{
		ID: id, Name: "custom", Version: 1,
		Steps: []domain.Step{
			{ID: "c_gate", TemplateID: id, Key: "gate", Name: "Gate", Type: domain.StepTypeGate,
				Approval: &domain.ApprovalConfig{Mode: domain.ApprovalModeAny, RequiredApprovers: 1, ApproverRoleID: "approver", RejectionStepID: "c_done"}},
			{ID: "c_done", TemplateID: id, Key: "done", Name: "Done", Type: domain.StepTypeTask, Position: 1},
		},
		Transitions:      []domain.Transition{{ID: "c_close", TemplateID: id, Key: "merge_close", Name: "Close", FromStepID: "c_gate", ToStepID: "c_done"}},
		IntegrationHooks: []domain.IntegrationHook{{ID: "c_hook", TemplateID: id, TransitionID: "c_close", Event: "on_transition", AdapterType: "flow", Action: actionCloseWithoutPublishing, Config: json.RawMessage(`{}`)}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_c", TemplateID: id, TemplateVersion: 1, TeamID: "t", Name: "c"}); err != nil {
		t.Fatal(err)
	}
	for _, wi := range []string{"wi_a", "wi_r", "wi_c"} {
		if err := f.store.CreateWorkItem(ctx, &domain.WorkItem{ID: wi, InstanceID: "ins_c", Title: wi, CurrentStepID: "c_gate"}); err != nil {
			t.Fatal(err)
		}
	}
	tmpl, err := f.store.GetTemplate(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if tr := findCloseTransition(tmpl, "c_gate", ""); tr != nil {
		t.Errorf("merge would close by %s", tr.ID)
	}
	if w, err := f.svc.ApproveItem(ctx, ApproveRequest{WorkItemID: "wi_a", AgentID: "lead"}); err != nil || w.CurrentStepID != "c_gate" {
		t.Errorf("approve: %+v, %v; want to stay at the gate", w, err)
	}
	if _, err := f.svc.RejectItem(ctx, RejectRequest{WorkItemID: "wi_r", AgentID: "lead"}); err != nil {
		t.Fatal(err)
	}
	if hist, err := f.store.GetTransitionHistory(ctx, "wi_r"); err != nil || len(hist) != 0 {
		t.Errorf("reject took the marked transition: %v, %v", hist, err)
	}

	// A gate that publishes nothing still needs its own role.
	svc := New(f.store, fakeRoles{roles: map[string]string{"lead": "approver"}}, evaluators.New())
	req := leadClose()
	req.WorkItemID, req.TransitionID, req.CallerIDs = "wi_c", "c_close", []string{"other"}
	if _, err := svc.TransitionItem(ctx, req); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Errorf("err = %v, want ErrPermissionDenied", err)
	}
	req.CallerIDs = []string{"lead"}
	if _, err := svc.TransitionItem(ctx, req); err != nil {
		t.Error(err)
	}
}

// TestClose_LocalRuntimeWithoutWorkerIdentity: with the local runtime, Flow
// tells the local user from the item's worker by the local worker names, so an
// instance without worker_identity does not refuse everyone. With another
// runtime it still does.
func TestClose_LocalRuntimeWithoutWorkerIdentity(t *testing.T) {
	user := TransitionRequest{ActorAgentID: "local-user", CallerIDs: []string{"local-user"}, Reason: "Not needed"}
	worker := TransitionRequest{CallerIDs: []string{domain.LocalWorkerPrincipal("wi_pr")}, Reason: "Not needed"}
	actorWorker := TransitionRequest{ActorAgentID: domain.LocalWorkerPrincipal("wi_pr"), CallerIDs: []string{"local-user"}, Reason: "Not needed"}
	assignee := TransitionRequest{CallerIDs: []string{"dev"}, Reason: "Not needed"}
	listed := TransitionRequest{CallerIDs: []string{"flow-worker"}, Reason: "Not needed"}
	seeded := TransitionRequest{CallerIDs: []string{"helper-bot"}, Reason: "Not needed"}
	actorSeeded := TransitionRequest{ActorAgentID: "Helper-Bot", CallerIDs: []string{"local-user"}, Reason: "Not needed"}
	cases := []struct {
		name, runtime string
		local         bool
		req           TransitionRequest
		want          error
	}{
		{"local user, local runtime", `{}`, true, user, nil},
		{"local user, local runtime, empty list", `{"worker_identity":[]}`, true, user, nil},
		{"local worker, local runtime", `{}`, true, worker, domain.ErrPermissionDenied},
		{"local worker named as actor", `{}`, true, actorWorker, domain.ErrPermissionDenied},
		{"assignee, local runtime", `{}`, true, assignee, domain.ErrPermissionDenied},
		{"listed worker, local runtime", `{"worker_identity":"flow-worker"}`, true, listed, domain.ErrPermissionDenied},
		{"seeded local worker, local runtime", `{}`, true, seeded, domain.ErrPermissionDenied},
		{"seeded local worker named as actor", `{}`, true, actorSeeded, domain.ErrPermissionDenied},
		{"seeded local worker, worker_identity set", `{"worker_identity":"flow-worker"}`, true, seeded, domain.ErrPermissionDenied},
		{"local user, other runtime", `{}`, false, user, domain.ErrPermissionDenied},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newCloseFixture(t, "stp_df_triage")
			f.setRuntime(t, tc.runtime)
			defaults := WorkerDefaults{}
			if tc.local {
				defaults.AgentProviders = &AgentProviderConfig{APIImage: "native", SeededWorkers: []string{"helper-bot"}}
			}
			f.svc.WithWorkers(&fakeLauncher{}, defaults)
			f.svc.workers.sync = true
			err := f.close(t, tc.req)
			if tc.want == nil {
				if err != nil {
					t.Fatal(err)
				}
				f.assertAt(t, "stp_df_done")
				return
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if !tc.local && !strings.Contains(err.Error(), "worker_identity") {
				t.Errorf("refusal does not name worker_identity: %v", err)
			}
			f.assertAt(t, "stp_df_triage")
		})
	}
}
