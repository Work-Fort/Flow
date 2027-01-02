// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// testCreateOnce covers creating work items with an idempotency key.
func testCreateOnce(t *testing.T, s domain.Store) {
	ctx := context.Background()
	seedTemplate(t, s, "tpl_c", nil)
	for _, id := range []string{"ins_c", "ins_d"} {
		must(t, s.CreateInstance(ctx, &domain.WorkflowInstance{ID: id, TemplateID: "tpl_c", TemplateVersion: 1, TeamID: "team", Name: id}))
	}
	create := func(id, inst string, once domain.CreateOnce, dependsOn ...string) error {
		return s.CreatePlacedWorkItem(ctx, &domain.WorkItem{ID: id, InstanceID: inst, Title: id, CurrentStepID: "tpl_c_s1"},
			&domain.WorkItemPlacement{Once: &once, DependsOn: dependsOn})
	}
	wantItems := func(inst string, want int) {
		t.Helper()
		items, err := s.ListWorkItems(ctx, inst, "", "", "")
		must(t, err)
		if len(items) != want {
			t.Errorf("%s has %d items, want %d", inst, len(items), want)
		}
	}
	wantBefore := func(err error, want string) {
		t.Helper()
		var before *domain.AlreadyCreatedError
		if !errors.As(err, &before) || before.WorkItemID != want {
			t.Errorf("error %v, want that %s was created before", err, want)
		}
	}
	ann := domain.CreateOnce{Principal: "ann", Key: "k", RequestHash: "h1"}
	changed := ann
	changed.RequestHash = "h2"

	// A create that fails keeps no key.
	if err := create("wi_c0", "ins_c", ann, "wi_missing"); err == nil {
		t.Fatal("created an item that depends on a missing one")
	}
	if id, err := s.WorkItemCreatedOnce(ctx, "ins_c", &ann); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("after a failed create: %q, %v", id, err)
	}

	must(t, create("wi_c1", "ins_c", ann))
	wantBefore(create("wi_c2", "ins_c", ann), "wi_c1")
	if err := create("wi_c3", "ins_c", changed); !errors.Is(err, domain.ErrIdempotencyConflict) {
		t.Errorf("another request: %v", err)
	}
	wantItems("ins_c", 1)
	if id, err := s.WorkItemCreatedOnce(ctx, "ins_c", &ann); err != nil || id != "wi_c1" {
		t.Errorf("created once = %q, %v", id, err)
	}
	if _, err := s.WorkItemCreatedOnce(ctx, "ins_c", &changed); !errors.Is(err, domain.ErrIdempotencyConflict) {
		t.Errorf("created once, another request: %v", err)
	}

	// Another principal, instance or key has nothing to do with it.
	bob, other := ann, ann
	bob.Principal, other.Key = "bob", "K"
	must(t, create("wi_c4", "ins_c", bob))
	must(t, create("wi_c5", "ins_c", other))
	must(t, create("wi_c6", "ins_d", ann))
	wantBefore(create("wi_c7", "ins_c", bob), "wi_c4")
	wantBefore(create("wi_c8", "ins_d", ann), "wi_c6")
	wantItems("ins_c", 3)
	wantItems("ins_d", 1)

	// Of concurrent creates, one wins and the others find its item.
	race := domain.CreateOnce{Principal: "ann", Key: "race", RequestHash: "h"}
	const n = 12
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { errs[i] = create(fmt.Sprintf("wi_r%d", i), "ins_d", race) })
	}
	wg.Wait()
	winner, err := s.WorkItemCreatedOnce(ctx, "ins_d", &race)
	must(t, err)
	for i, err := range errs {
		if id := fmt.Sprintf("wi_r%d", i); id != winner {
			wantBefore(err, winner)
		} else if err != nil {
			t.Errorf("%s: %v", id, err)
		}
	}
	wantItems("ins_d", 2)
}
