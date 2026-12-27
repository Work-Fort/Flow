// SPDX-License-Identifier: Apache-2.0
package provisioning_test

import (
	"slices"
	"strings"
	"testing"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	hivev1 "github.com/Work-Fort/Proto/gen/go/workfort/hive/v1"
	sharkfinv1 "github.com/Work-Fort/Proto/gen/go/workfort/sharkfin/v1"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Flow/internal/provisioning"
)

// Vector import-private-normal-checks, on Flow's side.
func TestImportOnlyPassesTheReference(t *testing.T) {
	r := newRig(t)
	r.f.imports = &combinev1.ImportOperation{OperationId: "op-imp", State: combinev1.ImportState_IMPORT_STATE_RUNNING}
	id := r.start(importing("imp-1"))
	if err := r.Advance(ctx, id); err != nil {
		t.Fatal(err)
	}
	r.advance(id)
	r.f.imports.State, r.f.imports.Repo, r.f.imports.Revision = combinev1.ImportState_IMPORT_STATE_PUBLISHED, &combinev1.Repo{Id: "101", Name: "orbit"}, 1
	run := r.advance(id)
	wantState(t, run, "SUCCEEDED")
	i := slices.IndexFunc(r.f.calls, func(c sent) bool { _, ok := c.req.(*combinev1.StartImportRequest); return ok })
	q := r.f.calls[i].req.(*combinev1.StartImportRequest)
	if q.GetImportRef() != "imp-1" || q.GetName() != "orbit" || q.GetProjectId() != "prj-1" || q.GetRequestedAudience() != team || q.GetExpectedAudienceDigest() != "aud-1" ||
		q.GetMergePolicy() != commonv1.MergePolicy_MERGE_POLICY_LEAD_APPROVES || q.GetContext().GetActorSubject() != who.Subject || q.GetContext().GetStepId() != "repository" {
		t.Errorf("import = %v", q)
	}
	if len(r.f.called("/imports/op-imp/status")) == 0 || step(run, "repository").GetResources()[0].GetId() != "101" {
		t.Errorf("repository = %v", step(run, "repository"))
	}
}

func newUpstream() *flowv1.ProjectChoices {
	c := choices()
	c.Repository.Source = &flowv1.RepositoryChoice_Empty{Empty: &flowv1.EmptyRepositorySource{Upstream: "acme/orbit"}}
	c.Repository.ForgeGrantId = "grant-1"
	c.Repository.PublicationTarget = &flowv1.PublicationTarget{Provider: "github", UpstreamBaseRef: "main"}
	return c
}

// Vector grant-new-repository, on Flow's side: the board may publish to exactly
// the repository that Combine created and bound the grant to.
func TestBoardPublishesToTheCreatedRepository(t *testing.T) {
	r := newRig(t)
	bound := "gh-950"
	r.f.edit = func(_ string, _, resp proto.Message) {
		if a, ok := resp.(*combinev1.ProvisionRepoResponse); ok {
			a.ForgeGrant.AccountId, a.ForgeGrant.AccountLogin = "acct-1", "person-one"
			a.ForgeGrant.Target.ForgeRepoId, a.ForgeGrant.Target.Visibility = bound, combinev1.RepoVisibility_REPO_VISIBILITY_PRIVATE
		}
	}
	wantState(t, r.advance(r.start(newUpstream())), "SUCCEEDED")
	i := slices.IndexFunc(r.f.calls, func(c sent) bool { _, ok := c.req.(*combinev1.ProvisionRepoRequest); return ok })
	if q := r.f.calls[i].req.(*combinev1.ProvisionRepoRequest); q.GetForgeGrantId() != "grant-1" || !strings.Contains(q.String(), "acme/orbit") {
		t.Errorf("repository = %v", q)
	}
	want := &flowv1.PublicationTarget{Provider: "github", UpstreamRepoId: "gh-950", UpstreamName: "acme/orbit", UpstreamBaseRef: "main",
		PublishingAccountId: "acct-1", PublishingAccountLogin: "person-one", Visibility: "private"}
	p := r.f.called("flow:board")[0].req.(*flowv1.ProvisionWorkflowInstanceRequest).GetPublicationPolicy()
	if !proto.Equal(p.GetTarget(), want) || p.GetPublishGrantRevision() != 2 {
		t.Errorf("policy = %v, want target %v", p, want)
	}

	// Without the ID, the board isn't made with a guess.
	r2 := newRig(t)
	bound, r2.f.edit = "", r.f.edit
	wantState(t, r2.advance(r2.start(newUpstream())), "PARTIAL")
	if n := len(r2.f.called("flow:board")); n != 0 {
		t.Errorf("%d boards without a known repository", n)
	}
}

func TestPlanChecksThePublicationTarget(t *testing.T) {
	named := newUpstream()
	named.Repository.PublicationTarget.UpstreamRepoId = "gh-1"
	existing := newUpstream()
	existing.Repository.Source = choices().Repository.Source
	noBranch := newUpstream()
	noBranch.Repository.PublicationTarget.UpstreamBaseRef = ""
	for name, c := range map[string]*flowv1.ProjectChoices{"an ID before it exists": named, "no ID": existing, "no branch": noBranch} {
		r := newRig(t)
		if p, err := r.Plan(ctx, who, &flowv1.PlanProjectRequest{Choices: c}); err == nil && p.GetCanStart() {
			t.Errorf("%s: can start", name)
		}
	}
}

// Vector channel-members-preview, on Flow's side.
func TestMembersChannel(t *testing.T) {
	r := newRig(t)
	names := []string{"person-one", "person-two", "lead"}
	r.f.edit = func(_ string, _, resp proto.Message) {
		if a, ok := resp.(*sharkfinv1.PreviewChannelProvisioningResponse); ok {
			a.Audience = &commonv1.EffectiveAudience{Scope: members, Digest: "aud-1", HumanCount: 2, AgentCount: 1}
		}
	}
	c := choices()
	c.Channel.Audience, c.Channel.Members = members, names
	p := r.plan(c)
	i := slices.IndexFunc(p.GetComponents(), func(c *flowv1.ComponentPlan) bool { return c.GetComponentId() == "channel" })
	if a := p.GetComponents()[i].GetAudience(); !p.GetCanStart() || a.GetScope() != members || a.GetHumanCount() != 2 || a.GetAgentCount() != 1 {
		t.Errorf("channel = %v", p.GetComponents()[i])
	}
	q := r.f.called("/channels/preview")[0].req.(*sharkfinv1.PreviewChannelProvisioningRequest)
	if q.GetAudienceMode() != sharkfinv1.ChannelAudienceMode_CHANNEL_AUDIENCE_MODE_MEMBERS || !slices.Equal(q.GetMembers(), names) || !slices.Contains(q.GetPlannedAgentIds(), "agt-lead") {
		t.Errorf("preview = %v", q)
	}
	wantState(t, r.advance(r.start(c)), "SUCCEEDED")
	for _, s := range r.f.called("/api/v1/provisioning/channels") {
		if q, ok := s.req.(*sharkfinv1.ProvisionChannelRequest); ok && (!slices.Equal(q.GetChannel().GetMembers(), names) || q.GetChannel().GetAudienceMode() != sharkfinv1.ChannelAudienceMode_CHANNEL_AUDIENCE_MODE_MEMBERS) {
			t.Errorf("channel = %v", q)
		}
	}
}

// Vector team-created-first, on Flow's side: the plan is for a team that exists,
// and nothing here creates one.
func TestPlanNeedsAnExistingTeam(t *testing.T) {
	r := newRig(t)
	c := choices()
	c.TeamId = "tm_7"
	p := r.plan(c)
	if p.GetPlanId() == "" || p.GetExpiresAt() == nil || p.GetChoices().GetTeamId() != "tm_7" {
		t.Errorf("plan = %v", p)
	}
	if q := r.f.called("/v1/provisioning/preview")[0].req.(*hivev1.PreviewProjectProvisioningRequest); q.GetContext().GetTeamId() != "tm_7" {
		t.Errorf("preview = %v", q)
	}
	wantState(t, r.advance(r.start(c)), "SUCCEEDED")
	if n := len(r.f.called("/teams")); n != 0 {
		t.Errorf("%d team calls", n)
	}
	c.TeamId = ""
	if p, err := r.Plan(ctx, who, &flowv1.PlanProjectRequest{Choices: c}); err == nil && p.GetCanStart() {
		t.Error("can start without a team")
	}
}

// Vector enroll-shared-certificate-unavailable, on Flow's side.
func TestPlanNeverCallsAManualAgentReady(t *testing.T) {
	r := newRig(t)
	r.f.edit = func(_ string, _, resp proto.Message) {
		if a, ok := resp.(*hivev1.PreviewProjectProvisioningResponse); ok {
			a.EnrollmentMode = hivev1.EnrollmentMode_ENROLLMENT_MODE_MANUAL
			for _, g := range a.GetAgents() {
				g.Ready, g.BlockedReasons = false, []*commonv1.BlockedReason{{Code: "enrollment_unavailable", Message: "A person has to place the credential."}}
			}
		}
	}
	p := r.plan(choices())
	told := 0
	for _, c := range p.GetComponents() {
		if slices.ContainsFunc(c.GetBlockedReasons(), func(b *commonv1.BlockedReason) bool { return b.GetCode() == "enrollment_unavailable" }) {
			told++
			if c.GetAvailability() == flowv1.ComponentAvailability_COMPONENT_AVAILABILITY_AVAILABLE {
				t.Errorf("%s is available", c.GetComponentId())
			}
		}
	}
	if told != 2 || p.GetCanStart() {
		t.Errorf("%d agents reported, plan = %v", told, p)
	}
}

// Vector enroll-cancel-revokes-first, on Flow's side: an agent whose certificate
// is being revoked holds up what comes after it, and is reported with its drives
// if that is never confirmed.
func TestCancelWaitsForTheRevocation(t *testing.T) {
	for _, confirmed := range []bool{true, false} {
		r := newRig(t)
		left := 2
		r.f.edit = func(_ string, req, resp proto.Message) {
			switch a := resp.(type) {
			case *hivev1.ProvisionAgentRuntimeResponse:
				a.Drives = []*hivev1.AgentDrive{{DriveId: "drv-" + req.(*hivev1.ProvisionAgentRuntimeRequest).GetAgentId(), Role: "secrets", CreateRevision: 1}}
			case *hivev1.ConditionalDeleteAgentResponse:
				if strings.Contains(req.(*hivev1.ConditionalDeleteAgentRequest).GetAgentId(), "dev") && (left > 0 || !confirmed) {
					left--
					a.State = commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_RUNNING
					if len(r.f.calls) > 0 && slices.ContainsFunc(r.f.calls, func(c sent) bool { return strings.HasSuffix(c.path, "agt-lead/conditional-delete") }) {
						t.Error("the Lead was removed before the Dev was revoked")
					}
				}
			}
		}
		r.f.before = func(path string, _ proto.Message) error {
			if strings.HasSuffix(path, "/provisioning/repos") {
				return provisioning.Errorf(denied, "no")
			}
			return nil
		}
		c := &flowv1.ProjectChoices{TeamId: "team-a", Slug: "orbit", Agents: choices().Agents, Repository: choices().Repository}
		id := r.start(c)
		wantState(t, r.advance(id), "PARTIAL")
		r.cancel(id)
		for range 5 {
			r.advance(id)
		}
		run := r.run(id)
		wantState(t, run, "CANCELLED")
		dels := r.f.called("agt-dev/conditional-delete")
		for _, d := range dels {
			if !proto.Equal(d.req, dels[0].req) {
				t.Errorf("another request: %v", d.req)
			}
		}
		var kept []string
		for _, k := range run.GetRetained() {
			if k.GetReason() == commonv1.RetentionReason_RETENTION_REASON_REVOCATION_UNCONFIRMED {
				kept = append(kept, k.GetId())
			}
		}
		if confirmed && (len(dels) != 3 || len(run.GetRetained()) != 0) || !confirmed && !slices.Equal(kept, []string{"agt-dev", "drv-agt-dev"}) {
			t.Errorf("confirmed %v: %d deletes, retained %v", confirmed, len(dels), run.GetRetained())
		}
	}
}
