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

// RunTemplateImports runs the contract tests of imported templates.
func RunTemplateImports(t *testing.T, open func(t *testing.T) domain.Store) {
	s, ctx := open(t), context.Background()
	template := func(id, key string) *domain.WorkflowTemplate {
		return &domain.WorkflowTemplate{
			ID: "tpl_" + id, Key: key, Name: "Imported", Version: 1,
			Steps: []domain.Step{{ID: "stp_" + id, TemplateID: "tpl_" + id, Key: "open", Name: "Open", Type: domain.StepTypeTask}},
			Transitions: []domain.Transition{{ID: "trn_" + id, TemplateID: "tpl_" + id, Key: "stay", Name: "Stay", FromStepID: "stp_" + id, ToStepID: "stp_" + id,
				RequiredRoleID: domain.SlotRef("who")}},
			IntegrationHooks: []domain.IntegrationHook{{ID: "ih_" + id, TemplateID: "tpl_" + id, TransitionID: "trn_" + id, Event: "on_transition", AdapterType: "flow", Action: "require_reason"}},
		}
	}
	provenance := func(key string) *domain.TemplateImport {
		return &domain.TemplateImport{SourceID: "cat_1", SourceName: "Armory", EntryID: "e", EntryLabel: "E", EntryVersion: "1.0.0",
			EntryDigest: "sha256:e", BundleDigest: "sha256:b", Key: key, Kept: []byte(`{"slots":[{"key":"who"}]}`)}
	}
	find := func(key string) (*domain.TemplateImport, error) {
		return s.FindTemplateImport(ctx, "cat_1", "e", "sha256:e", key)
	}

	if _, err := find("release"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("find before the import: %v", err)
	}
	imp := provenance("release")
	if err := s.ImportTemplate(ctx, template("1", "release"), imp); err != nil {
		t.Fatal(err)
	}
	got, err := find("release")
	if err != nil || fmt.Sprintf("%+v", *got) != fmt.Sprintf("%+v", *imp) {
		t.Errorf("import = %+v, %v, want %+v", got, err, imp)
	}
	if byID, err := s.GetTemplateImport(ctx, "tpl_1"); err != nil || fmt.Sprintf("%+v", *byID) != fmt.Sprintf("%+v", *imp) {
		t.Errorf("import by template = %+v, %v, want %+v", byID, err, imp)
	}
	tmpl, err := s.GetTemplate(ctx, "tpl_1")
	if err != nil || !tmpl.Imported || !tmpl.IntegrationHooks[0].Imported || tmpl.Protected || tmpl.Transitions[0].RequiredRoleID != "slot:who" {
		t.Errorf("template = %+v, %v", tmpl, err)
	}

	// Neither a used key nor the same import again leaves anything behind.
	for name, x := range map[string]struct {
		t   *domain.WorkflowTemplate
		imp *domain.TemplateImport
	}{
		"used key":    {template("2", "release"), provenance("other")},
		"same import": {template("2", "other"), provenance("release")},
	} {
		if err := s.ImportTemplate(ctx, x.t, x.imp); !errors.Is(err, domain.ErrAlreadyExists) {
			t.Errorf("%s: %v, want already exists", name, err)
		}
		if _, err := s.GetTemplate(ctx, "tpl_2"); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("%s: the template stayed: %v", name, err)
		}
		if _, err := find("other"); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("%s: the provenance stayed: %v", name, err)
		}
	}

	// The template can change; where it came from stays. An own template isn't one.
	tmpl.Name = "Renamed"
	if err := s.UpdateTemplate(ctx, tmpl); err != nil {
		t.Fatal(err)
	}
	if tmpl, err := s.GetTemplate(ctx, "tpl_1"); err != nil || !tmpl.Imported || tmpl.Name != "Renamed" {
		t.Errorf("changed template = %+v, %v", tmpl, err)
	}
	if err := s.CreateTemplate(ctx, template("3", "own")); err != nil {
		t.Fatal(err)
	}
	if own, err := s.GetTemplate(ctx, "tpl_3"); err != nil || own.Imported || own.IntegrationHooks[0].Imported {
		t.Errorf("own template = %+v, %v", own, err)
	}
	if _, err := s.GetTemplateImport(ctx, "tpl_3"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("import of an own template: %v, want not found", err)
	}

	// Once it is deleted, it can be imported again.
	if err := s.DeleteTemplate(ctx, "tpl_1"); err != nil {
		t.Fatal(err)
	}
	if _, err := find("release"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("find after the deletion: %v", err)
	}
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Go(func() {
			errs[i] = s.ImportTemplate(ctx, template(fmt.Sprintf("again%d", i), "release"), provenance("release"))
		})
	}
	wg.Wait()
	created := 0
	for _, err := range errs {
		if err == nil {
			created++
		} else if !errors.Is(err, domain.ErrAlreadyExists) {
			t.Errorf("import at the same time: %v", err)
		}
	}
	if created != 1 {
		t.Errorf("%d of the imports at the same time created a template, want 1", created)
	}
}
