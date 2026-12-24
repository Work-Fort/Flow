// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"errors"
	"sync"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// move moves an instance from where it is now.
func (p *plan) move(id, team, project string) error {
	p.t.Helper()
	inst, err := p.s.GetInstance(p.ctx, id)
	must(p.t, err)
	inst.Move = &domain.InstanceMove{FromTeamID: inst.TeamID, FromProjectID: inst.ProjectID, TeamID: team, ProjectID: project}
	return p.s.UpdateInstance(p.ctx, inst)
}

func (p *plan) wantScope(id, team, project string) {
	p.t.Helper()
	inst, err := p.s.GetInstance(p.ctx, id)
	must(p.t, err)
	wantEq(p.t, "team and project", [2]string{inst.TeamID, inst.ProjectID}, [2]string{team, project})
}

func testInstanceMove(t *testing.T, p *plan) {
	stale, err := p.s.GetInstance(p.ctx, "insA")
	must(t, err)

	must(t, p.move("insA", "t2", "prjB"))
	p.wantScope("insA", "t2", "prjB")

	// Without Move, team and project are ignored: a stale writer reverts nothing.
	stale.Name = "renamed"
	must(t, p.s.UpdateInstance(p.ctx, stale))
	p.wantScope("insA", "t2", "prjB")
	// A move from where the instance no longer is changes nothing at all.
	stale.Name = "renamed again"
	stale.Move = &domain.InstanceMove{FromTeamID: "t1", FromProjectID: "prjA", TeamID: "t3", ProjectID: "prjA"}
	wantErr(t, p.s.UpdateInstance(p.ctx, stale), domain.ErrStaleWrite)
	p.wantScope("insA", "t2", "prjB")
	got, err := p.s.GetInstance(p.ctx, "insA")
	must(t, err)
	wantEq(t, "name", got.Name, "renamed")

	must(t, p.move("insA", "t2", ""))
	p.wantScope("insA", "t2", "")
	list, err := p.s.ListInstancesByProject(p.ctx, "prjA")
	must(t, err)
	wantEq(t, "instances of prjA", len(list), 0)

	missing := &domain.WorkflowInstance{ID: "ins_missing", Name: "x", Status: domain.InstanceStatusActive, Move: &domain.InstanceMove{TeamID: "t"}}
	wantErr(t, p.s.UpdateInstance(p.ctx, missing), domain.ErrNotFound)
}

func testInstanceMoveBlocked(t *testing.T, p *plan) {
	team := p.milestone("tm", domain.MilestoneScopeTeam, "t1", domain.MilestoneStatusActive)
	project := p.milestone("pr", domain.MilestoneScopeProject, "prjA", "")
	org := p.milestone("org", domain.MilestoneScopeOrg, "", "")
	inTeam := p.item("insA", team.ID, "")
	inProject := p.item("insA", project.ID, "")
	p.item("insA", org.ID, "")
	p.item("insA", "", "")
	p.item("insB", team.ID, "") // another instance's item doesn't count

	blocked := func(err error, want ...string) {
		t.Helper()
		wantErr(t, err, domain.ErrInvalidState)
		var be *domain.MoveBlockedError
		if !errors.As(err, &be) {
			t.Fatalf("err = %v, want a MoveBlockedError", err)
		}
		got := []string{}
		for _, b := range be.Items {
			got = append(got, b.ItemID+" "+b.MilestoneKey)
		}
		wantEq(t, "blocking items", got, want)
		p.wantScope("insA", "t1", "prjA")
	}
	blocked(p.move("insA", "t2", "prjB"), inProject.ID+" pr", inTeam.ID+" tm")
	blocked(p.move("insA", "t2", "prjA"), inTeam.ID+" tm")
	blocked(p.move("insA", "t1", ""), inProject.ID+" pr")

	// Finished items stay in the old milestone and block nothing.
	inTeam.CurrentStepID = "stp_m_done"
	must(t, p.s.UpdateWorkItem(p.ctx, inTeam))
	none := ""
	_, err := p.s.PlaceWorkItem(p.ctx, inProject.ID, &domain.WorkItemPlacement{MilestoneID: &none})
	must(t, err)
	must(t, p.move("insA", "t2", "prjB"))
	p.wantScope("insA", "t2", "prjB")
	got, err := p.s.GetWorkItem(p.ctx, inTeam.ID)
	must(t, err)
	wantEq(t, "milestone of the finished item", got.MilestoneID, team.ID)
}

// testInstanceMoveConcurrent moves an instance while one of its items is put
// in a milestone of its team: only one of the two may win.
func testInstanceMoveConcurrent(t *testing.T, p *plan) {
	team := p.milestone("tm", domain.MilestoneScopeTeam, "t1", domain.MilestoneStatusActive)
	w := p.item("insA", "", "")
	none := ""
	for range 25 {
		var moveErr, placeErr error
		var wg sync.WaitGroup
		wg.Go(func() {
			moveErr = p.s.UpdateInstance(p.ctx, &domain.WorkflowInstance{ID: "insA", Name: "insA", Status: domain.InstanceStatusActive,
				Move: &domain.InstanceMove{FromTeamID: "t1", FromProjectID: "prjA", TeamID: "t2", ProjectID: "prjA"}})
		})
		wg.Go(func() {
			_, placeErr = p.s.PlaceWorkItem(p.ctx, w.ID, &domain.WorkItemPlacement{MilestoneID: &team.ID})
		})
		wg.Wait()
		switch {
		case moveErr == nil:
			wantErr(t, placeErr, domain.ErrValidation)
			must(t, p.move("insA", "t1", "prjA"))
		case placeErr == nil:
			wantErr(t, moveErr, domain.ErrInvalidState)
			_, err := p.s.PlaceWorkItem(p.ctx, w.ID, &domain.WorkItemPlacement{MilestoneID: &none})
			must(t, err)
		default:
			t.Fatalf("both failed: move %v, place %v", moveErr, placeErr)
		}
	}
}
