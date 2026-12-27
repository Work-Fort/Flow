// SPDX-License-Identifier: Apache-2.0
package provisioning_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	hivev1 "github.com/Work-Fort/Proto/gen/go/workfort/hive/v1"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Flow/internal/provisioning"
)

const leadStep = "agent-orbit-lead"

// withLead has one agent, which the person chose as a Lead of the project.
func withLead() *flowv1.ProjectChoices {
	return &flowv1.ProjectChoices{TeamId: "team-a", DisplayName: "Orbit", Slug: "orbit",
		Agents: []*flowv1.AgentChoice{{AgentId: "orbit-lead", Name: "orbit-lead", RoleId: "role-lead", IsProjectLead: true}}}
}

// leadHive answers as a Hive that assigns project Leads while supported and
// assigns say so.
type leadHive struct{ supported, assigns bool }

func newLeadRig(t *testing.T) (*rig, *leadHive) {
	r, h := newRig(t), &leadHive{supported: true, assigns: true}
	r.f.edit = func(_ string, req, resp proto.Message) {
		switch a := resp.(type) {
		case *hivev1.PreviewProjectProvisioningResponse:
			a.ProjectLeadAssignmentSupported = h.supported
		case *hivev1.ProvisionAgentResponse:
			a.ProjectLeadAssigned = h.assigns && req.(*hivev1.ProvisionAgentRequest).GetIsProjectLead()
		}
	}
	return r, h
}

func (r *rig) creates() []*hivev1.ProvisionAgentRequest {
	var out []*hivev1.ProvisionAgentRequest
	for _, c := range r.f.called("/v1/provisioning/agents") {
		if q, ok := c.req.(*hivev1.ProvisionAgentRequest); ok {
			out = append(out, q)
		}
	}
	return out
}

func component(p *flowv1.PlanProjectResponse, id string) *flowv1.ComponentPlan {
	i := slices.IndexFunc(p.GetComponents(), func(c *flowv1.ComponentPlan) bool { return c.GetComponentId() == id })
	return p.GetComponents()[i]
}

// Vector lead-assigned-with-agent: only the agent that was chosen, whatever the
// order, the names and the roles.
func TestChosenLeadIsAssigned(t *testing.T) {
	r, _ := newLeadRig(t)
	c := choices()
	c.Agents[0].Name, c.Agents[1].IsProjectLead = "orbit-lead", true
	p := r.plan(c)
	if !p.GetCanStart() || p.GetChoices().GetAgents()[0].GetIsProjectLead() || !p.GetChoices().GetAgents()[1].GetIsProjectLead() {
		t.Fatalf("plan = %v", p)
	}
	asked := r.f.called("/v1/provisioning/preview")[0].req.(*hivev1.PreviewProjectProvisioningRequest).GetAgents()
	if asked[0].GetIsProjectLead() || !asked[1].GetIsProjectLead() {
		t.Errorf("preview asked for %v", asked)
	}
	wantState(t, r.advance(r.start(c)), "SUCCEEDED")
	got := r.creates()
	if len(got) != 2 || got[0].GetIsProjectLead() || !got[1].GetIsProjectLead() || got[1].GetProjectId() != "prj-1" || got[1].GetCanHoldProjectHandle() {
		t.Errorf("agents = %v", got)
	}
	if lead := r.f.called("flow:board")[0].req.(*flowv1.ProvisionWorkflowInstanceRequest).GetInstance().GetLead(); lead != "agt-dev" {
		t.Errorf("the board wakes %q", lead)
	}
}

// Vector lead-older-hive-blocked-in-preview.
func TestPlanWithoutLeadSupport(t *testing.T) {
	r, h := newLeadRig(t)
	h.supported = false
	p := r.plan(withLead())
	a := component(p, leadStep)
	if p.GetCanStart() || a.GetAvailability() != flowv1.ComponentAvailability_COMPONENT_AVAILABILITY_UNSUPPORTED || len(a.GetBlockedReasons()) != 1 ||
		a.GetBlockedReasons()[0].GetCode() != "project_lead_unsupported" || a.GetBlockedReasons()[0].GetField() != "agents.is_project_lead" {
		t.Errorf("agent = %v", a)
	}
	if !p.GetChoices().GetAgents()[0].GetIsProjectLead() {
		t.Error("an ordinary agent is planned instead")
	}
	if !r.plan(choices()).GetCanStart() {
		t.Error("a plan without a Lead is blocked too")
	}
	// Support that ended after the plan counts at the start.
	h.supported = true
	p = r.plan(withLead())
	h.supported = false
	_, _, err := r.Start(ctx, who, &flowv1.StartProjectProvisioningRequest{PlanId: p.GetPlanId(), ClientRequestId: "k"})
	wantCode(t, err, confirm)
	if n := len(r.creates()); n != 0 {
		t.Errorf("%d agents", n)
	}
}

// Vector lead-assignment-needs-own-right: support isn't the person's right.
func TestLeadNeedsItsOwnRight(t *testing.T) {
	r, _ := newLeadRig(t)
	edit := r.f.edit
	r.f.edit = func(path string, req, resp proto.Message) {
		edit(path, req, resp)
		if a, ok := resp.(*hivev1.PreviewProjectProvisioningResponse); ok {
			a.Agents[0] = &hivev1.PlannedAgentReadiness{AgentId: "orbit-lead", BlockedReasons: []*commonv1.BlockedReason{{Code: "missing_right", Field: "agents.is_project_lead"}}}
		}
	}
	p := r.plan(withLead())
	a := component(p, leadStep)
	if p.GetCanStart() || a.GetAvailability() != flowv1.ComponentAvailability_COMPONENT_AVAILABILITY_BLOCKED || a.GetBlockedReasons()[0].GetCode() != "missing_right" {
		t.Errorf("agent = %v", a)
	}

	// The right ended after the start: no agent, and no ordinary one instead.
	r.f.edit = edit
	r.f.before = func(path string, _ proto.Message) error {
		if path == "/v1/provisioning/agents" {
			return provisioning.Errorf(denied, "no")
		}
		return nil
	}
	run := r.advance(r.start(withLead()))
	wantState(t, run, "PARTIAL")
	if s := step(run, leadStep); s.GetError().GetCode() != denied || len(s.GetResources()) != 0 {
		t.Errorf("step = %v", s)
	}
	for _, q := range r.creates() {
		if !q.GetIsProjectLead() {
			t.Errorf("asked for an ordinary agent: %v", q)
		}
	}
}

// Vector lead-older-hive-ignores-assignment: Hive was rolled back between the
// check and the creation. The ordinary agent is no finished step, and is removed.
func TestIgnoredLeadIsNoSuccess(t *testing.T) {
	r, h := newLeadRig(t)
	h.assigns = false
	id := r.start(withLead())
	run := r.advance(id)
	wantState(t, run, "PARTIAL")
	s := step(run, leadStep)
	if s.GetState() != commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_FAILED_PERMANENT || s.GetError().GetCode() != unavailable || len(s.GetResources()) != 1 {
		t.Errorf("step = %v", s)
	}
	if n := len(r.f.called("/runtime")); n != 0 || len(r.creates()) != 1 {
		t.Errorf("%d runtimes, %d creates", n, len(r.creates()))
	}
	run = r.cancel(id)
	wantState(t, run, "CANCELLED")
	if len(r.f.called("/agents/orbit-lead/conditional-delete")) != 1 || len(r.f.called("/projects/prj-1/conditional-delete")) != 1 || len(run.GetRetained()) != 0 {
		t.Errorf("retained = %v", run.GetRetained())
	}
}

// Hive is asked right before the creation, too: rolled back after the start, it
// never gets the flag that it would ignore.
func TestLeadSupportIsCheckedBeforeTheCreation(t *testing.T) {
	for name, tc := range map[string]struct {
		err   error // of the preview; nil: it answers without support
		state string
	}{
		"rolled back":        {nil, "FAILED_PERMANENT"},
		"without the route":  {provisioning.ErrUnsupported, "FAILED_PERMANENT"},
		"no answer":          {provisioning.ErrNoAnswer, "FAILED_RETRYABLE"},
		"refused by its own": {provisioning.Errorf(denied, "no"), "FAILED_RETRYABLE"},
	} {
		t.Run(name, func(t *testing.T) {
			r, h := newLeadRig(t)
			id := r.start(withLead())
			broken := true
			h.supported = tc.err != nil
			r.f.before = func(path string, _ proto.Message) error {
				if broken && path == "/v1/provisioning/preview" {
					return tc.err
				}
				return nil
			}
			run := r.advance(id)
			s := step(run, leadStep)
			if got := strings.TrimPrefix(s.GetState().String(), "PROVISIONING_STEP_STATE_"); got != tc.state || len(r.creates()) != 0 {
				t.Fatalf("step = %v, %d creates", s, len(r.creates()))
			}
			if tc.state != "FAILED_RETRYABLE" {
				return
			}
			broken = false
			if _, err := r.Retry(ctx, who, id, leadStep, &flowv1.RetryProjectStepRequest{IdempotencyKey: "k"}); err != nil {
				t.Fatal(err)
			}
			wantState(t, r.advance(id), "SUCCEEDED")
		})
	}
}

// Vector lead-replay-restores-nothing, on Flow's side: a lost answer is asked for
// with the same request and key, and the run doesn't claim who is a Lead now.
func TestReplayedLeadIsTheSameRequest(t *testing.T) {
	r, h := newLeadRig(t)
	id := r.start(withLead())
	r.f.lose = "/v1/provisioning/agents"
	h.supported = true
	r.f.before = func(path string, _ proto.Message) error {
		if path == "/v1/provisioning/agents" {
			h.supported = false // rolled back while the answer is open
		}
		return nil
	}
	run := r.advance(id)
	if s := step(run, leadStep); s.GetError().GetCode() != unknown || len(r.creates()) != 1 {
		t.Fatalf("with an older Hive: step = %v, %d creates", s, len(r.creates()))
	}
	r.f.before, h.supported = nil, true
	run = r.advance(id)
	wantState(t, run, "SUCCEEDED")
	got := r.creates()
	if len(got) != 2 || !proto.Equal(got[0], got[1]) || !got[1].GetIsProjectLead() {
		t.Errorf("creates = %v", got)
	}
}

// A lost answer that Hive can't be asked for any more is reported, not guessed.
func TestCancelWithAnUnknownLead(t *testing.T) {
	r, h := newLeadRig(t)
	id := r.start(withLead())
	r.f.lose = "/v1/provisioning/agents"
	r.f.before = func(path string, _ proto.Message) error {
		if path == "/v1/provisioning/agents" {
			h.supported = false
		}
		return nil
	}
	r.advance(id)
	run := r.cancel(id)
	wantState(t, run, "CANCELLED")
	kept := map[string]commonv1.RetentionReason{}
	for _, k := range run.GetRetained() {
		kept[k.GetName()] = k.GetReason()
	}
	if len(r.creates()) != 1 || kept["orbit-lead"] != commonv1.RetentionReason_RETENTION_REASON_OUTCOME_UNKNOWN || len(kept) != 2 {
		t.Errorf("%d creates, retained = %v", len(r.creates()), run.GetRetained())
	}
}

// Another choice of Leads is another plan and another request.
func TestLeadIsPartOfThePlan(t *testing.T) {
	plain := withLead()
	plain.Agents[0].IsProjectLead = false
	a, errA := provisioning.Fingerprint(withLead())
	b, errB := provisioning.Fingerprint(plain)
	if err := errors.Join(errA, errB); err != nil || a == b {
		t.Errorf("fingerprints %s and %s, %v", a, b, err)
	}
}

// Vectors lead-cleanup-same-run and lead-cleanup-kept-after-edit: the agent goes
// before the project, and Hive's refusal keeps a project whose Leads were edited.
func TestCancelWithALead(t *testing.T) {
	for _, edited := range []bool{false, true} {
		r, _ := newLeadRig(t)
		r.f.before = func(path string, _ proto.Message) error {
			switch {
			case strings.HasSuffix(path, "/runtime"):
				return provisioning.Errorf(denied, "no")
			case strings.HasSuffix(path, "/projects/prj-1/conditional-delete") && (edited || len(r.f.called("/agents/orbit-lead/conditional-delete")) == 0):
				return provisioning.Errorf(inUse, "it has or had a Lead")
			}
			return nil
		}
		id := r.start(withLead())
		r.advance(id)
		run := r.cancel(id)
		wantState(t, run, "CANCELLED")
		if n := len(r.f.called("/projects/prj-1/conditional-delete")); n != 1 {
			t.Errorf("edited %v: %d deletes of the project", edited, n)
		}
		kept := run.GetRetained()
		if edited != (len(kept) == 1) || edited && (kept[0].GetId() != "prj-1" || kept[0].GetReason() != commonv1.RetentionReason_RETENTION_REASON_IN_USE) {
			t.Errorf("edited %v: retained = %v", edited, kept)
		}
	}
}
