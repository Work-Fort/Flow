// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunProvisioning tests domain.ProvisioningStore.
func RunProvisioning(t *testing.T, open func(t *testing.T) domain.Store) {
	ctx := context.Background()
	s := open(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	plan := func(id string) {
		t.Helper()
		if err := s.CreateProvisioningPlan(ctx, &domain.ProvisioningPlan{ID: id, ActorIssuer: "iss", ActorSubject: "p1", TeamID: "tm", ChoicesHash: "c", AudienceHash: "a", ExpiresAt: now, Plan: "{}"}); err != nil {
			t.Fatal(err)
		}
	}
	run := func(id, plan, key string) *domain.ProvisioningRun {
		return &domain.ProvisioningRun{ID: id, PlanID: plan, ClientRequestID: key, ActorIssuer: "iss", ActorSubject: "p1", TeamID: "tm", CreatedAt: now, Record: "{}"}
	}

	t.Run("one plan starts one run", func(t *testing.T) {
		plan("pl_race")
		var wg sync.WaitGroup
		errs := make([]error, 8)
		for i := range errs {
			wg.Go(func() {
				errs[i] = s.StartProvisioningRun(ctx, run(fmt.Sprintf("race%d", i), "pl_race", fmt.Sprintf("click%d", i)))
			})
		}
		wg.Wait()
		started := 0
		for i, err := range errs {
			if err == nil {
				started++
				if p, err := s.GetProvisioningPlan(ctx, "pl_race"); err != nil || p.RunID != fmt.Sprintf("race%d", i) || !p.ExpiresAt.Equal(now) {
					t.Errorf("plan = %+v, %v", p, err)
				}
			} else if !errors.Is(err, domain.ErrAlreadyExists) {
				t.Errorf("start %d: %v", i, err)
			}
		}
		if started != 1 {
			t.Errorf("%d runs started, want 1", started)
		}
	})

	t.Run("a used client request ID leaves the other plan unused", func(t *testing.T) {
		plan("pl_1")
		plan("pl_2")
		if err := s.StartProvisioningRun(ctx, run("r1", "pl_1", "k")); err != nil {
			t.Fatal(err)
		}
		if err := s.StartProvisioningRun(ctx, run("r2", "pl_2", "k")); !errors.Is(err, domain.ErrAlreadyExists) {
			t.Fatalf("second start = %v", err)
		}
		if p, err := s.GetProvisioningPlan(ctx, "pl_2"); err != nil || p.RunID != "" {
			t.Errorf("plan 2 = %+v, %v", p, err)
		}
		if r, err := s.FindProvisioningRun(ctx, "iss", "p1", "k"); err != nil || r.ID != "r1" {
			t.Errorf("found %+v, %v", r, err)
		}
		if _, err := s.FindProvisioningRun(ctx, "other", "p1", "k"); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("another issuer finds the run: %v", err)
		}
	})

	t.Run("an update needs the current version", func(t *testing.T) {
		a, err := s.GetProvisioningRun(ctx, "r1")
		if err != nil {
			t.Fatal(err)
		}
		b := *a
		a.Record, a.Final = `{"a":1}`, true
		if err := s.UpdateProvisioningRun(ctx, a); err != nil {
			t.Fatal(err)
		}
		if err := s.UpdateProvisioningRun(ctx, &b); !errors.Is(err, domain.ErrProvisioningRunChanged) {
			t.Errorf("stale update = %v", err)
		}
		if got, err := s.GetProvisioningRun(ctx, "r1"); err != nil || got.Record != `{"a":1}` || !got.Final || got.Version != a.Version {
			t.Errorf("run = %+v, %v", got, err)
		}
	})

	t.Run("pages", func(t *testing.T) {
		q := domain.ProvisioningRunQuery{ActorIssuer: "iss", ActorSubject: "p1", Limit: 1}
		first, err := s.ListProvisioningRuns(ctx, q)
		if err != nil || len(first) != 1 {
			t.Fatalf("first page = %v, %v", first, err)
		}
		q.Before, q.BeforeID = first[0].CreatedAt, first[0].ID
		second, err := s.ListProvisioningRuns(ctx, q)
		if err != nil || len(second) != 1 || second[0].ID >= first[0].ID {
			t.Fatalf("second page = %v, %v", second, err)
		}
		open, err := s.ListProvisioningRuns(ctx, domain.ProvisioningRunQuery{ActorIssuer: "iss", ActorSubject: "p1", OpenOnly: true, Limit: 9})
		if err != nil || len(open) != 1 || open[0].ID == "r1" {
			t.Errorf("open runs = %v, %v", open, err)
		}
		if ids, err := s.ListOpenProvisioningRuns(ctx); err != nil || len(ids) != 1 {
			t.Errorf("open IDs = %v, %v", ids, err)
		}
	})
}
