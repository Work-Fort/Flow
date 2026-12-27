// SPDX-License-Identifier: Apache-2.0
package publication_test

import (
	"errors"
	"fmt"
	"testing"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/workflow"
)

func (e *env) publication() *flowv1.WorkItemPublication {
	e.t.Helper()
	p, _, err := e.store.GetItemPublication(e.t.Context(), "wi-1")
	e.must(err)
	return p
}

// Standing consent is for the Leads of this project. The Lead of the instance,
// the role of the gate and another project's Lead don't stand in for one, and a
// person needs no assignment.
func TestOnlyLeadsOfTheProjectPublish(t *testing.T) {
	lead := workflow.ActionActor{Issuer: lead.Issuer, Subject: "agt-lead"} // the Lead of the instance
	for _, tc := range []struct {
		name           string
		leads, sibling []string
		err            error
		actor          workflow.ActionActor
		want           error
	}{
		{name: "a Lead", leads: []string{"other", "agt-lead"}, actor: lead},
		{name: "a Lead of the sibling project", leads: []string{"other"}, sibling: []string{"agt-lead"}, actor: lead, want: domain.ErrNotProjectLead},
		{name: "a project without Leads, or an older Hive", actor: lead, want: domain.ErrNotProjectLead},
		{name: "Hive is down", leads: []string{"agt-lead"}, err: errors.New("down"), actor: lead, want: domain.ErrLeadUnknown},
		{name: "a person", actor: person},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, svc, _ := gateEnv(t, byLead, "")
			e.allowGate(byLead)
			e.dir.leads, e.dir.sibling, e.dir.err = tc.leads, tc.sibling, tc.err
			_, err := approve(svc, &tc.actor, tc.actor.Subject)
			if !errors.Is(err, tc.want) || tc.want == nil && err != nil || (len(e.c.pushes) == 1) != (tc.want == nil) {
				t.Errorf("err = %v, want %v, pushes = %v", err, tc.want, e.c.pushes)
			}
		})
	}
}

// An approval that waits counts only while its Lead is one.
func TestLeadRemovedAfterTheApproval(t *testing.T) {
	e := newEnv(t, byLead, upstream, true)
	_, err := e.svc.Approve(t.Context(), lead, change)
	e.must(err)

	// Hive goes down before the team is read, and after that.
	e.dir.err = errors.New("down")
	for later := range 2 {
		e.dir.failAt = e.dir.asked + 1 + later
		_, err := e.svc.Publish(t.Context(), "wi-1")
		if err == nil || later == 1 && !errors.Is(err, domain.ErrLeadUnknown) || len(e.c.pushes) != 0 {
			t.Fatalf("without Hive: %v, pushes %v", err, e.c.pushes)
		}
		if p := e.publication(); p.GetApproval() == nil {
			t.Fatalf("an outage used the approval up: %v", p)
		}
	}

	e.dir.err, e.dir.leads = nil, nil
	p, err := e.svc.Publish(t.Context(), "wi-1")
	e.must(err)
	if p.State != waiting || p.Approval != nil || len(e.c.pushes) != 0 {
		t.Fatalf("publication = %v, pushes %v", p, e.c.pushes)
	}
	// Assigned again, the Lead has to approve again.
	e.dir.leads = []string{"lead-1"}
	if p, err := e.svc.Publish(t.Context(), "wi-1"); err != nil || len(e.c.pushes) != 0 {
		t.Fatalf("the old approval came back: %v, %v", p, err)
	}
	if p := e.publish(lead, change); p.State != prOpen {
		t.Fatalf("publication = %v", p)
	}
}

func TestLeadRemovedBetweenPushAndPR(t *testing.T) {
	e := newEnv(t, byLead, upstream, true)
	e.c.onPush = func() error { e.dir.leads = nil; return nil }
	if p := e.publish(lead, change); p.State != notOpened || p.PublishedSha != sha1 || len(e.c.prs) != 0 {
		t.Fatalf("publication = %v, %d pull requests", p, len(e.c.prs))
	}
	e.c.onPush = nil
	if err := e.svc.UpdateText(t.Context(), lead, "wi-1", "Title", "Body"); err == nil || len(e.c.texts) != 0 {
		t.Errorf("text: %v", err)
	}
	// A person takes over.
	if p := e.publish(person, change); p.State != prOpen || e.c.prs[0].Context.ActorSubject != "person-1" {
		t.Errorf("publication = %v", p)
	}
}

// The background job repeats a lost request only in the name of somebody who is
// still a Lead.
func TestQueuedPublicationChecksTheLead(t *testing.T) {
	e := newEnv(t, byLead, upstream, true)
	e.c.onPR = func() error { return fmt.Errorf("%w: connection reset", domain.ErrOutcomeUnknown) }
	if p := e.publish(lead, change); p.State != unknown {
		t.Fatalf("publication = %v", p)
	}
	e.c.onPR = nil
	for name, set := range map[string]func(){
		"removed":      func() { e.dir.leads, e.dir.err = nil, nil },
		"Hive is down": func() { e.dir.leads, e.dir.err = []string{"lead-1"}, errors.New("down") },
	} {
		set()
		asked := e.dir.asked
		e.svc.RunOnce(t.Context())
		if p := e.publication(); len(e.c.prs) != 1 || p.State != unknown || e.dir.asked == asked {
			t.Fatalf("%s: publication = %v, %d calls", name, p, len(e.c.prs))
		}
	}
	e.dir.leads, e.dir.err = []string{"lead-1"}, nil
	e.svc.RunOnce(t.Context())
	if p := e.publication(); p.State != prOpen || len(e.c.prs) != 2 {
		t.Fatalf("publication = %v, %d calls", p, len(e.c.prs))
	}
}

func TestLeadRemovedBeforeATextChange(t *testing.T) {
	e := newEnv(t, byLead, upstream, true)
	e.publish(lead, change)
	for _, want := range []error{domain.ErrNotProjectLead, domain.ErrLeadUnknown} {
		if e.dir.leads = nil; want == domain.ErrLeadUnknown {
			e.dir.leads, e.dir.err, e.dir.failAt = []string{"lead-1"}, errors.New("down"), e.dir.asked+2
		}
		if err := e.svc.UpdateText(t.Context(), lead, "wi-1", "Title", "Body"); !errors.Is(err, want) || len(e.c.texts) != 0 {
			t.Errorf("err = %v, want %v, %d texts", err, want, len(e.c.texts))
		}
	}
	e.dir.err = nil
	e.must(e.svc.UpdateText(t.Context(), person, "wi-1", "Title", "Body"))
}
