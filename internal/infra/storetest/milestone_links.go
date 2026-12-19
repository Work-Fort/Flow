// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"slices"
	"sync"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func (p *plan) keys(list []*domain.Milestone) []string {
	out := []string{}
	for _, m := range list {
		out = append(out, m.Key)
	}
	return out
}

func (p *plan) links(id string) (children, parents []string) {
	p.t.Helper()
	c, pa, err := p.s.ListLinkedMilestones(p.ctx, id)
	must(p.t, err)
	return p.keys(c), p.keys(pa)
}

// rollup returns the sorted IDs of a milestone's items, checking that they
// come in rank order and each once.
func (p *plan) rollup(id string, includeLinked bool) []string {
	p.t.Helper()
	items, err := p.s.ListMilestoneItems(p.ctx, id, includeLinked)
	must(p.t, err)
	for i := 1; i < len(items); i++ {
		if items[i].Rank < items[i-1].Rank {
			p.t.Fatalf("items not in rank order: %v", p.ids(items))
		}
	}
	ids := p.ids(items)
	slices.Sort(ids)
	if len(slices.Compact(slices.Clone(ids))) != len(ids) {
		p.t.Fatalf("duplicate items: %v", ids)
	}
	return ids
}

func sorted(ids ...string) []string {
	slices.Sort(ids)
	return ids
}

// testMilestoneLinks links an org milestone to project and team milestones
// (with a diamond below them) and checks rollup, cycle refusal, unlinking,
// completion and delete cascade.
func testMilestoneLinks(t *testing.T, p *plan) {
	ga := p.milestone("ga", domain.MilestoneScopeOrg, "", domain.MilestoneStatusActive)
	wa := p.milestone("wa", domain.MilestoneScopeProject, "prjA", domain.MilestoneStatusActive)
	wb := p.milestone("wb", domain.MilestoneScopeProject, "prjB", domain.MilestoneStatusActive)
	tc := p.milestone("tc", domain.MilestoneScopeTeam, "t2", domain.MilestoneStatusPlanned)
	gi := p.item("insC", ga.ID, "")
	a1, a2 := p.item("insA", wa.ID, ""), p.item("insA", wa.ID, "")
	b1 := p.item("insB", wb.ID, "")
	c1 := p.item("insC", tc.ID, "")
	p.item("insA", "", "") // unassigned: never in a rollup

	must(t, p.s.LinkMilestone(p.ctx, ga.ID, wb.ID))
	must(t, p.s.LinkMilestone(p.ctx, ga.ID, wa.ID))
	must(t, p.s.LinkMilestone(p.ctx, wa.ID, tc.ID))
	must(t, p.s.LinkMilestone(p.ctx, wb.ID, tc.ID)) // diamond: tc below both

	children, parents := p.links(ga.ID)
	wantEq(t, "ga children", children, []string{"wa", "wb"})
	wantEq(t, "ga parents", parents, []string{})
	children, parents = p.links(tc.ID)
	wantEq(t, "tc children", children, []string{})
	wantEq(t, "tc parents", parents, []string{"wa", "wb"})

	wantEq(t, "ga direct", p.rollup(ga.ID, false), []string{gi.ID})
	wantEq(t, "ga rollup", p.rollup(ga.ID, true), sorted(gi.ID, a1.ID, a2.ID, b1.ID, c1.ID))
	wantEq(t, "wb rollup", p.rollup(wb.ID, true), sorted(b1.ID, c1.ID))
	wantEq(t, "tc rollup", p.rollup(tc.ID, true), []string{c1.ID})

	wantErr(t, p.s.LinkMilestone(p.ctx, ga.ID, ga.ID), domain.ErrValidation)
	wantErr(t, p.s.LinkMilestone(p.ctx, tc.ID, ga.ID), domain.ErrValidation) // ga -> wa -> tc -> ga
	wantErr(t, p.s.LinkMilestone(p.ctx, wa.ID, ga.ID), domain.ErrValidation)
	wantErr(t, p.s.LinkMilestone(p.ctx, ga.ID, wa.ID), domain.ErrAlreadyExists)
	wantErr(t, p.s.LinkMilestone(p.ctx, ga.ID, "mst_missing"), domain.ErrNotFound)
	wantErr(t, p.s.LinkMilestone(p.ctx, "mst_missing", wa.ID), domain.ErrNotFound)
	_, _, err := p.s.ListLinkedMilestones(p.ctx, "mst_missing")
	wantErr(t, err, domain.ErrNotFound)
	_, err = p.s.ListMilestoneItems(p.ctx, "mst_missing", true)
	wantErr(t, err, domain.ErrNotFound)

	// Unlinking one side of the diamond keeps tc's items in the rollup.
	wantErr(t, p.s.UnlinkMilestone(p.ctx, ga.ID, tc.ID), domain.ErrNotFound)
	must(t, p.s.UnlinkMilestone(p.ctx, wb.ID, tc.ID))
	wantEq(t, "ga rollup after unlink wb-tc", p.rollup(ga.ID, true), sorted(gi.ID, a1.ID, a2.ID, b1.ID, c1.ID))
	must(t, p.s.UnlinkMilestone(p.ctx, wa.ID, tc.ID))
	wantEq(t, "ga rollup after unlink wa-tc", p.rollup(ga.ID, true), sorted(gi.ID, a1.ID, a2.ID, b1.ID))
	wantErr(t, p.s.UnlinkMilestone(p.ctx, wa.ID, tc.ID), domain.ErrNotFound)

	// Completing the parent carries only its own items; linked milestones
	// and their items stay as they are.
	res, err := p.s.CompleteMilestone(p.ctx, ga.ID, domain.CompleteMilestoneRequest{})
	must(t, err)
	wantEq(t, "carried", res.CarriedItems, 1)
	for _, m := range []*domain.Milestone{wa, wb} {
		got, err := p.s.GetMilestone(p.ctx, m.ID)
		must(t, err)
		wantEq(t, m.Key+" status", got.Status, domain.MilestoneStatusActive)
	}
	wantEq(t, "wa direct", p.rollup(wa.ID, false), sorted(a1.ID, a2.ID))
	wantEq(t, "ga rollup after complete", p.rollup(ga.ID, true), sorted(a1.ID, a2.ID, b1.ID))

	// Deleting a milestone removes its links.
	must(t, p.s.DeleteMilestone(p.ctx, wb.ID))
	children, _ = p.links(ga.ID)
	wantEq(t, "ga children after delete", children, []string{"wa"})
	wantEq(t, "ga rollup after delete", p.rollup(ga.ID, true), sorted(a1.ID, a2.ID))
	must(t, p.s.DeleteMilestone(p.ctx, ga.ID))
	_, parents = p.links(wa.ID)
	wantEq(t, "wa parents after parent delete", parents, []string{})
}

// testMilestoneConcurrentLinks links two milestones both ways at once:
// exactly one link may win.
func testMilestoneConcurrentLinks(t *testing.T, p *plan) {
	for round := range 5 {
		a := p.milestone("a"+string(rune('0'+round)), domain.MilestoneScopeProject, "prjA", domain.MilestoneStatusPlanned)
		b := p.milestone("b"+string(rune('0'+round)), domain.MilestoneScopeProject, "prjB", domain.MilestoneStatusPlanned)
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i, pair := range [][2]string{{a.ID, b.ID}, {b.ID, a.ID}} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs[i] = p.s.LinkMilestone(p.ctx, pair[0], pair[1])
			}()
		}
		wg.Wait()
		ok := 0
		for _, err := range errs {
			if err == nil {
				ok++
			} else {
				wantErr(t, err, domain.ErrValidation)
			}
		}
		wantEq(t, "links made", ok, 1)
	}
}
