// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunPush runs the PushStore contract tests.
func RunPush(t *testing.T, open func(t *testing.T) domain.Store) {
	ctx := context.Background()
	s := open(t)
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	ann := domain.PushOwner{Issuer: "https://id", Subject: "sub-ann", Username: "ann", Groups: []string{"reviewers"}}
	bob := domain.PushOwner{Issuer: "https://id", Subject: "sub-bob"}
	otherAnn := domain.PushOwner{Issuer: "https://other", Subject: "sub-ann"}
	in := func(d time.Duration) *time.Time { at := now.Add(d); return &at }
	relay := func(o domain.PushOwner, id string, gen uint32, token string) domain.PushRegistration {
		return domain.PushRegistration{Owner: o, ID: id, Generation: gen, Transport: domain.PushTransportRelay,
			Target: domain.Secret(token), DeviceLabel: "Phone", ExpiresAt: in(time.Hour)}
	}
	save := func(r domain.PushRegistration) *domain.PushRegistration {
		t.Helper()
		got, err := s.SavePushRegistration(ctx, r, now)
		must(t, err)
		return got
	}
	targets := func(at time.Time) (out []string) {
		t.Helper()
		list, err := s.ListPushTargets(ctx, at)
		must(t, err)
		for _, r := range list {
			out = append(out, r.Owner.Issuer+" "+r.Owner.Subject+" "+r.ID)
		}
		return out
	}

	// The sender key is made once, also by callers at the same time.
	var wg sync.WaitGroup
	keys := make([]domain.PushSenderKey, 4)
	for i := range keys {
		wg.Go(func() { keys[i], _ = s.PushSenderKey(ctx) })
	}
	wg.Wait()
	for _, k := range keys {
		if _, err := k.Private(); err != nil || k.ID == "" || k.ID != keys[0].ID || k.Seed != keys[0].Seed {
			t.Fatalf("sender keys differ: %v, %v", k.ID, err)
		}
	}

	if head, err := s.LatestNotificationID(ctx); err != nil || head != 0 {
		t.Fatalf("latest of none = %d, %v", head, err)
	}
	n := &domain.Notification{Kind: domain.NotificationKindNotification, RecipientPrincipal: "Ann", WorkItemID: "wi_1", Channel: "wi_1"}
	must(t, s.CreateNotification(ctx, n))
	role := &domain.Notification{Kind: domain.NotificationKindNotification, TargetRole: "reviewers", WorkItemID: "wi_2", Channel: "wi_2"}
	must(t, s.CreateNotification(ctx, role))
	must(t, s.CreateNotification(ctx, &domain.Notification{Kind: domain.NotificationKindDismiss, WorkItemID: "wi_3", Channel: "wi_3"}))
	head, err := s.LatestNotificationID(ctx)
	if err != nil || head != role.ID+1 {
		t.Fatalf("latest = %d, %v", head, err)
	}
	for _, c := range []struct {
		q    domain.NotificationQuery
		want []int64
	}{
		{domain.NotificationQuery{Recipients: []string{"ANN"}}, []int64{n.ID}},
		{domain.NotificationQuery{Roles: []string{"x", "reviewers"}}, []int64{role.ID}},
		{domain.NotificationQuery{Recipients: []string{"bob", "ann"}, Roles: []string{"reviewers"}, ActiveOnly: true}, []int64{n.ID, role.ID}},
		{domain.NotificationQuery{Recipients: []string{"reviewers"}, Roles: []string{"ann"}}, nil},
	} {
		list, err := s.ListNotifications(ctx, c.q)
		must(t, err)
		var ids []int64
		for _, n := range list {
			ids = append(ids, n.ID)
		}
		if !slices.Equal(ids, c.want) {
			t.Fatalf("%+v = %v, want %v", c.q, ids, c.want)
		}
	}

	// Registrations are per person; an issuer is part of the person.
	a := save(relay(ann, "reg", 2, "tok-a"))
	if a.Owner.Username != "ann" || !slices.Equal(a.Owner.Groups, ann.Groups) || a.Generation != 2 || a.Target.Reveal() != "tok-a" ||
		a.DeviceLabel != "Phone" || !a.CreatedAt.Equal(now) || !a.ExpiresAt.Equal(now.Add(time.Hour)) || a.WokenID != head || a.WakeKey != "" {
		t.Fatalf("saved = %+v", a)
	}
	save(relay(bob, "reg", 1, "tok-b"))
	up := save(domain.PushRegistration{Owner: otherAnn, ID: "up_1", Transport: domain.PushTransportUnifiedPush, Target: "https://up/x"})
	if up.ExpiresAt != nil || up.Target.Reveal() != "https://up/x" {
		t.Fatalf("unifiedpush = %+v", up)
	}
	if list, err := s.ListPushRegistrations(ctx, ann, now); err != nil || len(list) != 1 || list[0].Target.Reveal() != "tok-a" {
		t.Fatalf("ann's = %+v, %v", list, err)
	}
	must(t, s.DeletePushRegistration(ctx, otherAnn, "reg")) // not theirs
	if got := targets(now); len(got) != 3 {
		t.Fatalf("targets = %v", got)
	}
	if got := targets(now.Add(time.Hour)); !slices.Equal(got, []string{"https://other sub-ann up_1"}) {
		t.Fatalf("targets after expiry = %v", got)
	}

	// A wake keeps its key and what it stands for until it is over.
	must(t, s.BeginPushWake(ctx, *a, "k1", head+5))
	must(t, s.BeginPushWake(ctx, *a, "k2", head+9))
	must(t, s.FinishPushWake(ctx, *a, "k2"))
	got, err := s.GetPushTarget(ctx, ann, "reg", now)
	if err != nil || got.WakeKey != "k1" || got.WakeUpTo != head+5 || got.WokenID != head {
		t.Fatalf("under way = %+v, %v", got, err)
	}
	must(t, s.FinishPushWake(ctx, *a, "k1"))
	if got, err = s.GetPushTarget(ctx, ann, "reg", now); err != nil || got.WakeKey != "" || got.WokenID != head+5 {
		t.Fatalf("finished = %+v, %v", got, err)
	}

	// The rights of a new sign-in count for every device.
	must(t, s.RefreshPushOwner(ctx, domain.PushOwner{Issuer: ann.Issuer, Subject: ann.Subject, Username: "ann2"}))
	if got, err = s.GetPushTarget(ctx, ann, "reg", now); err != nil || got.Owner.Username != "ann2" || len(got.Owner.Groups) != 0 {
		t.Fatalf("refreshed = %+v, %v", got, err)
	}

	// Only the refused token is suspended, and stays so when it is sent again.
	must(t, s.SuspendPushGrant(ctx, relay(ann, "reg", 2, "older"), now))
	must(t, s.SuspendPushGrant(ctx, relay(ann, "reg", 1, "tok-a"), now))
	if got := targets(now); len(got) != 3 {
		t.Fatalf("a stale answer suspended something: %v", got)
	}
	must(t, s.SuspendPushGrant(ctx, *a, now))
	save(relay(ann, "reg", 2, "tok-a"))
	if _, err := s.GetPushTarget(ctx, ann, "reg", now); !errors.Is(err, domain.ErrPushRegistrationNotFound) {
		t.Fatalf("suspended target: %v", err)
	}
	if list, _ := s.ListPushRegistrations(ctx, ann, now); len(list) != 1 {
		t.Fatal("a suspended registration is still listed")
	}
	if got := targets(now); len(got) != 2 {
		t.Fatalf("another grant was suspended too: %v", got)
	}
	if _, err := s.SavePushRegistration(ctx, relay(ann, "reg", 1, "old"), now); !errors.Is(err, domain.ErrPushStaleGeneration) {
		t.Fatalf("older generation: %v", err)
	}
	newer := save(relay(ann, "reg", 3, "tok-c"))
	if newer.WokenID != head+5 || len(targets(now)) != 3 {
		t.Fatalf("a new grant is not usable: %+v", newer)
	}

	// A late 410 for the old generation removes nothing.
	if removed, err := s.DeletePushGrant(ctx, *a); err != nil || removed {
		t.Fatalf("stale delete = %v, %v", removed, err)
	}
	if removed, err := s.DeletePushGrant(ctx, *newer); err != nil || !removed {
		t.Fatalf("delete = %v, %v", removed, err)
	}
	must(t, s.PruneExpiredPushRegistrations(ctx, now.Add(2*time.Hour)))
	if list, _ := s.ListPushRegistrations(ctx, bob, now); len(list) != 0 {
		t.Fatal("expired registration not removed")
	}

	for i := range domain.MaxPushRegistrations {
		save(relay(bob, fmt.Sprintf("r%d", i), 1, "t"))
	}
	save(relay(bob, "r0", 1, "t2"))
	if _, err := s.SavePushRegistration(ctx, relay(bob, "more", 1, "t"), now); !errors.Is(err, domain.ErrTooManyPushRegistrations) {
		t.Fatalf("too many: %v", err)
	}
}
