// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunConfigObjects runs the contract tests of the writes config as code
// needs: in-place template updates, vocabulary update and delete, instance
// delete and the deployed-from-config marks.
func RunConfigObjects(t *testing.T, open func(t *testing.T) domain.Store) {
	t.Run("TemplateUpdateInPlace", func(t *testing.T) { testTemplateUpdateInPlace(t, newPlan(t, open(t))) })
	t.Run("TemplateStepInUse", func(t *testing.T) { testTemplateStepInUse(t, newPlan(t, open(t))) })
	t.Run("TemplateHistoryRefs", func(t *testing.T) { testTemplateHistoryRefs(t, newPlan(t, open(t))) })
	t.Run("Vocabulary", func(t *testing.T) { testVocabularyUpdateDelete(t, newPlan(t, open(t))) })
	t.Run("DeleteInstance", func(t *testing.T) { testDeleteInstance(t, newPlan(t, open(t))) })
	t.Run("ConfigDeployed", func(t *testing.T) { testConfigDeployed(t, newPlan(t, open(t))) })
}

func stepKeys(t *testing.T, s domain.Store, tplID string) map[string]string {
	t.Helper()
	tpl, err := s.GetTemplate(context.Background(), tplID)
	must(t, err)
	out := map[string]string{}
	for _, st := range tpl.Steps {
		out[st.ID] = st.Key + "/" + st.Name
	}
	for _, tr := range tpl.Transitions {
		out[tr.ID] = tr.Key + ":" + tr.FromStepID + "->" + tr.ToStepID
	}
	return out
}

// testTemplateUpdateInPlace: a template with work items can be updated;
// steps keep their IDs, keys can be swapped and new steps added.
func testTemplateUpdateInPlace(t *testing.T, p *plan) {
	ctx := p.ctx
	w := p.item("insA", "", "")
	tpl, err := p.s.GetTemplate(ctx, "tpl_m")
	must(t, err)
	// Swap the step keys, rename, and add a step and a transition.
	tpl.Steps[0].Key, tpl.Steps[1].Key = "done", "todo"
	tpl.Steps[0].Name = "Backlog"
	tpl.Steps = append(tpl.Steps, domain.Step{ID: "stp_m_qa", TemplateID: "tpl_m", Key: "qa", Name: "QA", Type: domain.StepTypeGate, Position: 2,
		Approval: &domain.ApprovalConfig{Mode: domain.ApprovalModeAny, RequiredApprovers: 1, ApproverRoleID: "r", RejectionStepID: "stp_m_todo"}})
	tpl.Transitions = append(tpl.Transitions, domain.Transition{ID: "trn_m_qa", TemplateID: "tpl_m", Key: "qa", Name: "QA",
		FromStepID: "stp_m_done", ToStepID: "stp_m_qa"})
	must(t, p.s.UpdateTemplate(ctx, tpl))
	got := stepKeys(t, p.s, "tpl_m")
	want := map[string]string{
		"stp_m_todo": "done/Backlog", "stp_m_done": "todo/Done", "stp_m_qa": "qa/QA",
		"trn_m_finish": "finish:stp_m_todo->stp_m_done", "trn_m_qa": "qa:stp_m_done->stp_m_qa",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q (all: %v)", k, got[k], v, got)
		}
	}
	after, err := p.s.GetWorkItem(ctx, w.ID)
	must(t, err)
	if after.CurrentStepID != "stp_m_todo" {
		t.Errorf("work item moved to %s", after.CurrentStepID)
	}
	tpl, err = p.s.GetTemplate(ctx, "tpl_m")
	must(t, err)
	for _, st := range tpl.Steps {
		if st.ID == "stp_m_qa" && (st.Approval == nil || st.Approval.RejectionStepID != "stp_m_todo") {
			t.Errorf("qa approval = %+v", st.Approval)
		}
	}

	// A step ID of another template is refused.
	must(t, p.s.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl_other", Name: "other", Version: 1,
		Steps: []domain.Step{{ID: "stp_other", TemplateID: "tpl_other", Key: "x", Name: "X", Type: domain.StepTypeTask}}}))
	tpl.Steps = append(tpl.Steps, domain.Step{ID: "stp_other", TemplateID: "tpl_m", Key: "stolen", Name: "S", Type: domain.StepTypeTask, Position: 9})
	if err := p.s.UpdateTemplate(ctx, tpl); !errors.Is(err, domain.ErrValidation) {
		t.Errorf("foreign step ID: err = %v", err)
	}
}

// testTemplateStepInUse: dropping a step that holds work items is refused
// and changes nothing; without items it goes.
func testTemplateStepInUse(t *testing.T, p *plan) {
	ctx := p.ctx
	w := p.item("insB", "", "")
	must(t, p.s.UpdateWorkItem(ctx, func() *domain.WorkItem { w.CurrentStepID = "stp_m_done"; return w }()))
	tpl, err := p.s.GetTemplate(ctx, "tpl_m")
	must(t, err)
	tpl.Name = "renamed"
	tpl.Steps = tpl.Steps[:1] // drops "done"
	tpl.Transitions = nil
	err = p.s.UpdateTemplate(ctx, tpl)
	if !errors.Is(err, domain.ErrHasDependencies) {
		t.Fatalf("err = %v, want ErrHasDependencies", err)
	}
	unchanged, err := p.s.GetTemplate(ctx, "tpl_m")
	must(t, err)
	if unchanged.Name != "m" || len(unchanged.Steps) != 2 || len(unchanged.Transitions) != 1 {
		t.Errorf("refused update changed the template: %+v", unchanged)
	}
	w.CurrentStepID = "stp_m_todo"
	must(t, p.s.UpdateWorkItem(ctx, w))
	must(t, p.s.UpdateTemplate(ctx, tpl))
	if got := stepKeys(t, p.s, "tpl_m"); len(got) != 1 {
		t.Errorf("after drop: %v", got)
	}
}

// testTemplateHistoryRefs: steps and transitions that history refers to
// can't be dropped.
func testTemplateHistoryRefs(t *testing.T, p *plan) {
	ctx := p.ctx
	w := p.item("insC", "", "")
	must(t, p.s.RecordTransition(ctx, &domain.TransitionHistory{ID: "th_1", WorkItemID: w.ID, FromStepID: "stp_m_todo",
		ToStepID: "stp_m_done", TransitionID: "trn_m_finish", TriggeredBy: "x", Timestamp: time.Now().UTC()}))
	tpl, err := p.s.GetTemplate(ctx, "tpl_m")
	must(t, err)
	tpl.Transitions = nil
	if err := p.s.UpdateTemplate(ctx, tpl); !errors.Is(err, domain.ErrHasDependencies) {
		t.Errorf("drop transition in history: err = %v", err)
	}
	tpl, err = p.s.GetTemplate(ctx, "tpl_m")
	must(t, err)
	tpl.Steps = tpl.Steps[:1]
	if err := p.s.UpdateTemplate(ctx, tpl); !errors.Is(err, domain.ErrHasDependencies) {
		t.Errorf("drop step in history: err = %v", err)
	}
}

func testVocabularyUpdateDelete(t *testing.T, p *plan) {
	ctx := p.ctx
	v := &domain.Vocabulary{ID: "voc_x", Key: "x", Name: "X", Events: []domain.VocabularyEvent{
		{ID: "vev_1", VocabularyID: "voc_x", EventType: "a", MessageTemplate: "A"},
	}}
	must(t, p.s.CreateVocabulary(ctx, v))
	v.Name, v.Description, v.ReleaseEvent = "X2", "desc", "b"
	v.Events = []domain.VocabularyEvent{
		{ID: "vev_2", VocabularyID: "voc_x", EventType: "b", MessageTemplate: "B", MetadataKeys: []string{"k"}},
		{ID: "vev_3", VocabularyID: "voc_x", EventType: "c", MessageTemplate: "C"},
	}
	must(t, p.s.UpdateVocabulary(ctx, v))
	got, err := p.s.GetVocabularyByKey(ctx, "x")
	must(t, err)
	if got.Name != "X2" || got.Description != "desc" || got.ReleaseEvent != "b" || len(got.Events) != 2 ||
		got.Events[0].EventType != "b" || len(got.Events[0].MetadataKeys) != 1 {
		t.Errorf("updated vocabulary = %+v", got)
	}
	if err := p.s.UpdateVocabulary(ctx, &domain.Vocabulary{ID: "voc_missing", Name: "m"}); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("update missing: err = %v", err)
	}
	// In use by a project: refused.
	if err := p.s.DeleteVocabulary(ctx, "voc_m"); !errors.Is(err, domain.ErrHasDependencies) {
		t.Errorf("delete used vocabulary: err = %v", err)
	}
	must(t, p.s.MarkConfigDeployed(ctx, domain.ConfigKindVocabulary, "voc_x", "apply"))
	must(t, p.s.DeleteVocabulary(ctx, "voc_x"))
	if _, err := p.s.GetVocabulary(ctx, "voc_x"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("deleted vocabulary: err = %v", err)
	}
	if ok, err := p.s.IsConfigDeployed(ctx, domain.ConfigKindVocabulary, "voc_x"); err != nil || ok {
		t.Errorf("mark survived delete: %v %v", ok, err)
	}
	if err := p.s.DeleteVocabulary(ctx, "voc_x"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("delete again: err = %v", err)
	}
}

func testDeleteInstance(t *testing.T, p *plan) {
	ctx := p.ctx
	must(t, p.s.CreateInstance(ctx, &domain.WorkflowInstance{ID: "insD", TemplateID: "tpl_m", TemplateVersion: 1, TeamID: "t1", Name: "insD",
		Status: domain.InstanceStatusActive, IntegrationConfigs: []domain.IntegrationConfig{{ID: "ic_d", InstanceID: "insD", AdapterType: "combine"}}}))
	p.item("insA", "", "")
	if err := p.s.DeleteInstance(ctx, "insA"); !errors.Is(err, domain.ErrHasDependencies) {
		t.Errorf("delete instance with items: err = %v", err)
	}
	if _, err := p.s.GetInstance(ctx, "insA"); err != nil {
		t.Errorf("refused delete removed the instance: %v", err)
	}
	must(t, p.s.MarkConfigDeployed(ctx, domain.ConfigKindInstance, "insD", "apply"))
	must(t, p.s.DeleteInstance(ctx, "insD"))
	if _, err := p.s.GetInstance(ctx, "insD"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("deleted instance: err = %v", err)
	}
	if ok, _ := p.s.IsConfigDeployed(ctx, domain.ConfigKindInstance, "insD"); ok {
		t.Error("mark survived delete")
	}
	if err := p.s.DeleteInstance(ctx, "insD"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("delete again: err = %v", err)
	}
}

func testConfigDeployed(t *testing.T, p *plan) {
	ctx := p.ctx
	ok, err := p.s.IsConfigDeployed(ctx, domain.ConfigKindTemplate, "tpl_m")
	if err != nil || ok {
		t.Fatalf("fresh: %v %v", ok, err)
	}
	must(t, p.s.MarkConfigDeployed(ctx, domain.ConfigKindTemplate, "tpl_m", "alice"))
	must(t, p.s.MarkConfigDeployed(ctx, domain.ConfigKindTemplate, "tpl_m", "bob")) // again: upsert
	if ok, err := p.s.IsConfigDeployed(ctx, domain.ConfigKindTemplate, "tpl_m"); err != nil || !ok {
		t.Errorf("marked: %v %v", ok, err)
	}
	if ok, _ := p.s.IsConfigDeployed(ctx, domain.ConfigKindProject, "tpl_m"); ok {
		t.Error("marks are per kind")
	}
	must(t, p.s.UnmarkConfigDeployed(ctx, domain.ConfigKindTemplate, "tpl_m"))
	if ok, _ := p.s.IsConfigDeployed(ctx, domain.ConfigKindTemplate, "tpl_m"); ok {
		t.Error("unmark")
	}
}
