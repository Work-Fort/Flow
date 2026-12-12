// SPDX-License-Identifier: GPL-2.0-only
package audit_test

import (
	"context"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/audit"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
)

func seedVocabAndProject(t *testing.T, s domain.Store, id, name string, retentionDays *int) {
	t.Helper()
	ctx := context.Background()
	voc, err := s.GetVocabularyByName(ctx, "sdlc")
	if err != nil {
		voc = &domain.Vocabulary{ID: "voc_sdlc", Name: "sdlc", Description: "SDLC", ReleaseEvent: "done"}
		if err := s.CreateVocabulary(ctx, voc); err != nil {
			t.Fatalf("CreateVocabulary: %v", err)
		}
	}
	if err := s.CreateProject(ctx, &domain.Project{
		ID:            id,
		Name:          name,
		ChannelName:   "#" + name,
		VocabularyID:  voc.ID,
		RetentionDays: retentionDays,
	}); err != nil {
		t.Fatalf("CreateProject(%s): %v", name, err)
	}
}

func TestRetentionPruner_PruneOnceAndRun(t *testing.T) {
	s, err := sqlite.Open("")
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer s.Close()

	ctx := context.Background()
	seven := 7
	seedVocabAndProject(t, s, "prj_temp", "temp-proj", &seven)
	seedVocabAndProject(t, s, "prj_perm", "perm-proj", nil)

	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	events := []*domain.AuditEvent{
		{OccurredAt: now.Add(-10 * 24 * time.Hour), Type: domain.AuditEventAgentClaimed, AgentID: "a1", WorkflowID: "wf-expired", Project: "temp-proj"},
		{OccurredAt: now.Add(-3 * 24 * time.Hour), Type: domain.AuditEventAgentReleased, AgentID: "a1", WorkflowID: "wf-fresh", Project: "temp-proj"},
		{OccurredAt: now.Add(-365 * 24 * time.Hour), Type: domain.AuditEventAgentClaimed, AgentID: "a2", WorkflowID: "wf-perm", Project: "perm-proj"},
	}
	for _, ev := range events {
		if err := s.RecordAuditEvent(ctx, ev); err != nil {
			t.Fatalf("RecordAuditEvent: %v", err)
		}
	}

	tick := make(chan time.Time, 1)
	pruner := audit.NewRetentionPruner(audit.RetentionConfig{
		Projects: s,
		Audit:    s,
		Interval: time.Hour,
		Now:      func() time.Time { return now },
		Tick:     tick,
	})

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go pruner.Run(runCtx)

	tick <- now
	pruner.WaitForTick(1)

	tempEvs, err := s.ListAuditEventsByProject(ctx, "temp-proj")
	if err != nil {
		t.Fatalf("ListAuditEventsByProject(temp-proj): %v", err)
	}
	if len(tempEvs) != 1 || tempEvs[0].WorkflowID != "wf-fresh" {
		t.Fatalf("temp-proj remaining = %+v, want [wf-fresh]", tempEvs)
	}

	permEvs, err := s.ListAuditEventsByProject(ctx, "perm-proj")
	if err != nil {
		t.Fatalf("ListAuditEventsByProject(perm-proj): %v", err)
	}
	if len(permEvs) != 1 || permEvs[0].WorkflowID != "wf-perm" {
		t.Fatalf("perm-proj remaining = %+v, want [wf-perm]", permEvs)
	}

	// Subsequent pass is a clean no-op.
	deleted, err := pruner.PruneOnce(ctx)
	if err != nil || deleted != 0 {
		t.Fatalf("second PruneOnce = (%d, %v), want (0, nil)", deleted, err)
	}
}
