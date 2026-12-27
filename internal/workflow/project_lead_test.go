// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"testing"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/provisioning"
)

func leadFixture(t *testing.T, leads ...string) (*commitFixture, *fakeActions, *fakeTeams) {
	t.Helper()
	f, a := newCommitFixture(t), &fakeActions{}
	f.svc.WithWorkflowActions(a)
	dir := f.inProject(t, leads...)
	if _, err := f.store.SetMergePolicy(t.Context(), "ins_pr", 0, commonv1.MergePolicy_MERGE_POLICY_LEAD_APPROVES); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.SetPublicationPolicy(t.Context(), "ins_pr", 0, managedPolicy()); err != nil {
		t.Fatal(err)
	}
	return f, a, dir
}

func (f *commitFixture) assertNotMerged(t *testing.T, a *fakeActions, err, want error, code commonv1.ProvisioningErrorCode) {
	t.Helper()
	if !errors.Is(err, want) || provisioning.CodeOf(err) != code || len(a.merges) != 0 || len(f.forge.merged) != 0 {
		t.Errorf("err = %v, want %v; merged %v %v", err, want, a.merges, f.forge.merged)
	}
	if step := f.item(t).CurrentStepID; step != "stp_df_github_pr_open" {
		t.Errorf("moved to %s", step)
	}
}

const (
	leadDenied  = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_DELEGATION_DENIED
	leadUnknown = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_UNAVAILABLE
)

// Vector lead-of-sibling-project-denied, on Flow's side: with forge:merge, a
// place in the team and the lead of the instance, only the assignment counts.
func TestOnlyLeadsOfTheProjectMerge(t *testing.T) {
	allow := func(context.Context, string) error { return nil }
	f, a, dir := leadFixture(t, "orbit-lead")
	inst, err := f.store.GetInstance(t.Context(), "ins_pr")
	if err != nil {
		t.Fatal(err)
	}
	inst.Lead = "comet-lead"
	if err := f.store.UpdateInstance(t.Context(), inst); err != nil {
		t.Fatal(err)
	}
	comet, orbit := &ActionActor{Issuer: leadActor.Issuer, Subject: "comet-lead"}, &ActionActor{Issuer: leadActor.Issuer, Subject: "orbit-lead"}
	f.assertNotMerged(t, a, f.mergeAs(comet, allow), domain.ErrNotProjectLead, leadDenied)

	// Two projects with the ID leave it open which one is meant.
	one := dir.teams
	dir.teams = append(one[:1:1], domain.DirectoryTeam{ID: "team_2", Projects: one[0].Projects})
	f.assertNotMerged(t, a, f.mergeAs(orbit, allow), domain.ErrNotProjectLead, leadDenied)
	dir.teams = one

	// The assignment is no right to merge.
	err = f.mergeAs(orbit, func(context.Context, string) error { return domain.ErrPermissionDenied })
	f.assertNotMerged(t, a, err, domain.ErrPermissionDenied, 0)

	if err := f.mergeAs(orbit, allow); err != nil || len(a.merges) != 1 || a.merges[0].Context.ActorSubject != "orbit-lead" {
		t.Errorf("the Lead: %v, %v", err, a.merges)
	}
}

// Disabling the agent and moving the project both leave the project without this
// Lead, and neither enabling it nor moving back restores it: Flow keeps nothing
// from before.
func TestEndedLeadDoesNotMerge(t *testing.T) {
	f, a, dir := leadFixture(t, "lead-1")
	project := dir.teams[0].Projects
	cleared := []domain.DirectoryProject{{ID: "prj_1", Name: "orbit"}}
	for name, teams := range map[string][]domain.DirectoryTeam{
		"disabled or enabled again": {{ID: "team_1", Members: dir.teams[0].Members, Projects: cleared}},
		"moved to another team":     {{ID: "team_1", Members: dir.teams[0].Members}, {ID: "team_2", Projects: cleared}},
		"project gone":              {{ID: "team_1", Members: dir.teams[0].Members, Projects: project[1:]}},
	} {
		t.Run(name, func(t *testing.T) {
			dir.teams = teams
			f.assertNotMerged(t, a, f.mergeAs(leadActor, nil), domain.ErrNotProjectLead, leadDenied)
		})
	}
}

// The Lead is asked for once more right before the merge, after the forge was
// read, and without Hive nothing is merged.
func TestLeadIsCheckedRightBeforeTheMerge(t *testing.T) {
	f, a, dir := leadFixture(t, "lead-1")
	a.onRepo = func() { dir.teams[0].Projects[0].LeadAgentIDs = nil }
	f.assertNotMerged(t, a, f.mergeAs(leadActor, nil), domain.ErrNotProjectLead, leadDenied)

	a.onRepo, dir.teams[0].Projects[0].LeadAgentIDs = nil, []string{"lead-1"}
	dir.err = errors.New("down")
	f.assertNotMerged(t, a, f.mergeAs(leadActor, nil), domain.ErrLeadUnknown, leadUnknown)
	f.svc.WithTeamDirectory(nil)
	f.assertNotMerged(t, a, f.mergeAs(leadActor, nil), domain.ErrLeadUnknown, leadUnknown)

	dir.err = nil
	f.svc.WithTeamDirectory(dir)
	if err := f.mergeAs(leadActor, nil); err != nil || len(a.merges) != 1 {
		t.Errorf("Hive is back: %v, %v", err, a.merges)
	}
}

// A person merges by their own rights, without an assignment.
func TestPersonNeedsNoAssignment(t *testing.T) {
	f, a, _ := leadFixture(t)
	if err := f.mergeAs(personActor, nil); err != nil || len(a.merges) != 1 {
		t.Errorf("err = %v, %v", err, a.merges)
	}
}

// The Hive project that a Flow project was set up for counts, not one that has
// the ID of the Flow project.
func TestLeadOfAProvisionedProject(t *testing.T) {
	f, _, dir := leadFixture(t, "lead-1")
	p := &domain.Project{ID: "prj_flow", Name: "nova", ChannelName: "#nova", VocabularyID: "voc"}
	if _, _, err := f.store.ProvisionResource(t.Context(), &domain.ProvisionInput{
		Key:         domain.ProvisioningKey{Caller: "flow", ActorIssuer: "i", ActorSubject: "person-1", TeamID: "team_1", Operation: "project", Key: "k"},
		RequestHash: "h", RunID: "run-1", HiveProjectID: "prj_hive", Project: p, Respond: func() (string, error) { return "{}", nil },
	}); err != nil {
		t.Fatal(err)
	}
	dir.teams[0].Projects = []domain.DirectoryProject{{ID: "prj_hive", LeadAgentIDs: []string{"lead-1"}}, {ID: "prj_flow", LeadAgentIDs: []string{"other"}}}
	inst := &domain.WorkflowInstance{ID: "ins", ProjectID: "prj_flow"}
	if err := CheckProjectLead(t.Context(), f.store, dir, inst, "lead-1"); err != nil {
		t.Error(err)
	}
	if err := CheckProjectLead(t.Context(), f.store, dir, inst, "other"); !errors.Is(err, domain.ErrNotProjectLead) {
		t.Errorf("err = %v", err)
	}
}
