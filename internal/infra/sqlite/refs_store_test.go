// SPDX-License-Identifier: Apache-2.0
package sqlite_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/workflow"
)

func TestGetStepAndTransition(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := workflow.SeedBuiltinTemplates(ctx, store); err != nil {
		t.Fatal(err)
	}
	tpl, err := store.GetTemplate(ctx, workflow.BuiltinDualForgeSDLCTemplateID)
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range tpl.Steps {
		got, err := store.GetStep(ctx, want.ID)
		if err != nil {
			t.Fatalf("GetStep(%s): %v", want.ID, err)
		}
		if (got.Approval == nil) != (want.Approval == nil) {
			t.Fatalf("GetStep(%s) approval = %+v, want %+v", want.ID, got.Approval, want.Approval)
		}
		if want.Approval != nil && !reflect.DeepEqual(got.Approval, want.Approval) {
			t.Errorf("GetStep(%s) approval = %+v, want %+v", want.ID, got.Approval, want.Approval)
		}
		got.Approval, want.Approval = nil, nil
		if *got != want {
			t.Errorf("GetStep = %+v, want %+v", *got, want)
		}
	}
	for _, want := range tpl.Transitions {
		got, err := store.GetTransition(ctx, want.ID)
		if err != nil {
			t.Fatalf("GetTransition(%s): %v", want.ID, err)
		}
		if *got != want {
			t.Errorf("GetTransition = %+v, want %+v", *got, want)
		}
	}

	if _, err := store.GetStep(ctx, "stp_missing"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("GetStep(missing) err = %v", err)
	}
	if _, err := store.GetTransition(ctx, "trn_missing"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("GetTransition(missing) err = %v", err)
	}
}
