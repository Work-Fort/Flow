// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunWorkerTraces runs the WorkerTraceStore contract tests.
func RunWorkerTraces(t *testing.T, open func(t *testing.T) domain.Store) {
	s, ctx := open(t), context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.CreateTemplate(ctx, &domain.WorkflowTemplate{
		ID: "tpl", Name: "t", Version: 1,
		Steps: []domain.Step{{ID: "stp_work", TemplateID: "tpl", Key: "work", Name: "W", Type: domain.StepTypeTask}},
	}))
	must(s.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins", TemplateID: "tpl", TemplateVersion: 1, TeamID: "t", Name: "i"}))
	must(s.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi_t", InstanceID: "ins", Title: "t", CurrentStepID: "stp_work"}))

	// Policy.
	if _, err := s.GetWorkerTracePolicy(ctx, "ins"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("policy without a row: %v", err)
	}
	img := domain.TraceImage{Image: "img@sha256:" + strings.Repeat("0", 64), Kernel: "k1", LaunchPolicy: "lp1"}
	must(s.PutWorkerTracePolicy(ctx, &domain.WorkerTracePolicy{InstanceID: "ins", Enabled: true, Repo: "r", WorkItemID: "wi_t",
		Images: []domain.TraceImage{img}, MaxBytes: 1000, RetentionDays: 3, IncompleteRetentionDays: 1}))
	p, err := s.GetWorkerTracePolicy(ctx, "ins")
	must(err)
	if !p.Enabled || p.Repo != "r" || p.WorkItemID != "wi_t" || len(p.Images) != 1 || p.Images[0] != img || p.MaxBytes != 1000 || p.RetentionDays != 3 {
		t.Fatalf("policy = %+v", p)
	}
	if !p.Allows(img.Image, "k1", "lp1") || p.Allows(img.Image, "k2", "lp1") || p.Allows(img.Image, "k1", "lp2") || p.Allows("other", "k1", "lp1") {
		t.Fatal("allowlist match is wrong")
	}

	// Attempts: a new one supersedes the open one.
	a1 := &domain.WorkerTraceAttempt{AttemptID: "att1", WorkItemID: "wi_t", InstanceID: "ins", Isolation: domain.TraceIsolationVerified,
		MaxBytes: 1000, RetentionDays: 3, IncompleteRetentionDays: 1}
	must(s.CreateWorkerTraceAttempt(ctx, a1))
	live, err := s.LiveWorkerTraceAttempt(ctx, "wi_t")
	must(err)
	if live.AttemptID != "att1" || live.Isolation != domain.TraceIsolationVerified || live.ClosedAt != nil {
		t.Fatalf("live = %+v", live)
	}
	must(s.SetWorkerTraceCapability(ctx, "att1", "hash1"))
	ev := func(seq int64, body string) domain.StoredTraceEvent {
		return domain.StoredTraceEvent{Seq: seq, JSON: body}
	}
	withRedaction := func(e domain.StoredTraceEvent) domain.StoredTraceEvent {
		e.Redactions = map[string]int{"jwt": 1}
		return e
	}
	got, err := s.AppendWorkerTraceEvents(ctx, domain.TraceAppend{AttemptID: "att1", Events: []domain.StoredTraceEvent{withRedaction(ev(1, `{"a":1}`)), ev(2, `{"a":2}`)}})
	if err != nil || got != 2 {
		t.Fatalf("append = %d, %v", got, err)
	}
	// An identical retry changes nothing; a retry with a new tail extends.
	got, err = s.AppendWorkerTraceEvents(ctx, domain.TraceAppend{AttemptID: "att1", Events: []domain.StoredTraceEvent{ev(2, `{"a":2}`), ev(3, `{"a":3}`)}})
	if err != nil || got != 3 {
		t.Fatalf("overlapping append = %d, %v", got, err)
	}
	if got, err = s.AppendWorkerTraceEvents(ctx, domain.TraceAppend{AttemptID: "att1", Events: []domain.StoredTraceEvent{ev(1, `{"a":1}`)}}); err != nil || got != 3 {
		t.Fatalf("identical retry = %d, %v", got, err)
	}
	if got, err = s.AppendWorkerTraceEvents(ctx, domain.TraceAppend{AttemptID: "att1", Events: []domain.StoredTraceEvent{ev(2, `{"a":"x"}`)}}); !errors.Is(err, domain.ErrTraceConflict) || got != 3 {
		t.Fatalf("conflict = %d, %v", got, err)
	}
	if got, err = s.AppendWorkerTraceEvents(ctx, domain.TraceAppend{AttemptID: "att1", Events: []domain.StoredTraceEvent{ev(5, `{}`)}}); !errors.Is(err, domain.ErrTraceGap) || got != 3 {
		t.Fatalf("gap = %d, %v", got, err)
	}
	if _, err = s.AppendWorkerTraceEvents(ctx, domain.TraceAppend{AttemptID: "att1", Events: []domain.StoredTraceEvent{ev(4, string(make([]byte, 2000)))}}); !errors.Is(err, domain.ErrTraceLimit) {
		t.Fatalf("limit = %v", err)
	}
	a, err := s.GetWorkerTraceAttempt(ctx, "att1")
	must(err)
	if a.AcceptedSeq != 3 || a.Redactions["jwt"] != 1 || a.CapabilityHash != "hash1" || a.EndEvent {
		t.Fatalf("attempt = %+v", a)
	}
	evs, err := s.ListWorkerTraceEvents(ctx, "att1", 1, 10)
	must(err)
	if len(evs) != 2 || evs[0].Seq != 2 || evs[1].JSON != `{"a":3}` {
		t.Fatalf("list = %+v", evs)
	}
	if evs, err = s.ListWorkerTraceEvents(ctx, "att1", 0, 1); err != nil || len(evs) != 1 {
		t.Fatalf("limited list = %+v, %v", evs, err)
	}

	a2 := &domain.WorkerTraceAttempt{AttemptID: "att2", WorkItemID: "wi_t", InstanceID: "ins", MaxBytes: 1000, RetentionDays: 3, IncompleteRetentionDays: 1}
	must(s.CreateWorkerTraceAttempt(ctx, a2))
	if live, err = s.LiveWorkerTraceAttempt(ctx, "wi_t"); err != nil || live.AttemptID != "att2" {
		t.Fatalf("live after a restart = %+v, %v", live, err)
	}
	if _, err = s.AppendWorkerTraceEvents(ctx, domain.TraceAppend{AttemptID: "att1", Events: []domain.StoredTraceEvent{ev(4, `{}`)}}); !errors.Is(err, domain.ErrTraceClosed) {
		t.Fatalf("append to a superseded attempt: %v", err)
	}
	if a, err = s.GetWorkerTraceAttempt(ctx, "att1"); err != nil || a.ClosedAt == nil || !a.Incomplete || a.Complete() {
		t.Fatalf("superseded attempt = %+v, %v", a, err)
	}
	if latest, err := s.LatestWorkerTraceAttempt(ctx, "wi_t"); err != nil || latest.AttemptID != "att2" {
		t.Fatalf("latest = %+v, %v", latest, err)
	}

	// Tool results pair with an earlier call; nothing follows an end event.
	call := func(seq int64, kind, id string) domain.StoredTraceEvent {
		return domain.StoredTraceEvent{Seq: seq, JSON: `{"s":` + string(rune('0'+seq)) + `}`, Kind: kind, CallID: id}
	}
	if _, err = s.AppendWorkerTraceEvents(ctx, domain.TraceAppend{AttemptID: "att2", Events: []domain.StoredTraceEvent{call(1, "tool_result", "c1")}}); !errors.Is(err, domain.ErrTraceInvalid) {
		t.Fatalf("result without a call: %v", err)
	}
	if _, err = s.AppendWorkerTraceEvents(ctx, domain.TraceAppend{AttemptID: "att2", Events: []domain.StoredTraceEvent{call(1, "tool_call", "c1"), call(2, "tool_call", "c1")}}); !errors.Is(err, domain.ErrTraceInvalid) {
		t.Fatalf("repeated call id: %v", err)
	}
	if got, err = s.AppendWorkerTraceEvents(ctx, domain.TraceAppend{AttemptID: "att2", Events: []domain.StoredTraceEvent{call(1, "tool_call", "c1")}}); err != nil || got != 1 {
		t.Fatalf("call = %d, %v", got, err)
	}
	if got, err = s.AppendWorkerTraceEvents(ctx, domain.TraceAppend{AttemptID: "att2", Events: []domain.StoredTraceEvent{call(2, "tool_result", "c1")}}); err != nil || got != 2 {
		t.Fatalf("result = %d, %v", got, err)
	}
	if _, err = s.AppendWorkerTraceEvents(ctx, domain.TraceAppend{AttemptID: "att2", Events: []domain.StoredTraceEvent{call(3, "tool_call", "c1")}}); !errors.Is(err, domain.ErrTraceInvalid) {
		t.Fatalf("call id used again in a later append: %v", err)
	}

	// A complete attempt: closing keeps it complete; a limit marks it incomplete.
	if _, err = s.AppendWorkerTraceEvents(ctx, domain.TraceAppend{AttemptID: "att2", Events: []domain.StoredTraceEvent{{Seq: 3, JSON: `{"end":1}`, Kind: "end", End: true, EndComplete: true}}}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.AppendWorkerTraceEvents(ctx, domain.TraceAppend{AttemptID: "att2", Events: []domain.StoredTraceEvent{call(4, "assistant_text", "")}}); !errors.Is(err, domain.ErrTraceConflict) {
		t.Fatalf("event after the end: %v", err)
	}
	closedAt := time.Now().Add(-5 * 24 * time.Hour)
	if n, err := s.CloseWorkerTraceAttempts(ctx, "wi_t", closedAt); err != nil || n != 1 {
		t.Fatalf("close = %d, %v", n, err)
	}
	if a, err = s.GetWorkerTraceAttempt(ctx, "att2"); err != nil || !a.Complete() || a.ClosedAt == nil {
		t.Fatalf("closed attempt = %+v, %v", a, err)
	}
	if n, err := s.CloseWorkerTraceAttempts(ctx, "wi_t", closedAt); err != nil || n != 0 {
		t.Fatalf("second close = %d, %v", n, err)
	}
	if err := s.SetWorkerTraceCapability(ctx, "att2", "x"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("capability of a closed attempt: %v", err)
	}

	// Retention: att1 (incomplete, closed just now, 1 day) and att2 (complete,
	// closed 5 days ago, 3 days) are not both due.
	now := time.Now()
	if n, err := s.PruneWorkerTraces(ctx, now); err != nil || n != 1 {
		t.Fatalf("prune = %d, %v", n, err)
	}
	if _, err := s.GetWorkerTraceAttempt(ctx, "att2"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("expired attempt: %v", err)
	}
	if evs, err = s.ListWorkerTraceEvents(ctx, "att2", 0, 10); err != nil || len(evs) != 0 {
		t.Fatalf("events of an expired attempt = %+v, %v", evs, err)
	}
	if n, err := s.PruneWorkerTraces(ctx, now.Add(48*time.Hour)); err != nil || n != 1 {
		t.Fatalf("second prune = %d, %v", n, err)
	}
	if _, err := s.GetWorkerTraceAttempt(ctx, "att1"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("incomplete attempt after 2 days: %v", err)
	}
}
