// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunMilestones runs the MilestoneStore contract tests against a fresh, empty
// store per subtest.
func RunMilestones(t *testing.T, open func(t *testing.T) domain.Store) {
	t.Run("CreateAndList", func(t *testing.T) { testMilestoneCreateList(t, newPlan(t, open(t))) })
	t.Run("Activate", func(t *testing.T) { testMilestoneActivate(t, newPlan(t, open(t))) })
	t.Run("Reorder", func(t *testing.T) { testMilestoneReorder(t, newPlan(t, open(t))) })
	t.Run("ConcurrentReorder", func(t *testing.T) { testMilestoneConcurrentReorder(t, newPlan(t, open(t))) })
	t.Run("UpdateAndDelete", func(t *testing.T) { testMilestoneUpdateDelete(t, newPlan(t, open(t))) })
	t.Run("CompleteCarryOver", func(t *testing.T) { testMilestoneComplete(t, open) })
	t.Run("CompletePromote", func(t *testing.T) { testMilestonePromote(t, open) })
	t.Run("ScopeMembership", func(t *testing.T) { testMilestoneScopes(t, newPlan(t, open(t))) })
	t.Run("IceboxAndRanks", func(t *testing.T) { testIceboxAndRanks(t, newPlan(t, open(t))) })
	t.Run("Stack", func(t *testing.T) { testStack(t, newPlan(t, open(t))) })
	t.Run("ConcurrentScopeWrites", func(t *testing.T) { testMilestoneConcurrentScopeWrites(t, newPlan(t, open(t))) })
	t.Run("InstanceIsolatedRanks", func(t *testing.T) { testInstanceIsolatedRanks(t, newPlan(t, open(t))) })
	t.Run("AtomicPlacement", func(t *testing.T) { testAtomicPlacement(t, newPlan(t, open(t))) })
	t.Run("Links", func(t *testing.T) { testMilestoneLinks(t, newPlan(t, open(t))) })
	t.Run("InstanceMove", func(t *testing.T) { testInstanceMove(t, newPlan(t, open(t))) })
	t.Run("InstanceMoveBlocked", func(t *testing.T) { testInstanceMoveBlocked(t, newPlan(t, open(t))) })
	t.Run("InstanceMoveConcurrent", func(t *testing.T) { testInstanceMoveConcurrent(t, newPlan(t, open(t))) })
	t.Run("ConcurrentLinks", func(t *testing.T) { testMilestoneConcurrentLinks(t, newPlan(t, open(t))) })
}

// plan is a store with a two-step template (todo -> done) and three
// instances: insA (team t1, project prjA), insB (team t1, project prjB) and
// insC (team t2, no project).
type plan struct {
	t   *testing.T
	s   domain.Store
	ctx context.Context
	n   int
}

func newPlan(t *testing.T, s domain.Store) *plan {
	t.Helper()
	ctx := context.Background()
	p := &plan{t: t, s: s, ctx: ctx}
	must(t, s.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc_m", Name: "voc-m"}))
	for _, id := range []string{"prjA", "prjB"} {
		must(t, s.CreateProject(ctx, &domain.Project{ID: id, Name: id, ChannelName: "#" + id, VocabularyID: "voc_m"}))
	}
	must(t, s.CreateTemplate(ctx, &domain.WorkflowTemplate{
		ID: "tpl_m", Name: "m", Version: 1,
		Steps: []domain.Step{
			{ID: "stp_m_todo", TemplateID: "tpl_m", Key: "todo", Name: "Todo", Type: domain.StepTypeTask, Position: 0},
			{ID: "stp_m_done", TemplateID: "tpl_m", Key: "done", Name: "Done", Type: domain.StepTypeTask, Position: 1},
		},
		Transitions: []domain.Transition{{ID: "trn_m_finish", TemplateID: "tpl_m", Key: "finish", Name: "Finish",
			FromStepID: "stp_m_todo", ToStepID: "stp_m_done"}},
	}))
	for _, in := range []struct{ id, team, project string }{{"insA", "t1", "prjA"}, {"insB", "t1", "prjB"}, {"insC", "t2", ""}} {
		must(t, s.CreateInstance(ctx, &domain.WorkflowInstance{ID: in.id, TemplateID: "tpl_m", TemplateVersion: 1,
			TeamID: in.team, ProjectID: in.project, Name: in.id, Status: domain.InstanceStatusActive}))
	}
	return p
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (p *plan) milestone(key string, scope domain.MilestoneScopeType, scopeID string, status domain.MilestoneStatus) *domain.Milestone {
	p.t.Helper()
	m := &domain.Milestone{Key: key, Name: "M " + key, ScopeType: scope, ScopeID: scopeID, Status: status}
	must(p.t, p.s.CreateMilestone(p.ctx, m))
	return m
}

func (p *plan) item(inst, milestoneID string, bucket domain.Bucket) *domain.WorkItem {
	p.t.Helper()
	p.n++
	w := &domain.WorkItem{ID: "wi_" + string(rune('a'+p.n-1)) + inst, InstanceID: inst, Title: "item", CurrentStepID: "stp_m_todo",
		MilestoneID: milestoneID, Bucket: bucket}
	must(p.t, p.s.CreateWorkItem(p.ctx, w))
	got, err := p.s.GetWorkItem(p.ctx, w.ID)
	must(p.t, err)
	return got
}

// order returns "key@position" of the milestones of a scope and status.
func (p *plan) order(scope domain.MilestoneScopeType, scopeID string, status domain.MilestoneStatus) []string {
	p.t.Helper()
	list, err := p.s.ListMilestones(p.ctx, domain.MilestoneFilter{ScopeType: scope, ScopeID: scopeID, Status: status})
	must(p.t, err)
	out := []string{}
	for i, m := range list {
		if m.Status != domain.MilestoneStatusCompleted && m.Position != i+1 {
			p.t.Fatalf("%s has position %d at index %d", m.Key, m.Position, i)
		}
		out = append(out, m.Key)
	}
	return out
}

func (p *plan) ids(items []*domain.WorkItem) []string {
	out := []string{}
	for _, w := range items {
		out = append(out, w.ID)
	}
	return out
}

func wantEq[T any](t *testing.T, what string, got, want T) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s = %v, want %v", what, got, want)
	}
}

func wantErr(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("err = %v, want %v", err, target)
	}
}

func testMilestoneCreateList(t *testing.T, p *plan) {
	a := p.milestone("a", domain.MilestoneScopeProject, "prjA", domain.MilestoneStatusActive)
	b := p.milestone("b", domain.MilestoneScopeProject, "prjA", domain.MilestoneStatusActive)
	p.milestone("c", domain.MilestoneScopeProject, "prjA", "")
	o := p.milestone("o", domain.MilestoneScopeOrg, "", "")
	wantEq(t, "positions", []int{a.Position, b.Position, o.Position}, []int{1, 2, 1})
	wantEq(t, "org scope", o.ScopeID, domain.DefaultOrgScopeID)
	wantEq(t, "active", p.order(domain.MilestoneScopeProject, "prjA", domain.MilestoneStatusActive), []string{"a", "b"})
	wantEq(t, "planned", p.order(domain.MilestoneScopeProject, "prjA", domain.MilestoneStatusPlanned), []string{"c"})
	all, err := p.s.ListMilestones(p.ctx, domain.MilestoneFilter{})
	must(t, err)
	if len(all) != 4 || all[0].Status != domain.MilestoneStatusActive || all[3].Status != domain.MilestoneStatusPlanned {
		t.Fatalf("list order wrong: %+v", all)
	}
	err = p.s.CreateMilestone(p.ctx, &domain.Milestone{Key: "a", Name: "dup", ScopeType: domain.MilestoneScopeProject, ScopeID: "prjA"})
	wantErr(t, err, domain.ErrAlreadyExists)
	// The same key in another scope is fine.
	p.milestone("a", domain.MilestoneScopeProject, "prjB", "")
	err = p.s.CreateMilestone(p.ctx, &domain.Milestone{Key: "x", Name: "x", ScopeType: "galaxy", ScopeID: "1"})
	wantErr(t, err, domain.ErrValidation)
	err = p.s.CreateMilestone(p.ctx, &domain.Milestone{Key: "x", Name: "x", ScopeType: domain.MilestoneScopeOrg, ScopeID: "other"})
	wantErr(t, err, domain.ErrValidation)
}

func testMilestoneActivate(t *testing.T, p *plan) {
	scope := func() ([]string, []string) {
		return p.order(domain.MilestoneScopeTeam, "t1", domain.MilestoneStatusActive), p.order(domain.MilestoneScopeTeam, "t1", domain.MilestoneStatusPlanned)
	}
	for _, k := range []string{"a", "b", "c", "d", "e"} {
		p.milestone(k, domain.MilestoneScopeTeam, "t1", "")
	}
	ms, _ := p.s.ListMilestones(p.ctx, domain.MilestoneFilter{ScopeType: domain.MilestoneScopeTeam})
	id := map[string]string{}
	for _, m := range ms {
		id[m.Key] = m.ID
	}
	// Append (default) without demoting anything.
	m, err := p.s.ActivateMilestone(p.ctx, id["b"], 0)
	must(t, err)
	wantEq(t, "b", [2]any{m.Status, m.Position}, [2]any{domain.MilestoneStatusActive, 1})
	_, err = p.s.ActivateMilestone(p.ctx, id["d"], 0)
	must(t, err)
	a, pl := scope()
	wantEq(t, "active", a, []string{"b", "d"})
	wantEq(t, "planned compacted", pl, []string{"a", "c", "e"})
	// Explicit position shifts the others down.
	_, err = p.s.ActivateMilestone(p.ctx, id["e"], 1)
	must(t, err)
	_, err = p.s.ActivateMilestone(p.ctx, id["a"], 2)
	must(t, err)
	a, pl = scope()
	wantEq(t, "active", a, []string{"e", "a", "b", "d"})
	wantEq(t, "planned", pl, []string{"c"})
	// Positions past the end are clamped; re-activating moves.
	_, err = p.s.ActivateMilestone(p.ctx, id["c"], 99)
	must(t, err)
	_, err = p.s.ActivateMilestone(p.ctx, id["c"], 1)
	must(t, err)
	a, _ = scope()
	wantEq(t, "active", a, []string{"c", "e", "a", "b", "d"})
	_, err = p.s.ActivateMilestone(p.ctx, "mst_none", 0)
	wantErr(t, err, domain.ErrNotFound)
}

func testMilestoneReorder(t *testing.T, p *plan) {
	var ids []string
	for _, k := range []string{"a", "b", "c", "d"} {
		ids = append(ids, p.milestone(k, domain.MilestoneScopeProject, "prjA", domain.MilestoneStatusActive).ID)
	}
	_, err := p.s.ReorderMilestones(p.ctx, domain.MilestoneScopeProject, "prjA", "", []string{ids[3], ids[2], ids[1], ids[0]})
	must(t, err)
	wantEq(t, "reversed", p.order(domain.MilestoneScopeProject, "prjA", domain.MilestoneStatusActive), []string{"d", "c", "b", "a"})
	_, err = p.s.ReorderMilestones(p.ctx, domain.MilestoneScopeProject, "prjA", domain.MilestoneStatusActive, []string{ids[1], ids[3], ids[0], ids[2]})
	must(t, err)
	wantEq(t, "shuffled", p.order(domain.MilestoneScopeProject, "prjA", domain.MilestoneStatusActive), []string{"b", "d", "a", "c"})
	_, err = p.s.ReorderMilestones(p.ctx, domain.MilestoneScopeProject, "prjA", domain.MilestoneStatusActive, ids[:3])
	wantErr(t, err, domain.ErrValidation)
	_, err = p.s.ReorderMilestones(p.ctx, domain.MilestoneScopeProject, "prjA", domain.MilestoneStatusActive, []string{ids[0], ids[0], ids[1], ids[2]})
	wantErr(t, err, domain.ErrValidation)
	_, err = p.s.ReorderMilestones(p.ctx, domain.MilestoneScopeProject, "prjA", domain.MilestoneStatusCompleted, ids)
	wantErr(t, err, domain.ErrValidation)
}

func testMilestoneConcurrentReorder(t *testing.T, p *plan) {
	var ids []string
	for _, k := range []string{"a", "b", "c"} {
		ids = append(ids, p.milestone(k, domain.MilestoneScopeOrg, "", domain.MilestoneStatusActive).ID)
	}
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Go(func() {
			order := []string{ids[i%3], ids[(i+1)%3], ids[(i+2)%3]}
			_, errs[i] = p.s.ReorderMilestones(p.ctx, domain.MilestoneScopeOrg, "", domain.MilestoneStatusActive, order)
		})
	}
	wg.Wait()
	must(t, errors.Join(errs...))
	if got := p.order(domain.MilestoneScopeOrg, domain.DefaultOrgScopeID, domain.MilestoneStatusActive); len(got) != 3 {
		t.Fatalf("active = %v", got)
	}
}

func testMilestoneUpdateDelete(t *testing.T, p *plan) {
	a := p.milestone("a", domain.MilestoneScopeProject, "prjA", "")
	b := p.milestone("b", domain.MilestoneScopeProject, "prjA", "")
	c := p.milestone("c", domain.MilestoneScopeProject, "prjA", "")
	name, key := "Renamed", "a2"
	m, err := p.s.UpdateMilestone(p.ctx, a.ID, &domain.MilestonePatch{Name: &name, Key: &key})
	must(t, err)
	wantEq(t, "updated", [2]string{m.Name, m.Key}, [2]string{"Renamed", "a2"})
	dup := "b"
	_, err = p.s.UpdateMilestone(p.ctx, a.ID, &domain.MilestonePatch{Key: &dup})
	wantErr(t, err, domain.ErrAlreadyExists)
	w1 := p.item("insA", b.ID, "")
	w2 := p.item("insA", b.ID, "")
	before := p.item("insA", "", "")
	must(t, p.s.DeleteMilestone(p.ctx, b.ID))
	wantEq(t, "compacted", p.order(domain.MilestoneScopeProject, "prjA", domain.MilestoneStatusPlanned), []string{"a2", "c"})
	_, err = p.s.GetMilestone(p.ctx, b.ID)
	wantErr(t, err, domain.ErrNotFound)
	got, err := p.s.ListWorkItemsStacked(p.ctx, domain.WorkItemFilter{InstanceID: "insA", Horizon: domain.HorizonUnassigned})
	must(t, err)
	wantEq(t, "unassigned after delete", p.ids(got), []string{before.ID, w1.ID, w2.ID})
	wantErr(t, p.s.DeleteMilestone(p.ctx, b.ID), domain.ErrNotFound)
	_ = c
}

func testMilestoneComplete(t *testing.T, open func(t *testing.T) domain.Store) {
	t.Run("ToNextActive", func(t *testing.T) {
		p := newPlan(t, open(t))
		a := p.milestone("a", domain.MilestoneScopeProject, "prjA", domain.MilestoneStatusActive)
		b := p.milestone("b", domain.MilestoneScopeProject, "prjA", domain.MilestoneStatusActive)
		c := p.milestone("c", domain.MilestoneScopeProject, "prjA", domain.MilestoneStatusActive)
		open1, done, open2 := p.item("insA", a.ID, ""), p.item("insA", a.ID, ""), p.item("insA", a.ID, "")
		ice := p.item("insA", "", domain.BucketIcebox)
		bOld := p.item("insA", b.ID, "")
		done.CurrentStepID = "stp_m_done"
		must(t, p.s.UpdateWorkItem(p.ctx, done))
		// Reverse the open items' order to check that it is kept.
		r := int64(-5)
		_, err := p.s.PlaceWorkItem(p.ctx, open2.ID, &domain.WorkItemPlacement{Rank: &r})
		must(t, err)

		res, err := p.s.CompleteMilestone(p.ctx, a.ID, domain.CompleteMilestoneRequest{})
		must(t, err)
		wantEq(t, "carried", [3]any{res.CarryOverMilestoneID, res.CarriedItems, res.PromotedMilestoneID}, [3]any{b.ID, 2, ""})
		if res.Milestone.Status != domain.MilestoneStatusCompleted || res.Milestone.CompletedAt == nil {
			t.Fatalf("milestone = %+v", res.Milestone)
		}
		wantEq(t, "active", p.order(domain.MilestoneScopeProject, "prjA", domain.MilestoneStatusActive), []string{"b", "c"})
		items, err := p.s.ListMilestoneItems(p.ctx, b.ID, false)
		must(t, err)
		wantEq(t, "b items", p.ids(items), []string{open2.ID, open1.ID, bOld.ID})
		left, err := p.s.ListMilestoneItems(p.ctx, a.ID, false)
		must(t, err)
		wantEq(t, "a items", p.ids(left), []string{done.ID})
		gotIce, _ := p.s.GetWorkItem(p.ctx, ice.ID)
		wantEq(t, "icebox untouched", [2]any{gotIce.Bucket, gotIce.MilestoneID}, [2]any{domain.BucketIcebox, ""})
		_, err = p.s.CompleteMilestone(p.ctx, a.ID, domain.CompleteMilestoneRequest{})
		wantErr(t, err, domain.ErrInvalidState)
		_ = c
	})
	t.Run("ToNextPlanned", func(t *testing.T) {
		p := newPlan(t, open(t))
		a := p.milestone("a", domain.MilestoneScopeTeam, "t1", domain.MilestoneStatusActive)
		b := p.milestone("b", domain.MilestoneScopeTeam, "t1", "")
		w := p.item("insB", a.ID, "")
		res, err := p.s.CompleteMilestone(p.ctx, a.ID, domain.CompleteMilestoneRequest{})
		must(t, err)
		// No active milestone remains: b is promoted by default.
		wantEq(t, "result", [3]any{res.CarryOverMilestoneID, res.CarriedItems, res.PromotedMilestoneID}, [3]any{b.ID, 1, b.ID})
		wantEq(t, "active", p.order(domain.MilestoneScopeTeam, "t1", domain.MilestoneStatusActive), []string{"b"})
		got, _ := p.s.GetWorkItem(p.ctx, w.ID)
		wantEq(t, "item", got.MilestoneID, b.ID)
	})
	t.Run("ToUnassigned", func(t *testing.T) {
		p := newPlan(t, open(t))
		a := p.milestone("a", domain.MilestoneScopeOrg, "", domain.MilestoneStatusActive)
		u := p.item("insC", "", "")
		w1, w2 := p.item("insC", a.ID, ""), p.item("insA", a.ID, "")
		res, err := p.s.CompleteMilestone(p.ctx, a.ID, domain.CompleteMilestoneRequest{})
		must(t, err)
		wantEq(t, "result", [2]any{res.CarryOverMilestoneID, res.CarriedItems}, [2]any{"", 2})
		got, err := p.s.ListWorkItemsStacked(p.ctx, domain.WorkItemFilter{InstanceID: "insC"})
		must(t, err)
		wantEq(t, "unassigned top", p.ids(got), []string{w1.ID, u.ID})
		_ = w2
	})
	t.Run("ExplicitTarget", func(t *testing.T) {
		p := newPlan(t, open(t))
		a := p.milestone("a", domain.MilestoneScopeTeam, "t1", domain.MilestoneStatusActive)
		p.milestone("b", domain.MilestoneScopeTeam, "t1", domain.MilestoneStatusActive)
		org := p.milestone("o", domain.MilestoneScopeOrg, "", "")
		prjB := p.milestone("pb", domain.MilestoneScopeProject, "prjB", "")
		p.item("insA", a.ID, "")
		p.item("insB", a.ID, "")
		_, err := p.s.CompleteMilestone(p.ctx, a.ID, domain.CompleteMilestoneRequest{CarryOverMilestoneID: prjB.ID})
		wantErr(t, err, domain.ErrValidation) // insA is not in prjB
		_, err = p.s.CompleteMilestone(p.ctx, a.ID, domain.CompleteMilestoneRequest{CarryOverMilestoneID: a.ID})
		wantErr(t, err, domain.ErrValidation)
		_, err = p.s.CompleteMilestone(p.ctx, a.ID, domain.CompleteMilestoneRequest{CarryOverMilestoneID: "mst_none"})
		wantErr(t, err, domain.ErrValidation)
		// Nothing changed by the failures.
		wantEq(t, "active", p.order(domain.MilestoneScopeTeam, "t1", domain.MilestoneStatusActive), []string{"a", "b"})
		res, err := p.s.CompleteMilestone(p.ctx, a.ID, domain.CompleteMilestoneRequest{CarryOverMilestoneID: org.ID})
		must(t, err)
		wantEq(t, "result", [2]any{res.CarryOverMilestoneID, res.CarriedItems}, [2]any{org.ID, 2})
	})
}

func testMilestonePromote(t *testing.T, open func(t *testing.T) domain.Store) {
	yes, no := true, false
	for _, tc := range []struct {
		name         string
		promote      *bool
		otherActive  bool
		wantPromoted bool
		wantActive   []string
	}{
		{"DefaultWithOtherActive", nil, true, false, []string{"b"}},
		{"DefaultLastActive", nil, false, true, []string{"p1"}},
		{"TrueWithOtherActive", &yes, true, true, []string{"b", "p1"}},
		{"FalseLastActive", &no, false, false, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPlan(t, open(t))
			a := p.milestone("a", domain.MilestoneScopeProject, "prjA", domain.MilestoneStatusActive)
			if tc.otherActive {
				p.milestone("b", domain.MilestoneScopeProject, "prjA", domain.MilestoneStatusActive)
			}
			p1 := p.milestone("p1", domain.MilestoneScopeProject, "prjA", "")
			p.milestone("p2", domain.MilestoneScopeProject, "prjA", "")
			res, err := p.s.CompleteMilestone(p.ctx, a.ID, domain.CompleteMilestoneRequest{PromoteNext: tc.promote})
			must(t, err)
			wantEq(t, "promoted", res.PromotedMilestoneID != "", tc.wantPromoted)
			if tc.wantPromoted {
				wantEq(t, "promoted id", res.PromotedMilestoneID, p1.ID)
			}
			wantEq(t, "active", p.order(domain.MilestoneScopeProject, "prjA", domain.MilestoneStatusActive), tc.wantActive)
			planned := p.order(domain.MilestoneScopeProject, "prjA", domain.MilestoneStatusPlanned)
			if tc.wantPromoted {
				wantEq(t, "planned", planned, []string{"p2"})
			} else {
				wantEq(t, "planned", planned, []string{"p1", "p2"})
			}
		})
	}
}

func testMilestoneScopes(t *testing.T, p *plan) {
	prj := p.milestone("p", domain.MilestoneScopeProject, "prjA", "")
	team := p.milestone("t", domain.MilestoneScopeTeam, "t2", "")
	org := p.milestone("o", domain.MilestoneScopeOrg, "", "")
	create := func(inst, mid string) error {
		return p.s.CreateWorkItem(p.ctx, &domain.WorkItem{ID: "wi_" + inst + mid, InstanceID: inst, Title: "x", CurrentStepID: "stp_m_todo", MilestoneID: mid})
	}
	must(t, create("insA", prj.ID))
	wantErr(t, create("insB", prj.ID), domain.ErrValidation)
	must(t, create("insC", team.ID))
	wantErr(t, create("insA", team.ID), domain.ErrValidation)
	for _, inst := range []string{"insA", "insB", "insC"} {
		must(t, create(inst, org.ID))
	}
	w := p.item("insB", "", "")
	_, err := p.s.PlaceWorkItem(p.ctx, w.ID, &domain.WorkItemPlacement{MilestoneID: &prj.ID})
	wantErr(t, err, domain.ErrValidation)
	_, err = p.s.PlaceWorkItem(p.ctx, w.ID, &domain.WorkItemPlacement{MilestoneID: &org.ID})
	must(t, err)
	res, err := p.s.CompleteMilestone(p.ctx, org.ID, domain.CompleteMilestoneRequest{PromoteNext: new(bool)})
	must(t, err)
	wantEq(t, "carried", res.CarriedItems, 4)
	// Completed milestones take no items.
	err = p.s.CreateWorkItem(p.ctx, &domain.WorkItem{ID: "wi_late", InstanceID: "insA", Title: "x", CurrentStepID: "stp_m_todo", MilestoneID: org.ID})
	wantErr(t, err, domain.ErrValidation)
	_, err = p.s.PlaceWorkItem(p.ctx, w.ID, &domain.WorkItemPlacement{MilestoneID: &org.ID})
	wantErr(t, err, domain.ErrValidation)
}

func testIceboxAndRanks(t *testing.T, p *plan) {
	m := p.milestone("m", domain.MilestoneScopeProject, "prjA", domain.MilestoneStatusActive)
	a, b, c := p.item("insA", "", ""), p.item("insA", "", ""), p.item("insA", "", "")
	wantEq(t, "spaced ranks", []int64{a.Rank, b.Rank, c.Rank}, []int64{domain.RankStep, 2 * domain.RankStep, 3 * domain.RankStep})
	ice, bucket := domain.BucketIcebox, domain.BucketBacklog

	// Icebox clears the milestone; a milestone clears the icebox.
	w := p.item("insA", m.ID, "")
	got, err := p.s.PlaceWorkItem(p.ctx, w.ID, &domain.WorkItemPlacement{Bucket: &ice})
	must(t, err)
	wantEq(t, "iceboxed", [2]any{got.Bucket, got.MilestoneID}, [2]any{domain.BucketIcebox, ""})
	got, err = p.s.PlaceWorkItem(p.ctx, w.ID, &domain.WorkItemPlacement{MilestoneID: &m.ID})
	must(t, err)
	wantEq(t, "assigned", [2]any{got.Bucket, got.MilestoneID}, [2]any{domain.BucketBacklog, m.ID})
	_, err = p.s.PlaceWorkItem(p.ctx, w.ID, &domain.WorkItemPlacement{MilestoneID: &m.ID, Bucket: &ice})
	wantErr(t, err, domain.ErrValidation)
	err = p.s.CreateWorkItem(p.ctx, &domain.WorkItem{ID: "wi_bad", InstanceID: "insA", Title: "x", CurrentStepID: "stp_m_todo", MilestoneID: m.ID, Bucket: ice})
	wantErr(t, err, domain.ErrValidation)
	clear := ""
	got, err = p.s.PlaceWorkItem(p.ctx, w.ID, &domain.WorkItemPlacement{MilestoneID: &clear, Bucket: &bucket})
	must(t, err)
	wantEq(t, "unassigned appended", [2]any{got.MilestoneID, got.Rank}, [2]any{"", 4 * domain.RankStep})

	list := func() []string {
		items, err := p.s.ListWorkItemsStacked(p.ctx, domain.WorkItemFilter{InstanceID: "insA", Horizon: domain.HorizonUnassigned})
		must(t, err)
		return p.ids(items)
	}
	_, err = p.s.PlaceWorkItem(p.ctx, w.ID, &domain.WorkItemPlacement{BeforeItemID: a.ID})
	must(t, err)
	wantEq(t, "before a", list(), []string{w.ID, a.ID, b.ID, c.ID})
	_, err = p.s.PlaceWorkItem(p.ctx, a.ID, &domain.WorkItemPlacement{AfterItemID: c.ID})
	must(t, err)
	wantEq(t, "a after c", list(), []string{w.ID, b.ID, c.ID, a.ID})
	// Squeeze until the gap runs out; the group is re-spaced.
	for range 15 {
		_, err = p.s.PlaceWorkItem(p.ctx, a.ID, &domain.WorkItemPlacement{AfterItemID: b.ID})
		must(t, err)
		_, err = p.s.PlaceWorkItem(p.ctx, c.ID, &domain.WorkItemPlacement{AfterItemID: b.ID})
		must(t, err)
	}
	wantEq(t, "after squeezing", list(), []string{w.ID, b.ID, c.ID, a.ID})
	items, _ := p.s.ListWorkItemsStacked(p.ctx, domain.WorkItemFilter{InstanceID: "insA", Horizon: domain.HorizonUnassigned})
	for i := 1; i < len(items); i++ {
		if items[i].Rank <= items[i-1].Rank {
			t.Fatalf("ranks not strictly increasing: %d then %d", items[i-1].Rank, items[i].Rank)
		}
	}
	_, err = p.s.PlaceWorkItem(p.ctx, a.ID, &domain.WorkItemPlacement{BeforeItemID: a.ID})
	wantErr(t, err, domain.ErrValidation)
	other := p.item("insA", m.ID, "")
	_, err = p.s.PlaceWorkItem(p.ctx, a.ID, &domain.WorkItemPlacement{BeforeItemID: other.ID})
	wantErr(t, err, domain.ErrValidation)
	// Moving into a milestone next to an item there works in one step.
	got, err = p.s.PlaceWorkItem(p.ctx, a.ID, &domain.WorkItemPlacement{MilestoneID: &m.ID, BeforeItemID: other.ID})
	must(t, err)
	if got.MilestoneID != m.ID || got.Rank >= other.Rank {
		t.Fatalf("moved = %+v, other rank %d", got, other.Rank)
	}
	r := int64(7)
	_, err = p.s.PlaceWorkItem(p.ctx, a.ID, &domain.WorkItemPlacement{Rank: &r, BeforeItemID: other.ID})
	wantErr(t, err, domain.ErrValidation)
}

func testStack(t *testing.T, p *plan) {
	act2 := p.milestone("act2", domain.MilestoneScopeProject, "prjA", domain.MilestoneStatusActive)
	act1 := p.milestone("act1", domain.MilestoneScopeProject, "prjA", domain.MilestoneStatusActive)
	pl := p.milestone("pl", domain.MilestoneScopeProject, "prjA", "")
	_, err := p.s.ActivateMilestone(p.ctx, act1.ID, 1)
	must(t, err)
	ice := p.item("insA", "", domain.BucketIcebox)
	un := p.item("insA", "", "")
	inPl := p.item("insA", pl.ID, "")
	in2 := p.item("insA", act2.ID, "")
	in1 := p.item("insA", act1.ID, "")
	p.item("insB", "", "") // another instance
	list := func(f domain.WorkItemFilter) ([]string, []domain.WorkItemHorizon) {
		f.InstanceID = "insA"
		items, err := p.s.ListWorkItemsStacked(p.ctx, f)
		must(t, err)
		var hs []domain.WorkItemHorizon
		for _, w := range items {
			hs = append(hs, w.Horizon)
		}
		return p.ids(items), hs
	}
	ids, hs := list(domain.WorkItemFilter{})
	wantEq(t, "default stack", ids, []string{in1.ID, in2.ID, inPl.ID, un.ID})
	wantEq(t, "horizons", hs, []domain.WorkItemHorizon{domain.HorizonActive, domain.HorizonActive, domain.HorizonPlanned, domain.HorizonUnassigned})
	ids, _ = list(domain.WorkItemFilter{IncludeIcebox: true})
	wantEq(t, "with icebox", ids, []string{in1.ID, in2.ID, inPl.ID, un.ID, ice.ID})
	ids, _ = list(domain.WorkItemFilter{Horizon: domain.HorizonAll})
	wantEq(t, "all", ids, []string{in1.ID, in2.ID, inPl.ID, un.ID, ice.ID})
	for h, want := range map[domain.WorkItemHorizon][]string{
		domain.HorizonActive:     {in1.ID, in2.ID},
		domain.HorizonPlanned:    {inPl.ID},
		domain.HorizonUnassigned: {un.ID},
		domain.HorizonIcebox:     {ice.ID},
	} {
		ids, _ = list(domain.WorkItemFilter{Horizon: h})
		wantEq(t, string(h), ids, want)
	}
	ids, _ = list(domain.WorkItemFilter{MilestoneID: act2.ID})
	wantEq(t, "by milestone", ids, []string{in2.ID})
	ids, _ = list(domain.WorkItemFilter{Bucket: domain.BucketIcebox})
	wantEq(t, "by bucket", ids, []string{ice.ID})
	_, err = p.s.ListWorkItemsStacked(p.ctx, domain.WorkItemFilter{InstanceID: "insA", Horizon: "later"})
	wantErr(t, err, domain.ErrValidation)
	// Reordering active milestones reorders the stack.
	_, err = p.s.ReorderMilestones(p.ctx, domain.MilestoneScopeProject, "prjA", domain.MilestoneStatusActive, []string{act2.ID, act1.ID})
	must(t, err)
	ids, _ = list(domain.WorkItemFilter{Horizon: domain.HorizonActive})
	wantEq(t, "reordered", ids, []string{in2.ID, in1.ID})
}

// RunMilestoneMigration checks migration 027 on a database that already has
// work items: s is a migrated store on db; reopen opens it again, migrating.
// Existing items land in the unassigned backlog, spaced in creation order.
func RunMilestoneMigration(t *testing.T, s domain.Store, db *sql.DB, reopen func(t *testing.T) domain.Store) {
	ctx := context.Background()
	must(t, s.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl", Name: "t", Version: 1,
		Steps: []domain.Step{{ID: "stp", TemplateID: "tpl", Key: "k", Name: "S", Type: domain.StepTypeTask}}}))
	must(t, s.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins", TemplateID: "tpl", TemplateVersion: 1, TeamID: "t", Name: "i"}))
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i, id := range []string{"wi_c", "wi_a", "wi_b"} {
		must(t, s.CreateWorkItem(ctx, &domain.WorkItem{ID: id, InstanceID: "ins", Title: id, CurrentStepID: "stp",
			CreatedAt: base.Add(time.Duration(i) * time.Hour), Rank: 99}))
	}
	for _, q := range append(slices.Clone(ForgetMilestones), `DELETE FROM goose_db_version WHERE version_id >= 27`) {
		if _, err := db.Exec(UndoSQL(db, q)); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	again := reopen(t)
	items, err := again.ListWorkItemsStacked(ctx, domain.WorkItemFilter{InstanceID: "ins"})
	must(t, err)
	var got []string
	for i, w := range items {
		got = append(got, w.ID)
		if w.Rank != int64(i+1)*domain.RankStep || w.Bucket != domain.BucketBacklog || w.MilestoneID != "" || w.Horizon != domain.HorizonUnassigned {
			t.Errorf("%s after migration: rank %d bucket %q milestone %q horizon %q", w.ID, w.Rank, w.Bucket, w.MilestoneID, w.Horizon)
		}
	}
	wantEq(t, "order", got, []string{"wi_c", "wi_a", "wi_b"})
}

// testMilestoneConcurrentScopeWrites runs creates on an empty scope, then
// activations, reorders, completions and deletes of one scope at the same
// time: none may deadlock or collide on a position.
func testMilestoneConcurrentScopeWrites(t *testing.T, p *plan) {
	var wg sync.WaitGroup
	errs := make([]error, 6)
	for i := range errs {
		wg.Go(func() {
			errs[i] = p.s.CreateMilestone(p.ctx, &domain.Milestone{Key: string(rune('a' + i)), Name: "x",
				ScopeType: domain.MilestoneScopeProject, ScopeID: "prjA", Status: domain.MilestoneStatusActive})
		})
	}
	wg.Wait()
	must(t, errors.Join(errs...))
	list, err := p.s.ListMilestones(p.ctx, domain.MilestoneFilter{ScopeType: domain.MilestoneScopeProject, ScopeID: "prjA"})
	must(t, err)
	ids := p.ids(nil)
	for _, m := range list {
		ids = append(ids, m.ID)
	}
	wantEq(t, "active", len(p.order(domain.MilestoneScopeProject, "prjA", domain.MilestoneStatusActive)), 6)
	for _, m := range []string{"pa", "pb", "pc"} {
		p.milestone(m, domain.MilestoneScopeProject, "prjA", "")
	}
	no := false
	ops := []func() error{
		func() error { _, err := p.s.ActivateMilestone(p.ctx, ids[5], 1); return err },
		func() error {
			_, err := p.s.CompleteMilestone(p.ctx, ids[0], domain.CompleteMilestoneRequest{PromoteNext: &no})
			return err
		},
		func() error { return p.s.DeleteMilestone(p.ctx, ids[1]) },
		func() error { _, err := p.s.ActivateMilestone(p.ctx, ids[2], 2); return err },
		func() error {
			return p.s.CreateMilestone(p.ctx, &domain.Milestone{Key: "late", Name: "x",
				ScopeType: domain.MilestoneScopeProject, ScopeID: "prjA", Status: domain.MilestoneStatusActive})
		},
		func() error {
			_, err := p.s.ReorderMilestones(p.ctx, domain.MilestoneScopeProject, "prjA", domain.MilestoneStatusPlanned, nil)
			return err
		},
	}
	errs = make([]error, len(ops))
	for i, op := range ops {
		wg.Go(func() { errs[i] = op() })
	}
	wg.Wait()
	for i, err := range errs {
		// The planned reorder gives no ids and fails validation; nothing
		// else may fail.
		if i == len(ops)-1 {
			wantErr(t, err, domain.ErrValidation)
			continue
		}
		must(t, err)
	}
	// order checks that the positions are 1..N.
	wantEq(t, "active count", len(p.order(domain.MilestoneScopeProject, "prjA", domain.MilestoneStatusActive)), 5)
	wantEq(t, "planned count", len(p.order(domain.MilestoneScopeProject, "prjA", domain.MilestoneStatusPlanned)), 3)
}

// testInstanceIsolatedRanks checks that the unassigned backlog and the
// icebox rank per instance: a neighbour from another instance is refused
// and re-spacing never touches another instance's items.
func testInstanceIsolatedRanks(t *testing.T, p *plan) {
	a1, a2 := p.item("insA", "", ""), p.item("insA", "", "")
	b1 := p.item("insB", "", "")
	wantEq(t, "per-instance ranks", []int64{a1.Rank, a2.Rank, b1.Rank}, []int64{domain.RankStep, 2 * domain.RankStep, domain.RankStep})
	_, err := p.s.PlaceWorkItem(p.ctx, a2.ID, &domain.WorkItemPlacement{BeforeItemID: b1.ID})
	wantErr(t, err, domain.ErrValidation)
	_, err = p.s.PlaceWorkItem(p.ctx, a2.ID, &domain.WorkItemPlacement{AfterItemID: b1.ID})
	wantErr(t, err, domain.ErrValidation)
	err = p.s.CreatePlacedWorkItem(p.ctx, &domain.WorkItem{ID: "wi_cross", InstanceID: "insA", Title: "x", CurrentStepID: "stp_m_todo"},
		&domain.WorkItemPlacement{BeforeItemID: b1.ID})
	wantErr(t, err, domain.ErrValidation)

	ice := domain.BucketIcebox
	i1, err := p.s.PlaceWorkItem(p.ctx, a1.ID, &domain.WorkItemPlacement{Bucket: &ice})
	must(t, err)
	i2, err := p.s.PlaceWorkItem(p.ctx, b1.ID, &domain.WorkItemPlacement{Bucket: &ice})
	must(t, err)
	wantEq(t, "icebox ranks", []int64{i1.Rank, i2.Rank}, []int64{domain.RankStep, domain.RankStep})
	_, err = p.s.PlaceWorkItem(p.ctx, a1.ID, &domain.WorkItemPlacement{AfterItemID: b1.ID})
	wantErr(t, err, domain.ErrValidation)

	// Squeeze insA's backlog until it re-spaces; insB's item keeps its rank.
	c := p.item("insC", "", "")
	x, y := p.item("insC", "", ""), p.item("insC", "", "")
	for range 15 {
		_, err = p.s.PlaceWorkItem(p.ctx, x.ID, &domain.WorkItemPlacement{AfterItemID: c.ID})
		must(t, err)
		_, err = p.s.PlaceWorkItem(p.ctx, y.ID, &domain.WorkItemPlacement{AfterItemID: c.ID})
		must(t, err)
	}
	other, err := p.s.GetWorkItem(p.ctx, a2.ID)
	must(t, err)
	wantEq(t, "other instance untouched", [2]any{other.Rank, other.UpdatedAt.Equal(a2.UpdatedAt)}, [2]any{a2.Rank, true})
}

// testAtomicPlacement checks that a failed placement rolls back the create
// or patch it is part of.
func testAtomicPlacement(t *testing.T, p *plan) {
	m := p.milestone("m", domain.MilestoneScopeProject, "prjA", domain.MilestoneStatusActive)
	inM := p.item("insA", m.ID, "")
	err := p.s.CreatePlacedWorkItem(p.ctx, &domain.WorkItem{ID: "wi_orphan", InstanceID: "insA", Title: "x", CurrentStepID: "stp_m_todo"},
		&domain.WorkItemPlacement{AfterItemID: "wi_missing"})
	wantErr(t, err, domain.ErrValidation)
	_, err = p.s.GetWorkItem(p.ctx, "wi_orphan")
	wantErr(t, err, domain.ErrNotFound)
	// Before an item of the new item's milestone works.
	w := &domain.WorkItem{ID: "wi_first", InstanceID: "insA", Title: "x", CurrentStepID: "stp_m_todo", MilestoneID: m.ID}
	must(t, p.s.CreatePlacedWorkItem(p.ctx, w, &domain.WorkItemPlacement{BeforeItemID: inM.ID}))
	items, err := p.s.ListMilestoneItems(p.ctx, m.ID, false)
	must(t, err)
	wantEq(t, "placed first", p.ids(items), []string{w.ID, inM.ID})

	u := p.item("insB", "", "")
	title := "changed"
	for name, pl := range map[string]*domain.WorkItemPlacement{
		"milestone of another project": {MilestoneID: &m.ID},
		"missing milestone":            {MilestoneID: new("mst_none")},
		"missing neighbour":            {BeforeItemID: "wi_missing"},
		"neighbour in other instance":  {AfterItemID: inM.ID},
	} {
		_, err := p.s.PatchWorkItem(p.ctx, u.ID, &domain.WorkItemPatch{Title: &title, Placement: pl})
		if !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("%s: err = %v, want validation", name, err)
		}
		got, err := p.s.GetWorkItem(p.ctx, u.ID)
		must(t, err)
		if got.Title != u.Title || !got.UpdatedAt.Equal(u.UpdatedAt) || got.MilestoneID != "" || got.Rank != u.Rank {
			t.Fatalf("%s: item changed by a failed patch: %+v", name, got)
		}
	}
	// A good patch with placement applies both.
	o := p.milestone("o", domain.MilestoneScopeOrg, "", "")
	got, err := p.s.PatchWorkItem(p.ctx, u.ID, &domain.WorkItemPatch{Title: &title, ExpectedUpdatedAt: &u.UpdatedAt,
		Placement: &domain.WorkItemPlacement{MilestoneID: &o.ID}})
	must(t, err)
	wantEq(t, "patched", [2]string{got.Title, got.MilestoneID}, [2]string{title, o.ID})
	wantEq(t, "updated_at advanced", got.UpdatedAt.After(u.UpdatedAt), true)
}
