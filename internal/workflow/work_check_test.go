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

const workCheckRuntime = `{"worker_identity":"flow-dev"}`

// newWorkCheckFixture returns an in-progress item with a running worker and
// exactly the given fields.
func newWorkCheckFixture(t *testing.T, runtimeCfg, fields string) *workerFixture {
	t.Helper()
	ctx := context.Background()
	f := newWorkerFixture(t, runtimeCfg, `{}`, false)
	f.transition(t, "trn_df_start")
	w, err := f.store.GetWorkItem(ctx, "wi_wk")
	if err != nil {
		t.Fatal(err)
	}
	w.Fields = json.RawMessage(fields)
	if err := f.store.UpdateWorkItem(ctx, w); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *workerFixture) handIn(req TransitionRequest) error {
	req.WorkItemID, req.TransitionID = "wi_wk", "trn_df_review"
	_, err := f.svc.TransitionItem(context.Background(), req)
	return err
}

// assertNotMoved checks that the item stayed put and kept its worker.
func (f *workerFixture) assertNotMoved(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	w, err := f.store.GetWorkItem(ctx, "wi_wk")
	if err != nil {
		t.Fatal(err)
	}
	if w.CurrentStepID != "stp_df_in_progress" {
		t.Errorf("step = %s, want stp_df_in_progress", w.CurrentStepID)
	}
	if len(f.launcher.teardowns) != 0 {
		t.Errorf("worker torn down: %v", f.launcher.teardowns)
	}
	if _, err := f.store.GetWorkerTeardown(ctx, "wi_wk"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("teardown queued (err=%v)", err)
	}
}

func TestWorkCheck_Refusals(t *testing.T) {
	full := domain.BranchComparison{BranchExists: true, BaseExists: true, HasNewCommits: true}
	cases := []struct {
		name, fields string
		res          domain.BranchComparison
		err          error
		wantErr      error
		wantText     []string
	}{
		{"branch not set", `{"branch":"feat/x"}`, full, nil, domain.ErrHandInRefused, []string{"combine_branch is not set", "flow items update wi_wk", "push", "try again"}},
		{"branch missing", `{"combine_branch":"feat/x"}`, domain.BranchComparison{BaseExists: true}, nil, domain.ErrHandInRefused, []string{`"feat/x" does not exist`, "git push origin HEAD:refs/heads/feat/x"}},
		{"base missing", `{"combine_branch":"feat/x"}`, domain.BranchComparison{BranchExists: true}, nil, domain.ErrHandInRefused, []string{`base branch "main"`, "base_branch"}},
		{"no commits", `{"combine_branch":"feat/x","base_branch":"master"}`, domain.BranchComparison{BranchExists: true, BaseExists: true}, nil, domain.ErrHandInRefused, []string{`no commits beyond "master"`, "Commit your work", "git push"}},
		{"repo missing", `{"combine_branch":"feat/x"}`, full, fmt.Errorf("%w: 404", domain.ErrNotFound), domain.ErrHandInRefused, []string{`"org/fallback" does not exist`, "combine_repo"}},
		{"combine down", `{"combine_branch":"feat/x"}`, full, fmt.Errorf("%w: refused", domain.ErrRuntimeUnavailable), domain.ErrHookFailed, []string{"could not check", "try again"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newWorkCheckFixture(t, workCheckRuntime, tc.fields)
			f.combine.res, f.combine.err = tc.res, tc.err
			err := f.handIn(TransitionRequest{ActorAgentID: "flow-dev"})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			for _, s := range tc.wantText {
				if !strings.Contains(err.Error(), s) {
					t.Errorf("error %q does not mention %q", err, s)
				}
			}
			f.assertNotMoved(t)

			// Fixing the cause lets the same request through.
			w, _ := f.store.GetWorkItem(context.Background(), "wi_wk")
			if stringField(w.Fields, "last_hook_error") == "" {
				t.Error("last_hook_error not recorded")
			}
			fields := decodeFieldsMap(w.Fields)
			fields["combine_branch"] = "feat/x"
			if err := f.svc.saveItemFields(context.Background(), w, fields); err != nil {
				t.Fatal(err)
			}
			f.combine.res, f.combine.err = full, nil
			if err := f.handIn(TransitionRequest{ActorAgentID: "flow-dev"}); err != nil {
				t.Fatalf("retry: %v", err)
			}
			w, _ = f.store.GetWorkItem(context.Background(), "wi_wk")
			if w.CurrentStepID != "stp_df_local_review" || len(f.launcher.teardowns) != 1 {
				t.Errorf("after retry: step=%s teardowns=%v", w.CurrentStepID, f.launcher.teardowns)
			}
			if e := stringField(w.Fields, "last_hook_error"); e != "" {
				t.Errorf("stale last_hook_error %q", e)
			}
		})
	}
}

func TestWorkCheck_CombineNotConfigured(t *testing.T) {
	f := newWorkCheckFixture(t, workCheckRuntime, `{"combine_branch":"feat/x"}`)
	f.svc.WithForges(nil)
	if err := f.handIn(TransitionRequest{}); !errors.Is(err, domain.ErrHookFailed) {
		t.Fatalf("err = %v, want ErrHookFailed", err)
	}
	f.assertNotMoved(t)
}

func TestWorkCheck_RepoAndBase(t *testing.T) {
	for _, tc := range []struct{ name, github, fields, want string }{
		{"fields", `{"default_base":"trunk"}`, `{"combine_branch":"refs/heads/feat/x","combine_repo":"flow","base_branch":"master"}`, "flow:master...feat/x"},
		{"instance config", `{"default_base":"trunk"}`, `{"combine_branch":"feat/x"}`, "org/fallback:trunk...feat/x"},
		{"default", `{}`, `{"combine_branch":"feat/x"}`, "org/fallback:main...feat/x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f := newWorkCheckFixture(t, workCheckRuntime, tc.fields)
			inst, err := f.store.GetInstance(ctx, "ins_wk")
			if err != nil {
				t.Fatal(err)
			}
			inst.IntegrationConfigs = append(inst.IntegrationConfigs, domain.IntegrationConfig{
				ID: "ic_wk_gh", InstanceID: "ins_wk", AdapterType: "github", Config: json.RawMessage(tc.github)})
			if err := f.store.UpdateInstance(ctx, inst); err != nil {
				t.Fatal(err)
			}
			if err := f.handIn(TransitionRequest{}); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(f.combine.calls, []string{tc.want}) {
				t.Errorf("calls = %v, want [%s]", f.combine.calls, tc.want)
			}
		})
	}
}

func TestWorkCheck_Override(t *testing.T) {
	lead := []string{"flow-lead", "flow-lead"}
	cases := []struct {
		name, runtime, assigned string
		req                     TransitionRequest
		wantErr                 error
	}{
		{"lead with reason", workCheckRuntime, "", TransitionRequest{Reason: "parked", CallerIDs: lead}, nil},
		{"no runtime config", "", "", TransitionRequest{Reason: "parked", CallerIDs: lead}, nil},
		{"blank reason", workCheckRuntime, "", TransitionRequest{Reason: "  ", CallerIDs: lead}, domain.ErrValidation},
		{"worker", workCheckRuntime, "", TransitionRequest{Reason: "done", CallerIDs: []string{"Flow-Dev"}}, domain.ErrPermissionDenied},
		{"worker by subject", workCheckRuntime, "", TransitionRequest{Reason: "done", CallerIDs: []string{"nick", "flow-dev"}}, domain.ErrPermissionDenied},
		{"worker posing as lead", workCheckRuntime, "", TransitionRequest{Reason: "done", ActorAgentID: "flow-lead", CallerIDs: []string{"flow-dev"}}, domain.ErrPermissionDenied},
		{"local worker", workCheckRuntime, "", TransitionRequest{Reason: "done", CallerIDs: []string{"Local-Worker-wi-wk"}}, domain.ErrPermissionDenied},
		{"assigned agent", "", "flow-lead", TransitionRequest{Reason: "done", CallerIDs: lead}, domain.ErrPermissionDenied},
		{"unauthenticated", workCheckRuntime, "", TransitionRequest{Reason: "done", ActorAgentID: "flow-lead"}, domain.ErrPermissionDenied},
		{"worker identity unknown", `{}`, "", TransitionRequest{Reason: "done", CallerIDs: lead}, domain.ErrPermissionDenied},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f := newWorkCheckFixture(t, tc.runtime, `{"last_hook_error":"old"}`)
			w, _ := f.store.GetWorkItem(ctx, "wi_wk")
			w.AssignedAgentID = tc.assigned
			if err := f.store.UpdateWorkItem(ctx, w); err != nil {
				t.Fatal(err)
			}
			tc.req.OverrideWorkCheck = true
			err := f.handIn(tc.req)
			evs, lerr := f.store.ListAuditEventsFiltered(ctx, domain.AuditFilter{WorkflowID: "ins_wk", EventType: string(domain.AuditEventWorkCheckOverridden)})
			if lerr != nil {
				t.Fatal(lerr)
			}
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				f.assertNotMoved(t)
				if len(evs) != 0 {
					t.Errorf("refused override was audited as used: %+v", evs)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(f.combine.calls) != 0 {
				t.Errorf("override still checked Combine: %v", f.combine.calls)
			}
			if len(evs) != 1 || evs[0].AgentID != "flow-lead" || !strings.Contains(string(evs[0].Payload), `"parked"`) {
				t.Errorf("audit = %+v", evs)
			}
			w, _ = f.store.GetWorkItem(ctx, "wi_wk")
			if w.CurrentStepID != "stp_df_local_review" || stringField(w.Fields, "last_hook_error") != "" {
				t.Errorf("item = %s %s", w.CurrentStepID, w.Fields)
			}
		})
	}
}

// TestWorkCheck_OverrideLocalSeededWorker: in local mode, an identity the seed
// gave the local-worker role is refused the override, though it has no
// local-worker name, while the local user may override.
func TestWorkCheck_OverrideLocalSeededWorker(t *testing.T) {
	for _, tc := range []struct {
		caller  string
		wantErr error
	}{{"Helper-Bot", domain.ErrPermissionDenied}, {"local-user", nil}} {
		t.Run(tc.caller, func(t *testing.T) {
			f := newWorkCheckFixture(t, `{}`, `{}`)
			f.svc.WithWorkers(&fakeLauncher{}, WorkerDefaults{AgentProviders: &AgentProviderConfig{APIImage: "native", SeededWorkers: []string{"helper-bot"}}})
			f.svc.workers.sync = true
			err := f.handIn(TransitionRequest{Reason: "parked", OverrideWorkCheck: true, CallerIDs: []string{tc.caller}})
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				f.assertNotMoved(t)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestRefuseItemWorker_AfterReassignment: assigning the item to someone else
// does not free its worker, and a former assignee is not taken for the worker.
func TestRefuseItemWorker_AfterReassignment(t *testing.T) {
	ctx := context.Background()
	f := newWorkCheckFixture(t, workCheckRuntime, "{}")
	inst, err := f.store.GetInstance(ctx, "ins_wk")
	if err != nil {
		t.Fatal(err)
	}
	for _, assignee := range []string{"flow-dev", "local-worker-wi-wk", "flow-lead", "someone-else"} {
		item, err := f.svc.PatchWorkItem(ctx, "wi_wk", &domain.WorkItemPatch{AssignedAgentID: &assignee})
		if err != nil {
			t.Fatal(err)
		}
		for caller, refused := range map[string]bool{"flow-dev": true, "local-worker-wi-wk": true, "flow-lead": assignee == "flow-lead"} {
			err := f.svc.refuseItemWorker(inst, item, []string{caller}, "", "approve a commit")
			if errors.Is(err, domain.ErrPermissionDenied) != refused {
				t.Errorf("assigned to %s, caller %s: err = %v, want refused %v", assignee, caller, err, refused)
			}
		}
	}
}

// TestWorkCheck_OptIn: a template without the hook never asks Combine.
func TestWorkCheck_OptIn(t *testing.T) {
	f := newWorkCheckFixture(t, "", `{}`)
	ctx := context.Background()
	tmpl, err := f.store.GetTemplate(ctx, BuiltinDualForgeSDLCTemplateID)
	if err != nil {
		t.Fatal(err)
	}
	const id = "tpl_other"
	other := &domain.WorkflowTemplate{ID: id, Name: "other", Version: 1,
		Steps: []domain.Step{
			{ID: "o1", TemplateID: id, Key: "in_progress", Name: "A", Type: domain.StepTypeTask},
			{ID: "o2", TemplateID: id, Key: "local_review", Name: "B", Type: domain.StepTypeTask, Position: 1},
		},
		Transitions: []domain.Transition{{ID: "o_review", TemplateID: id, Key: "request_local_review", Name: "R", FromStepID: "o1", ToStepID: "o2"}},
	}
	if err := f.store.CreateTemplate(ctx, other); err != nil {
		t.Fatal(err)
	}
	if err := f.store.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_o", TemplateID: id, TemplateVersion: 1, TeamID: "t", Name: "o"}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi_o", InstanceID: "ins_o", Title: "O", CurrentStepID: "o1"}); err != nil {
		t.Fatal(err)
	}
	got, err := f.svc.TransitionItem(ctx, TransitionRequest{WorkItemID: "wi_o", TransitionID: "o_review"})
	if err != nil || got.CurrentStepID != "o2" {
		t.Fatalf("item=%+v err=%v", got, err)
	}
	if len(f.combine.calls) != 0 {
		t.Errorf("unexpected Combine calls %v", f.combine.calls)
	}
	if !transitionHasAction(tmpl, "trn_df_review", actionRequireCommits) {
		t.Error("dual-forge-sdlc does not opt in")
	}
}
