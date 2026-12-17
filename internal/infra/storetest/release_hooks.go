// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"errors"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunReleaseHookDeliveries runs the ReleaseHookStore contract tests.
func RunReleaseHookDeliveries(t *testing.T, open func(t *testing.T) domain.Store) {
	ctx := context.Background()
	s := open(t)
	if _, err := s.GetReleaseHookDelivery(ctx, "ins_1", "ev1"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing delivery: err = %v, want ErrNotFound", err)
	}
	d := &domain.ReleaseHookDelivery{InstanceID: "ins_1", EventID: "ev1", Tool: "flow", Tag: "v1.2.3"}
	if ok, err := s.ClaimReleaseHookDelivery(ctx, d); err != nil || !ok {
		t.Fatalf("first claim = %v, %v; want true", ok, err)
	}
	for _, again := range []*domain.ReleaseHookDelivery{
		{InstanceID: "ins_1", EventID: "ev1", Tool: "other", Tag: "v9"},
		{InstanceID: "ins_1", EventID: "ev1"},
	} {
		if ok, err := s.ClaimReleaseHookDelivery(ctx, again); err != nil || ok {
			t.Fatalf("second claim = %v, %v; want false", ok, err)
		}
	}
	// Other instances and events are independent.
	if ok, err := s.ClaimReleaseHookDelivery(ctx, &domain.ReleaseHookDelivery{InstanceID: "ins_2", EventID: "ev1"}); err != nil || !ok {
		t.Fatalf("other instance claim = %v, %v", ok, err)
	}
	if ok, err := s.ClaimReleaseHookDelivery(ctx, &domain.ReleaseHookDelivery{InstanceID: "ins_1", EventID: "ev2"}); err != nil || !ok {
		t.Fatalf("other event claim = %v, %v", ok, err)
	}

	got, err := s.GetReleaseHookDelivery(ctx, "ins_1", "ev1")
	if err != nil || got.Status != domain.ReleaseHookPending || got.Tool != "flow" || got.Tag != "v1.2.3" || got.CreatedAt.IsZero() {
		t.Fatalf("pending delivery = %+v, %v", got, err)
	}

	d.Status, d.Attempts, d.Error = domain.ReleaseHookFailed, 3, "the work item could not be saved"
	if err := s.FinishReleaseHookDelivery(ctx, d); err != nil {
		t.Fatal(err)
	}
	got, err = s.GetReleaseHookDelivery(ctx, "ins_1", "ev1")
	if err != nil || got.Status != domain.ReleaseHookFailed || got.Attempts != 3 || got.Error != d.Error || got.Tool != "flow" {
		t.Fatalf("finished delivery = %+v, %v", got, err)
	}
	// A finished delivery still blocks a new claim.
	if ok, err := s.ClaimReleaseHookDelivery(ctx, &domain.ReleaseHookDelivery{InstanceID: "ins_1", EventID: "ev1"}); err != nil || ok {
		t.Fatalf("claim after finish = %v, %v; want false", ok, err)
	}
	if err := s.FinishReleaseHookDelivery(ctx, &domain.ReleaseHookDelivery{InstanceID: "ins_9", EventID: "x", Status: domain.ReleaseHookQueued}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("finish unknown: err = %v, want ErrNotFound", err)
	}
}
