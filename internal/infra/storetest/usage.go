// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunUsage runs the UsageStore contract tests against the store returned by open
// (a fresh, empty store per call).
func RunUsage(t *testing.T, open func(t *testing.T) domain.Store) {
	start := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 7)
	const tick = time.Microsecond // what both backends keep
	before, mid, last := start.Add(-tick), start.Add(50*time.Hour), end.Add(-tick)

	for _, c := range []struct {
		name string
		do   func(u *usageFixture)
		want domain.UsageCounts
	}{
		{"nothing", func(*usageFixture) {}, domain.UsageCounts{}},
		{"created only", func(u *usageFixture) { u.item(mid); u.item(mid) }, domain.UsageCounts{ItemsCreated: 2}},
		{"bounds of creation", func(u *usageFixture) {
			for _, at := range []time.Time{before, start, last, end} {
				u.item(at)
			}
		}, domain.UsageCounts{ItemsCreated: 2}},
		{"bounds of step changes", func(u *usageFixture) {
			for _, at := range []time.Time{before, start, last, end} {
				u.move(u.item(before), "dev", at)
			}
		}, domain.UsageCounts{ItemsWorkedOn: 2, StepChanges: 2}},
		{"bounds of gate decisions", func(u *usageFixture) {
			for _, at := range []time.Time{before, start, last, end} {
				u.decide(u.item(before), domain.ApprovalDecisionApproved, at)
			}
		}, domain.UsageCounts{ItemsWorkedOn: 2}},
		{"bounds of comments", func(u *usageFixture) {
			for _, at := range []time.Time{before, start, last, end} {
				u.comment(u.item(before), domain.CommentKindComment, at)
			}
		}, domain.UsageCounts{ItemsWorkedOn: 2}},
		{"kinds of comments", func(u *usageFixture) {
			for _, kind := range []string{domain.CommentKindComment, domain.CommentKindReview, domain.CommentKindSystem} {
				u.comment(u.item(before), kind, mid)
			}
		}, domain.UsageCounts{ItemsWorkedOn: 2}},
		{"one item worked on in every way", func(u *usageFixture) {
			id := u.item(mid)
			u.move(id, "dev", mid)
			u.move(id, "lead", mid)
			u.decide(id, domain.ApprovalDecisionRejected, mid)
			u.decide(id, domain.ApprovalDecisionApproved, mid)
			u.comment(id, domain.CommentKindComment, mid)
			u.comment(id, domain.CommentKindReview, mid)
			u.comment(id, domain.CommentKindSystem, mid)
		}, domain.UsageCounts{ItemsCreated: 1, ItemsWorkedOn: 1, StepChanges: 2}},
		{"different items worked on in different ways", func(u *usageFixture) {
			u.move(u.item(before), "dev", mid)
			u.decide(u.item(before), domain.ApprovalDecisionApproved, mid)
			u.comment(u.item(before), domain.CommentKindReview, mid)
		}, domain.UsageCounts{ItemsWorkedOn: 3, StepChanges: 1}},
		{"a rule moves one item four times", func(u *usageFixture) {
			id := u.item(before)
			for i := range 4 {
				u.move(id, "system:rules", mid.Add(time.Duration(i)*time.Second))
			}
		}, domain.UsageCounts{ItemsWorkedOn: 1, StepChanges: 4}},
		{"an edit", func(u *usageFixture) {
			w, err := u.s.GetWorkItem(u.ctx, u.item(before))
			u.must(err)
			w.Title, w.UpdatedAt = "edited", mid
			u.must(u.s.UpdateWorkItem(u.ctx, w))
		}, domain.UsageCounts{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			u := newUsageFixture(t, open(t))
			c.do(u)
			// The zone of the window must not matter.
			for _, zone := range []*time.Location{time.UTC, time.FixedZone("west", -7*3600), time.FixedZone("east", 9*3600)} {
				got, err := u.s.CountUsage(u.ctx, start.In(zone), end.In(zone))
				if err != nil {
					t.Fatal(err)
				}
				if got != c.want {
					t.Errorf("%s: got %+v, want %+v", zone, got, c.want)
				}
			}
		})
	}

	t.Run("bucket edges", func(t *testing.T) {
		u := newUsageFixture(t, open(t))
		buckets := map[int]domain.ActivityBucket{
			0: domain.ActivityBucketZero, 1: domain.ActivityBucketOneToFive, 5: domain.ActivityBucketOneToFive,
			6: domain.ActivityBucketSixToTwenty, 20: domain.ActivityBucketSixToTwenty,
			21: domain.ActivityBucketTwentyOneToHundred, 100: domain.ActivityBucketTwentyOneToHundred, 101: domain.ActivityBucketOverHundred,
		}
		for n := range 102 {
			if want, ok := buckets[n]; ok {
				got, err := u.s.CountUsage(u.ctx, start, end)
				u.must(err)
				if want := (domain.UsageCounts{ItemsCreated: int64(n), ItemsWorkedOn: int64(n), StepChanges: int64(n)}); got != want {
					t.Fatalf("got %+v, want %+v", got, want)
				}
				for _, count := range []int64{got.ItemsCreated, got.ItemsWorkedOn, got.StepChanges} {
					if b := domain.ActivityBucketOf(count); b != want {
						t.Errorf("%d is in bucket %d, want %d", n, b, want)
					}
				}
			}
			u.move(u.item(mid), "dev", mid)
		}
	})
}

// usageFixture has one workflow, whose step "a" leads to itself.
type usageFixture struct {
	t   *testing.T
	s   domain.Store
	ctx context.Context
	n   int
}

func newUsageFixture(t *testing.T, s domain.Store) *usageFixture {
	t.Helper()
	u := &usageFixture{t: t, s: s, ctx: context.Background()}
	u.must(s.CreateTemplate(u.ctx, &domain.WorkflowTemplate{
		ID: "tpl_use", Name: "usage", Version: 1,
		Steps:       []domain.Step{{ID: "stp_use", TemplateID: "tpl_use", Key: "a", Name: "A", Type: domain.StepTypeTask}},
		Transitions: []domain.Transition{{ID: "trn_use", TemplateID: "tpl_use", Key: "aa", Name: "AA", FromStepID: "stp_use", ToStepID: "stp_use"}},
	}))
	u.must(s.CreateInstance(u.ctx, &domain.WorkflowInstance{ID: "ins_use", TemplateID: "tpl_use", TemplateVersion: 1, TeamID: "team", Name: "usage"}))
	return u
}

func (u *usageFixture) must(err error) {
	u.t.Helper()
	if err != nil {
		u.t.Fatal(err)
	}
}

func (u *usageFixture) id(prefix string) string {
	u.n++
	return fmt.Sprintf("%s_use%d", prefix, u.n)
}

func (u *usageFixture) item(at time.Time) string {
	u.t.Helper()
	id := u.id("wi")
	u.must(u.s.CreateWorkItem(u.ctx, &domain.WorkItem{
		ID: id, InstanceID: "ins_use", Title: id, CurrentStepID: "stp_use", Priority: domain.PriorityNormal, CreatedAt: at, UpdatedAt: at,
	}))
	return id
}

func (u *usageFixture) move(item, by string, at time.Time) {
	u.t.Helper()
	u.must(u.s.RecordTransition(u.ctx, &domain.TransitionHistory{
		ID: u.id("th"), WorkItemID: item, FromStepID: "stp_use", ToStepID: "stp_use", TransitionID: "trn_use", TriggeredBy: by, Timestamp: at,
	}))
}

func (u *usageFixture) decide(item string, d domain.ApprovalDecision, at time.Time) {
	u.t.Helper()
	u.must(u.s.RecordApproval(u.ctx, &domain.Approval{
		ID: u.id("apr"), WorkItemID: item, StepID: "stp_use", AgentID: "lead", Decision: d, Timestamp: at,
	}))
}

func (u *usageFixture) comment(item, kind string, at time.Time) {
	u.t.Helper()
	u.must(u.s.CreateWorkItemComment(u.ctx, &domain.WorkItemComment{
		ID: u.id("cmt"), WorkItemID: item, AuthorPrincipal: "dev", Body: "x", Kind: kind, CreatedAt: at,
	}))
}
