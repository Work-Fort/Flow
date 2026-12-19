// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunNotifications runs the NotificationStore contract tests.
func RunNotifications(t *testing.T, open func(t *testing.T) domain.Store) {
	ctx := context.Background()
	s := open(t)
	sent := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	add := func(n *domain.Notification) *domain.Notification {
		t.Helper()
		if n.Kind == "" {
			n.Kind = domain.NotificationKindNotification
		}
		if n.Channel == "" {
			n.Channel = n.WorkItemID
		}
		n.SentAt = sent
		must(t, s.CreateNotification(ctx, n))
		return n
	}
	ids := func(list []*domain.Notification) []int64 {
		var out []int64
		for _, n := range list {
			out = append(out, n.ID)
		}
		return out
	}

	a := add(&domain.Notification{RecipientPrincipal: "Ann", ProjectID: "prj_1", InstanceID: "ins_1", WorkItemID: "wi_1",
		Title: "Sign", Body: "Assigned to you", Urgency: domain.NotificationUrgencyActive, Route: "/flow/work-items/wi_1?project_id=prj_1",
		Action: domain.NotificationActionAssigned, StepID: "stp_open"})
	r := add(&domain.Notification{TargetRole: "reviewers", WorkItemID: "wi_1", Action: domain.NotificationActionApproval})
	b := add(&domain.Notification{RecipientPrincipal: "bob", WorkItemID: "wi_2"})
	if a.ID <= 0 || r.ID <= a.ID || b.ID <= r.ID {
		t.Fatalf("ids not monotonic: %d %d %d", a.ID, r.ID, b.ID)
	}

	all, err := s.ListNotifications(ctx, domain.NotificationQuery{})
	if err != nil || len(all) != 3 {
		t.Fatalf("list = %v, %v", all, err)
	}
	got := all[0]
	if got.ID != a.ID || got.Kind != domain.NotificationKindNotification || got.RecipientPrincipal != "Ann" || got.ProjectID != "prj_1" ||
		got.InstanceID != "ins_1" || got.WorkItemID != "wi_1" || got.Channel != "wi_1" || got.Title != "Sign" || got.Body != "Assigned to you" ||
		got.Urgency != "active" || got.Route != a.Route || got.Action != "assigned" || got.StepID != "stp_open" || got.UpToID != 0 ||
		!got.SentAt.Equal(sent) || got.DismissedAt != nil {
		t.Fatalf("notification = %+v", got)
	}
	if all[1].TargetRole != "reviewers" || all[1].RecipientPrincipal != "" {
		t.Fatalf("role notification = %+v", all[1])
	}

	// Dismissing the direct notifications of another principal does nothing.
	upTo, err := s.DismissNotifications(ctx, domain.NotificationDismissFilter{WorkItemID: "wi_1", Principals: []string{"bob"}}, sent)
	if err != nil || upTo != 0 {
		t.Fatalf("dismiss bob on wi_1 = %d, %v", upTo, err)
	}
	// Principals compare case-insensitively and leave role notifications.
	upTo, err = s.DismissNotifications(ctx, domain.NotificationDismissFilter{WorkItemID: "wi_1", Principals: []string{"ann"}}, sent)
	if err != nil || upTo != a.ID {
		t.Fatalf("dismiss ann = %d, %v", upTo, err)
	}
	active, err := s.ListNotifications(ctx, domain.NotificationQuery{ActiveOnly: true})
	if err != nil || len(active) != 2 || active[0].ID != r.ID || active[1].ID != b.ID {
		t.Fatalf("active after ann = %v, %v", ids(active), err)
	}

	d := add(&domain.Notification{Kind: domain.NotificationKindDismiss, RecipientPrincipal: "Ann", WorkItemID: "wi_1", UpToID: upTo})
	upTo, err = s.DismissNotifications(ctx, domain.NotificationDismissFilter{WorkItemID: "wi_1", RolesOnly: true}, sent.Add(time.Minute))
	if err != nil || upTo != r.ID {
		t.Fatalf("dismiss roles = %d, %v", upTo, err)
	}
	if upTo, err = s.DismissNotifications(ctx, domain.NotificationDismissFilter{WorkItemID: "wi_1"}, sent); err != nil || upTo != 0 {
		t.Fatalf("dismiss again = %d, %v", upTo, err)
	}
	if _, err := s.DismissNotifications(ctx, domain.NotificationDismissFilter{}, sent); err == nil {
		t.Fatal("dismiss without a work item: want error")
	}

	active, err = s.ListNotifications(ctx, domain.NotificationQuery{ActiveOnly: true})
	if err != nil || len(active) != 1 || active[0].ID != b.ID {
		t.Fatalf("active = %v, %v", ids(active), err)
	}
	after, err := s.ListNotifications(ctx, domain.NotificationQuery{AfterID: a.ID})
	if err != nil || len(after) != 3 || after[0].ID != r.ID || after[2].ID != d.ID {
		t.Fatalf("after = %v, %v", ids(after), err)
	}
	if after[0].DismissedAt == nil || !after[0].DismissedAt.Equal(sent.Add(time.Minute)) {
		t.Fatalf("dismissed_at = %v", after[0].DismissedAt)
	}
	if after[2].Kind != domain.NotificationKindDismiss || after[2].UpToID != a.ID {
		t.Fatalf("dismiss row = %+v", after[2])
	}
	limited, err := s.ListNotifications(ctx, domain.NotificationQuery{Limit: 2})
	if err != nil || len(limited) != 2 || limited[1].ID != r.ID {
		t.Fatalf("limited = %v, %v", ids(limited), err)
	}
	byItem, err := s.ListNotifications(ctx, domain.NotificationQuery{WorkItemID: "wi_2"})
	if err != nil || len(byItem) != 1 || byItem[0].ID != b.ID {
		t.Fatalf("by item = %v, %v", ids(byItem), err)
	}
}
