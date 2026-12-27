// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"testing"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/provisioning"
)

type fakeActions struct {
	domain.WorkflowActions
	merges []*combinev1.WorkflowMergeRequest
	err    error
	// onRepo runs when the repository is read, which is before each merge.
	onRepo func()
}

func (f *fakeActions) Repo(context.Context, string) (*combinev1.Repo, error) {
	if f.onRepo != nil {
		f.onRepo()
	}
	return &combinev1.Repo{Id: "102", MergePolicyRevision: 7}, nil
}

func (f *fakeActions) Merge(_ context.Context, r *combinev1.WorkflowMergeRequest) (*combinev1.WorkflowMergeResponse, error) {
	f.merges = append(f.merges, r)
	if f.err != nil {
		return nil, f.err
	}
	return &combinev1.WorkflowMergeResponse{MergeSha: "m3rg3d",
		Operation: &combinev1.ForgeOperation{State: commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_SUCCEEDED}}, nil
}

var (
	personActor = &ActionActor{Issuer: "https://id.example.test", Subject: "person-1", Person: true}
	leadActor   = &ActionActor{Issuer: "urn:workfort:hive:agents", Subject: "lead-1"}
)

func managedPolicy() *flowv1.PublicationPolicy {
	return &flowv1.PublicationPolicy{PublishGrantId: "grant-1", PublishGrantRevision: 2,
		Target: &flowv1.PublicationTarget{Provider: "github", UpstreamRepoId: "gh-950", UpstreamBaseRef: "main"}}
}

// inProject puts the instance into a project that Hive knows, with these Leads,
// next to another one of the same team.
func (f *commitFixture) inProject(t *testing.T, leads ...string) *fakeTeams {
	t.Helper()
	ctx := t.Context()
	inst, err := f.store.GetInstance(ctx, "ins_pr")
	if err != nil {
		t.Fatal(err)
	}
	inst.Move = &domain.InstanceMove{FromTeamID: inst.TeamID, TeamID: inst.TeamID, ProjectID: "prj_1"}
	for _, err := range []error{
		f.store.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc", Key: "voc", Name: "voc"}),
		f.store.CreateProject(ctx, &domain.Project{ID: "prj_1", Name: "orbit", ChannelName: "#orbit", VocabularyID: "voc"}),
		f.store.UpdateInstance(ctx, inst),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	dir := &fakeTeams{teams: []domain.DirectoryTeam{{ID: "team_1", Slug: "a", Members: []domain.DirectoryMember{{Kind: "agent", Principal: "lead-1", Username: "lead-1"}},
		Projects: []domain.DirectoryProject{{ID: "prj_1", Name: "orbit", LeadAgentIDs: leads}, {ID: "prj_2", Name: "comet", LeadAgentIDs: []string{"comet-lead"}}}}}}
	f.svc.WithTeamDirectory(dir)
	return dir
}

func (f *commitFixture) mergeAs(actor *ActionActor, authorize func(context.Context, string) error) error {
	_, err := f.svc.TransitionItem(context.Background(), TransitionRequest{WorkItemID: "wi_pr", TransitionID: "trn_df_merge",
		ActorAgentID: "person-1", Actor: actor, Authorize: authorize})
	return err
}

// Vectors merge-human-only-ceiling, merge-human-only-background-lead and
// upstream-only-no-merge-or-trunk-push, on Flow's side.
func TestMergePolicyIsACeiling(t *testing.T) {
	const human, upstream, lead = commonv1.MergePolicy_MERGE_POLICY_HUMAN_ONLY, commonv1.MergePolicy_MERGE_POLICY_UPSTREAM_ONLY, commonv1.MergePolicy_MERGE_POLICY_LEAD_APPROVES
	allow := func(context.Context, string) error { return nil } // has forge:merge
	for _, tc := range []struct {
		name    string
		policy  commonv1.MergePolicy
		actor   *ActionActor
		allowed bool
	}{
		{"lead with LEAD_APPROVES", lead, leadActor, true},
		{"lead with HUMAN_ONLY", human, leadActor, false},
		{"rule or job with HUMAN_ONLY", human, nil, false},
		{"rule or job with LEAD_APPROVES", lead, nil, false},
		{"person without an issuer", human, &ActionActor{Subject: "person-1", Person: true}, false},
		{"person with UPSTREAM_ONLY", upstream, personActor, false},
		{"unknown policy", 99, personActor, false},
		{"unspecified policy", 0, personActor, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, a := newCommitFixture(t), &fakeActions{}
			f.svc.WithWorkflowActions(a)
			f.inProject(t, "lead-1")
			id := f.item(t).InstanceID
			if _, err := f.store.SetMergePolicy(t.Context(), id, 0, tc.policy); err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.SetPublicationPolicy(t.Context(), id, 0, managedPolicy()); err != nil {
				t.Fatal(err)
			}
			err := f.mergeAs(tc.actor, allow)
			if tc.allowed {
				if err != nil || len(f.forge.merged) != 0 || len(a.merges) != 1 {
					t.Fatalf("err = %v, merged %v %v", err, f.forge.merged, a.merges)
				}
				if c := a.merges[0].Context; c.ActorIssuer != "urn:workfort:hive:agents" || c.ActorSubject != tc.actor.Subject || c.ActorKind != commonv1.ActingPrincipalKind_ACTING_PRINCIPAL_KIND_AGENT {
					t.Errorf("merged as %v", c)
				}
				return
			}
			if !errors.Is(err, domain.ErrMergePolicyDenied) || len(f.forge.merged) != 0 || len(a.merges) != 0 {
				t.Fatalf("err = %v, merged %v %v", err, f.forge.merged, a.merges)
			}
			if w := f.item(t); w.CurrentStepID != "stp_df_github_pr_open" {
				t.Errorf("moved to %s", w.CurrentStepID)
			}
		})
	}
}

// Vectors agent-credential-restrictions-refused, agent-identity-not-inferred and
// agent-issuer-no-fallback, for the merge itself.
func TestMergeNeedsAVerifiedActor(t *testing.T) {
	refuse := func(err error) func(context.Context, *domain.WorkflowInstance) error {
		return func(context.Context, *domain.WorkflowInstance) error { return err }
	}
	old := provisioning.Errorf(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_DELEGATION_DENIED, "unknown issuer")
	for _, tc := range []struct {
		name    string
		actor   ActionActor
		combine error
		want    error
		calls   int
	}{
		{"restricted key", ActionActor{Issuer: leadActor.Issuer, Subject: "lead-1", Check: refuse(domain.ErrCredentialRestricted)}, nil, domain.ErrCredentialRestricted, 0},
		{"unknown caller", ActionActor{Subject: "lead-1"}, nil, domain.ErrMissingRight, 0},
		{"agent with a token's issuer", ActionActor{Issuer: personActor.Issuer, Subject: "lead-1"}, nil, domain.ErrMissingRight, 0},
		{"person with the agents' issuer", ActionActor{Issuer: leadActor.Issuer, Subject: "lead-1", Person: true}, nil, domain.ErrMissingRight, 0},
		{"older Combine", *leadActor, old, old, 1},
		{"Combine without the route", *leadActor, domain.ErrActionsUnsupported, domain.ErrActionsUnsupported, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, a := newCommitFixture(t), &fakeActions{err: tc.combine}
			f.svc.WithWorkflowActions(a)
			f.inProject(t, "lead-1")
			id := f.item(t).InstanceID
			if _, err := f.store.SetMergePolicy(t.Context(), id, 0, commonv1.MergePolicy_MERGE_POLICY_LEAD_APPROVES); err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.SetPublicationPolicy(t.Context(), id, 0, managedPolicy()); err != nil {
				t.Fatal(err)
			}
			if err := f.mergeAs(&tc.actor, nil); !errors.Is(err, tc.want) || len(a.merges) != tc.calls || len(f.forge.merged) != 0 {
				t.Fatalf("err = %v, merges %v %v", err, a.merges, f.forge.merged)
			}
			for _, m := range a.merges {
				if m.Context.ActorIssuer != leadActor.Issuer || m.Context.ActorKind != commonv1.ActingPrincipalKind_ACTING_PRINCIPAL_KIND_AGENT {
					t.Errorf("sent as %v", m.Context)
				}
			}
			if w := f.item(t); w.CurrentStepID != "stp_df_github_pr_open" {
				t.Errorf("moved to %s", w.CurrentStepID)
			}
		})
	}
}

// Vector merge-policy-is-no-grant, on Flow's side.
func TestMergePolicyIsNoGrant(t *testing.T) {
	f := newCommitFixture(t)
	if _, err := f.store.SetMergePolicy(t.Context(), f.item(t).InstanceID, 0, commonv1.MergePolicy_MERGE_POLICY_HUMAN_ONLY); err != nil {
		t.Fatal(err)
	}
	err := f.mergeAs(personActor, func(_ context.Context, c string) error {
		if c == MergeCapability {
			return domain.ErrPermissionDenied
		}
		return nil
	})
	if !errors.Is(err, domain.ErrPermissionDenied) || len(f.forge.merged) != 0 {
		t.Fatalf("err = %v", err)
	}
}

// Vectors merge-policy-stale-revision and merge-grant-no-way-around-human-only,
// on Flow's side: the policy of this moment counts, and a Lead with forge:merge
// doesn't pass it.
func TestMergePolicyChanges(t *testing.T) {
	f, a := newCommitFixture(t), &fakeActions{}
	f.svc.WithWorkflowActions(a)
	id := f.item(t).InstanceID
	for i, p := range []commonv1.MergePolicy{commonv1.MergePolicy_MERGE_POLICY_LEAD_APPROVES, commonv1.MergePolicy_MERGE_POLICY_HUMAN_ONLY} {
		if _, err := f.store.SetMergePolicy(t.Context(), id, int64(i), p); err != nil {
			t.Fatal(err)
		}
	}
	err := f.mergeAs(leadActor, func(context.Context, string) error { return nil })
	if !errors.Is(err, domain.ErrMergePolicyDenied) || len(f.forge.merged) != 0 || len(a.merges) != 0 {
		t.Fatalf("err = %v, merged = %v, %v", err, f.forge.merged, a.merges)
	}
}

// Vectors merge-human-only-direct and merge-retry-changed-head.
func TestPersonMergesThroughCombine(t *testing.T) {
	f, a := newCommitFixture(t), &fakeActions{}
	f.svc.WithWorkflowActions(a)
	id := f.item(t).InstanceID
	if _, err := f.store.SetMergePolicy(t.Context(), id, 0, commonv1.MergePolicy_MERGE_POLICY_HUMAN_ONLY); err != nil {
		t.Fatal(err)
	}
	if err := f.mergeAs(personActor, nil); provisioning.CodeOf(err) != commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_CONSENT_MISSING || len(a.merges) != 0 {
		t.Fatalf("without a grant: %v", err)
	}
	if _, err := f.store.SetPublicationPolicy(t.Context(), id, 0, managedPolicy()); err != nil {
		t.Fatal(err)
	}
	a.err = provisioning.Errorf(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_HEAD_CHANGED, "moved")
	if err := f.mergeAs(personActor, nil); !errors.Is(err, domain.ErrPullRequestChanged) {
		t.Fatalf("moved head: %v", err)
	}
	a.err = nil
	if err := f.mergeAs(personActor, nil); err != nil {
		t.Fatal(err)
	}
	if len(f.forge.merged) != 0 || len(a.merges) != 2 || a.merges[0].IdempotencyKey != a.merges[1].IdempotencyKey {
		t.Fatalf("forge merged %v, combine %v", f.forge.merged, a.merges)
	}
	r := a.merges[1]
	c := r.Context
	if c.ActorSubject != "person-1" || c.ActorKind != commonv1.ActingPrincipalKind_ACTING_PRINCIPAL_KIND_HUMAN || c.PolicyRevision != 7 || c.WorkItemId != "wi_pr" ||
		c.Target.Provider != "github" || c.Target.RepoId != "gh-950" || c.Target.ExpectedHeadSha != sha1Approved || c.Target.PrNumber == nil ||
		r.RepoId != "102" || r.ForgeGrantId != "grant-1" || r.ExpectedGrantRevision != 2 {
		t.Errorf("request = %v", r)
	}
}

func TestMergePolicyOfBranchPush(t *testing.T) {
	f := newCommitFixture(t)
	inst, err := f.store.GetInstance(t.Context(), f.item(t).InstanceID)
	if err != nil {
		t.Fatal(err)
	}
	check := func(branch string, a *ActionActor, denied bool) {
		t.Helper()
		if err := f.svc.checkBranchPush(t.Context(), inst, f.item(t), branch, a); errors.Is(err, domain.ErrMergePolicyDenied) != denied {
			t.Errorf("push to %s: %v, denied %v", branch, err, denied)
		}
	}
	check("main", nil, false) // no policy: as before
	if _, err := f.store.SetMergePolicy(t.Context(), inst.ID, 0, commonv1.MergePolicy_MERGE_POLICY_HUMAN_ONLY); err != nil {
		t.Fatal(err)
	}
	check("refs/heads/main", leadActor, true)
	check("main", personActor, false)
	check("feat/x", nil, false)
	if _, err := f.store.SetMergePolicy(t.Context(), inst.ID, 1, commonv1.MergePolicy_MERGE_POLICY_UPSTREAM_ONLY); err != nil {
		t.Fatal(err)
	}
	check("feat/x", personActor, true)
}

// Vectors upstream-event-duplicate and upstream-merge-squash-or-rebase.
func TestFollowPublication(t *testing.T) {
	f := newCommitFixture(t)
	if err := f.store.PutItemPublication(t.Context(), &flowv1.WorkItemPublication{WorkItemId: "wi_pr", State: flowv1.PublicationState_PUBLICATION_STATE_PR_OPEN,
		Provider: "github", UpstreamRepoId: "gh-900", PrNumber: proto.Int64(42), PublishedSha: sha1Approved}, 0); err != nil {
		t.Fatal(err)
	}
	send := func(action, repoID string) (*flowv1.WorkItemPublication, int64) {
		t.Helper()
		if err := f.svc.followPublication(t.Context(), &domain.UpstreamEvent{Type: "pull_request", Action: action, Source: "github", UpstreamRepo: "renamed/orbit",
			UpstreamRepoID: repoID, Number: 42, Branch: "another-name", MergeSHA: "3333333333333333333333333333333333333333"}); err != nil {
			t.Fatal(err)
		}
		p, v, err := f.store.GetItemPublication(t.Context(), "wi_pr")
		if err != nil {
			t.Fatal(err)
		}
		return p, v
	}
	if p, _ := send("merged", "gh-other"); p.State != flowv1.PublicationState_PUBLICATION_STATE_PR_OPEN {
		t.Fatalf("another repository: %v", p)
	}
	p, v := send("merged", "gh-900")
	if p.State != flowv1.PublicationState_PUBLICATION_STATE_MERGED || p.MergeSha != "3333333333333333333333333333333333333333" || p.PublishedSha != sha1Approved {
		t.Fatalf("merged: %v", p)
	}
	for _, again := range []string{"merged", "closed"} {
		if _, w := send(again, "gh-900"); w != v {
			t.Errorf("%s changed a merged publication", again)
		}
	}
}

// Without a way through Combine, GitHub isn't used directly instead.
func TestManagedPullRequestTextGoesThroughCombine(t *testing.T) {
	f := newCommitFixture(t)
	if _, err := f.store.SetPublicationPolicy(t.Context(), f.item(t).InstanceID, 0, managedPolicy()); err != nil {
		t.Fatal(err)
	}
	setPRFields(t, f.store, map[string]string{"pr_title": "Another title"})
	_, err := f.svc.UpdatePullRequest(t.Context(), UpdatePullRequestRequest{WorkItemID: "wi_pr", ActorAgentID: "lead", Actor: leadActor})
	if err == nil || f.forge.updates != 0 {
		t.Fatalf("err = %v, %d updates on GitHub", err, f.forge.updates)
	}
}
