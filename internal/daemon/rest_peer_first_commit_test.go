// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/publication"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// intakeActions records what is published under a policy.
type intakeActions struct {
	domain.WorkflowActions
	mu     sync.Mutex
	lost   bool // the answers
	pushes []*domain.PublishForkBranchRequest
	prs    int
}

func (*intakeActions) Repo(context.Context, string) (*domain.CombineRepoRef, error) {
	return &domain.CombineRepoRef{ID: "102"}, nil
}

func (a *intakeActions) PublishForkBranch(_ context.Context, r *domain.PublishForkBranchRequest) (*domain.ForgeOperation, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pushes = append(a.pushes, r)
	if a.lost {
		return nil, domain.ErrOutcomeUnknown
	}
	return &domain.ForgeOperation{OperationID: "op-push", State: domain.ForgeOperationSucceeded}, nil
}

func (a *intakeActions) CreateUpstreamPullRequest(context.Context, *domain.UpstreamPullRequestRequest) (*domain.UpstreamPullRequestResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.prs++
	return &domain.UpstreamPullRequestResult{Operation: domain.ForgeOperation{OperationID: "op-pr", State: domain.ForgeOperationSucceeded},
		PullRequest: &domain.UpstreamPullRequestRef{PRNumber: 42}}, nil
}

func (a *intakeActions) calls() (pushes, prs int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.pushes), a.prs
}

// managedPeerFix is an accepted fix at its gate, in an instance that publishes
// under a policy.
func managedPeerFix(t *testing.T, v intakeVectors, store domain.Store) (*intakeFort, *intakeActions, string) {
	t.Helper()
	ctx := t.Context()
	f, actions := newIntakeFort(t, v, store), &intakeActions{}
	item := f.atReview()
	f.stop()
	f.combine.actions = actions
	f.start()
	f.combineSays(json.RawMessage(intakePromoted), intakeHead)
	if status, body := f.transition(item, "local_review-publish_gate"); status != http.StatusOK {
		t.Fatalf("%d %s", status, body)
	}
	if _, err := store.PatchWorkItem(ctx, item, &domain.WorkItemPatch{FieldsPatch: map[string]json.RawMessage{"pr_title": json.RawMessage(`"Fix the parser"`)}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetMergePolicy(ctx, "ins_dst", 0, domain.MergePolicyLeadApproves); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetPublicationPolicy(ctx, "ins_dst", 0, &domain.PublicationPolicy{ApprovalMode: domain.PublicationApprovalHumanEachChange, PublishGrantID: "grant-1", PublishGrantRevision: 2,
		Target: &domain.PublicationTarget{Provider: "github", UpstreamRepoID: "gh-900", UpstreamBaseRef: "main"}}); err != nil {
		t.Fatal(err)
	}
	return f, actions, item
}

// approveFirst stores the approval that a Flow without the check gave.
func approveFirst(t *testing.T, store domain.Store, actions domain.WorkflowActions, item string) *publication.Service {
	t.Helper()
	old := publication.New(store, actions, nil)
	person := workflow.ActionActor{Issuer: "https://id.example.test", Subject: "operator", Person: true}
	if _, err := old.Approve(t.Context(), person, publication.Change{WorkItemID: item, HeadSHA: intakeHead, HeadBranch: "main", Title: "Fix the parser", CreateDefaultBranch: true}); err != nil {
		t.Fatal(err)
	}
	return old
}

// The approval of a peer's revision never starts the default branch, and asking for
// that leaves nothing behind.
func TestPeerRevisionRefusesFirstCommit(t *testing.T) {
	v := loadIntakeVectors(t)
	onBothStores(t, func(t *testing.T, store domain.Store) {
		ctx := t.Context()
		f, actions, item := managedPeerFix(t, v, store)
		g, err := store.LatestGateSubject(ctx, item, "publish_gate")
		if err != nil {
			t.Fatal(err)
		}
		before, err := store.GetWorkItem(ctx, item)
		if err != nil {
			t.Fatal(err)
		}
		for _, commit := range []string{intakeHead, strings.ToUpper(intakeHead), strings.Repeat("7", 40)} {
			status, body := f.call("operator", "POST", "/v1/items/"+item+"/approve", `{"agent_id":"operator","subject_digest":"`+g.Digest+`","first_commit":"`+commit+`","fields_patch":{"note":"x"}}`)
			if code, _ := problemOf(t, body); status != http.StatusConflict || code != "revision_mismatch" {
				t.Fatalf("first_commit %s: %d %s", commit, status, body)
			}
		}
		after, err := store.GetWorkItem(ctx, item)
		if err != nil || !bytes.Equal(after.Fields, before.Fields) || after.CurrentStepID != "publish_gate" || !after.UpdatedAt.Equal(before.UpdatedAt) {
			t.Errorf("the item changed: %+v, %v", after, err)
		}
		if list, err := store.ListApprovals(ctx, item, "publish_gate"); err != nil || len(list) != 0 {
			t.Errorf("approvals %v, %v", list, err)
		}
		if pushes, prs := actions.calls(); pushes != 0 || prs != 0 || f.pushed() != 0 {
			t.Errorf("%d pushes, %d pull requests", pushes, prs)
		}

		// An approval for the default branch from before gives way to a normal one.
		approveFirst(t, store, actions, item)
		if status, body := f.approve(item); status != http.StatusOK || f.step(item) != "publishing" {
			t.Fatalf("normal approval: %d %s", status, body)
		}
		if pushes, prs := actions.calls(); pushes != 1 || prs != 1 {
			t.Fatalf("%d pushes, %d pull requests", pushes, prs)
		}
		if p := actions.pushes[0]; p.CreateDefaultBranch || p.SourceBranch != "review/peer-fix-1" || p.Context.Target.BaseRef != "review/peer-fix-1" || p.Context.Target.ExpectedHeadSHA != intakeHead {
			t.Errorf("push = %+v", p)
		}
	})
}

// A first push that was sent before the check existed, and whose answer was lost, is
// not sent again: neither with an approval nor in the background.
func TestPeerRevisionStoredFirstCommitIsNotSentAgain(t *testing.T) {
	v := loadIntakeVectors(t)
	onBothStores(t, func(t *testing.T, store domain.Store) {
		ctx := t.Context()
		f, actions, item := managedPeerFix(t, v, store)
		actions.lost = true
		if p, err := approveFirst(t, store, actions, item).Publish(ctx, item); err != nil || p.State != domain.PublicationStateUnknownOutcome {
			t.Fatalf("%+v, %v", p, err)
		}
		actions.lost = false

		status, body := f.approve(item)
		if code, _ := problemOf(t, body); status != http.StatusConflict || code != "revision_mismatch" || f.step(item) != "publish_gate" {
			t.Errorf("approval: %d %s", status, body)
		}
		f.stop() // the revision has its approval now, so only the destination is wrong
		f.start()
		f.stop()
		if pushes, prs := actions.calls(); pushes != 1 || prs != 0 {
			t.Errorf("%d pushes, %d pull requests, want only the first one", pushes, prs)
		}
	})
}
