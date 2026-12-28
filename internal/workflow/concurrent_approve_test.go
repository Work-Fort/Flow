// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
)

// TestConcurrentApprove_AdvancesOnce: two approvals of an item at the publish
// gate at the same moment, through one daemon or two sharing the store, move
// it once. Both approvals are stored, neither fails, the transition and its
// hooks run once and open_pr's field write is kept.
func TestConcurrentApprove_AdvancesOnce(t *testing.T) {
	for _, daemons := range []int{1, 2} {
		t.Run(fmt.Sprintf("daemons=%d", daemons), func(t *testing.T) {
			onBothStores(t, func(t *testing.T, store domain.Store) {
				ctx := context.Background()
				f := newDualForgeFixtureOn(t, store, "stp_df_publish_gate")
				const approvers = 2
				// The item leaves the gate only after open_pr, so the pull request
				// waits until both approvals are stored. Otherwise a slow second
				// approval finds the item gone and is refused, as it should be.
				f.onCreatePR = func() {
					for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
						if got, err := store.ListApprovals(ctx, "wi_hf", "stp_df_publish_gate"); err == nil && len(got) == approvers {
							return
						}
					}
					t.Error("the approvals did not overlap: one was not stored while the other opened the pull request")
				}
				svcs := []*Service{f.svc, f.svc}
				if daemons == 2 {
					svcs[1] = New(store, nil, evaluators.New()).WithForges(f.reg)
				}

				var wg sync.WaitGroup
				start := make(chan struct{})
				errs := make([]error, approvers)
				for i := range approvers {
					wg.Go(func() {
						<-start
						_, errs[i] = svcs[i%len(svcs)].ApproveItem(ctx, ApproveRequest{
							WorkItemID: "wi_hf", AgentID: fmt.Sprintf("lead-%d", i), Comment: "ship",
						})
					})
				}
				close(start)
				wg.Wait()
				for i, err := range errs {
					if err != nil {
						t.Errorf("approval %d: %v", i, err)
					}
				}

				got, err := store.GetWorkItem(ctx, "wi_hf")
				if err != nil {
					t.Fatal(err)
				}
				if got.CurrentStepID != "stp_df_github_pr_open" {
					t.Errorf("step = %s, want stp_df_github_pr_open", got.CurrentStepID)
				}
				hist, err := store.GetTransitionHistory(ctx, "wi_hf")
				if err != nil {
					t.Fatal(err)
				}
				if len(hist) != 1 || hist[0].TransitionID != "trn_df_publish" {
					t.Errorf("history = %+v, want one trn_df_publish", hist)
				}
				approvals, err := store.ListApprovals(ctx, "wi_hf", "stp_df_publish_gate")
				if err != nil {
					t.Fatal(err)
				}
				if len(approvals) != approvers {
					t.Errorf("approvals = %d, want %d", len(approvals), approvers)
				}
				if daemons == 1 && (f.createPR.Load() != 1 || f.publishCalls.Load() != 1) {
					t.Errorf("create PR = %d, publish = %d, want 1 each", f.createPR.Load(), f.publishCalls.Load())
				}
				if int64Field(got.Fields, "github_pr_number") != 5 ||
					stringField(got.Fields, "github_pr_url") != "https://github.com/org/app/pull/5" ||
					stringField(got.Fields, "github_pr_head_sha") != "c0ffee" {
					t.Errorf("pull request fields lost: %s", got.Fields)
				}
			})
		})
	}
}

// TestSaveItemFields_KeepsConcurrentWrites: a hook's field write on an item
// loaded before another writer moved it and set a field keeps both.
func TestSaveItemFields_KeepsConcurrentWrites(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		ctx := context.Background()
		f := newDualForgeFixtureOn(t, store, "stp_df_publish_gate")
		stale, err := store.GetWorkItem(ctx, "wi_hf")
		if err != nil {
			t.Fatal(err)
		}
		to := "stp_df_github_pr_open"
		if _, err := store.PatchWorkItem(ctx, "wi_hf", &domain.WorkItemPatch{
			CurrentStepID: &to,
			FieldsPatch:   map[string]json.RawMessage{"other": json.RawMessage(`"kept"`)},
		}); err != nil {
			t.Fatal(err)
		}
		fields := decodeFieldsMap(stale.Fields)
		fields["github_pr_number"] = 5
		delete(fields, "github_issue_number")
		if err := f.svc.saveItemFields(ctx, stale, fields); err != nil {
			t.Fatal(err)
		}
		got, err := store.GetWorkItem(ctx, "wi_hf")
		if err != nil {
			t.Fatal(err)
		}
		if got.CurrentStepID != to || stringField(got.Fields, "other") != "kept" ||
			int64Field(got.Fields, "github_pr_number") != 5 || int64Field(got.Fields, "github_issue_number") != 0 ||
			stringField(got.Fields, "combine_branch") != "feat/x" {
			t.Errorf("item = %s %s", got.CurrentStepID, got.Fields)
		}
	})
}

// TestMoveItem_CompareAndSwap: a step move from a step the item has left
// fails with ErrStaleWrite and changes nothing.
func TestMoveItem_CompareAndSwap(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		ctx := context.Background()
		from, to := "stp_df_publish_gate", "stp_df_github_pr_open"
		newDualForgeFixtureOn(t, store, from)
		wrong := "stp_df_in_progress"
		_, err := store.PatchWorkItem(ctx, "wi_hf", &domain.WorkItemPatch{CurrentStepID: &to, ExpectedStepID: &wrong})
		if !errors.Is(err, domain.ErrStaleWrite) {
			t.Fatalf("err = %v, want ErrStaleWrite", err)
		}
		if got, _ := store.GetWorkItem(ctx, "wi_hf"); got.CurrentStepID != from {
			t.Fatalf("step = %s, want %s", got.CurrentStepID, from)
		}
		if _, err := store.PatchWorkItem(ctx, "wi_hf", &domain.WorkItemPatch{CurrentStepID: &to, ExpectedStepID: &from}); err != nil {
			t.Fatal(err)
		}
		if got, _ := store.GetWorkItem(ctx, "wi_hf"); got.CurrentStepID != to {
			t.Fatalf("step = %s, want %s", got.CurrentStepID, to)
		}
	})
}
