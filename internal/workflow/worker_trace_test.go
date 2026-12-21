// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	adjutantv1 "github.com/Work-Fort/Proto/gen/go/workfort/adjutant/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/tracescrub"
)

const traceImage = "localhost/worker@sha256:1111111111111111111111111111111111111111111111111111111111111111"

func tracePolicy(enabled bool, images ...string) *domain.WorkerTracePolicy {
	p := &domain.WorkerTracePolicy{InstanceID: "ins_wk", Enabled: enabled, Repo: "flow", WorkItemID: "wi_wk"}
	for _, i := range images {
		p.Images = append(p.Images, domain.TraceImage{Image: i})
	}
	return p
}

func traceFixture(t *testing.T, cfg string, policy *domain.WorkerTracePolicy) *workerFixture {
	t.Helper()
	f := newWorkerFixture(t, cfg, `{"combine_repo":"flow"}`, false)
	if policy != nil {
		if err := f.store.PutWorkerTracePolicy(context.Background(), policy); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func traceEnv(t *testing.T, spec domain.WorkerSpec) *adjutantv1.WorkerTraceConfig {
	t.Helper()
	raw, ok := spec.Env[EnvWorkerTrace]
	if !ok {
		return nil
	}
	var cfg adjutantv1.WorkerTraceConfig
	if err := wire.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatalf("%s = %q: %v", EnvWorkerTrace, raw, err)
	}
	return &cfg
}

// With no policy, or a policy that does not cover the spawn, dispatch is what
// it was: no variable, no attempt, no extra audit field.
func TestWorkerTrace_OffLeavesDispatchUnchanged(t *testing.T) {
	cases := map[string]*domain.WorkerTracePolicy{
		"no policy":        nil,
		"disabled":         tracePolicy(false, traceImage),
		"image not listed": tracePolicy(true, "other@sha256:2222222222222222222222222222222222222222222222222222222222222222"),
		"other item": func() *domain.WorkerTracePolicy {
			p := tracePolicy(true, traceImage)
			p.WorkItemID = "wi_other"
			return p
		}(),
		"other repo": func() *domain.WorkerTracePolicy { p := tracePolicy(true, traceImage); p.Repo = "elsewhere"; return p }(),
		"no digest":  tracePolicy(true, "localhost/worker:latest"),
	}
	for name, policy := range cases {
		t.Run(name, func(t *testing.T) {
			f := traceFixture(t, `{"image":"`+traceImage+`","env":{"`+EnvWorkerTrace+`":"{\"enabled\":true}"}}`, policy)
			f.transition(t, "trn_df_start")
			if len(f.launcher.spawns) != 1 {
				t.Fatalf("spawns = %d", len(f.launcher.spawns))
			}
			if _, ok := f.launcher.spawns[0].Env[EnvWorkerTrace]; ok {
				t.Fatalf("env has %s: %v", EnvWorkerTrace, f.launcher.spawns[0].Env)
			}
			if _, err := f.store.LatestWorkerTraceAttempt(context.Background(), "wi_wk"); !errors.Is(err, domain.ErrNotFound) {
				t.Fatalf("attempt stored: %v", err)
			}
			evs, _ := f.store.ListAuditEventsByWorkflow(context.Background(), "ins_wk")
			for _, e := range evs {
				if strings.Contains(string(e.Payload), "trace_attempt_id") {
					t.Fatalf("audit %s mentions an attempt: %s", e.Type, e.Payload)
				}
			}
		})
	}
}

func TestWorkerTrace_OnSetsConfigPerSpawnAndClosesAtTeardown(t *testing.T) {
	ctx := context.Background()
	f := traceFixture(t, `{"image":"`+traceImage+`"}`, tracePolicy(true, traceImage))
	f.transition(t, "trn_df_start")
	cfg := traceEnv(t, f.launcher.spawns[0])
	if cfg == nil || !cfg.Enabled || cfg.AttemptId == "" || cfg.MaxBytes != domain.TraceMaxAttemptBytes {
		t.Fatalf("config = %+v", cfg)
	}
	att, err := f.store.LiveWorkerTraceAttempt(ctx, "wi_wk")
	if err != nil || att.AttemptID != cfg.AttemptId || att.Isolation != domain.TraceIsolationVerified || att.CapabilityHash != "" {
		t.Fatalf("attempt = %+v, %v", att, err)
	}
	var spawnedAudit string
	evs, _ := f.store.ListAuditEventsByWorkflow(ctx, "ins_wk")
	for _, e := range evs {
		if e.Type == domain.AuditEventWorkerSpawned {
			spawnedAudit = string(e.Payload)
		}
	}
	if !strings.Contains(spawnedAudit, cfg.AttemptId) {
		t.Fatalf("spawn audit = %s", spawnedAudit)
	}

	// Review ends the worker: the attempt closes, with no end event it is incomplete.
	f.transition(t, "trn_df_review")
	if att, err = f.store.GetWorkerTraceAttempt(ctx, cfg.AttemptId); err != nil || att.ClosedAt == nil || !att.Incomplete {
		t.Fatalf("attempt after teardown = %+v, %v", att, err)
	}
	// Rework starts a new worker with a new attempt.
	f.transition(t, "trn_df_gate")
	f.reject(t)
	cfg2 := traceEnv(t, f.launcher.spawns[1])
	if cfg2 == nil || cfg2.AttemptId == cfg.AttemptId {
		t.Fatalf("second config = %+v, first %+v", cfg2, cfg)
	}
}

func TestWorkerTrace_FailedSpawnClosesAttempt(t *testing.T) {
	f := traceFixture(t, `{"image":"`+traceImage+`"}`, tracePolicy(true, traceImage))
	f.launcher.spawnErr = errors.New("boom")
	f.transition(t, "trn_df_start")
	if _, err := f.store.LiveWorkerTraceAttempt(context.Background(), "wi_wk"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("an attempt stayed open after a failed spawn: %v", err)
	}
}

func TestWorkerTrace_KernelPair(t *testing.T) {
	p := tracePolicy(true)
	p.Images = []domain.TraceImage{{Image: traceImage, Kernel: "k-canary"}}
	f := traceFixture(t, `{"image":"`+traceImage+`","kernel":"k-other"}`, p)
	f.transition(t, "trn_df_start")
	if traceEnv(t, f.launcher.spawns[0]) != nil {
		t.Fatal("a kernel that is not paired with the image got a config")
	}
	f2 := traceFixture(t, `{"image":"`+traceImage+`","kernel":"k-canary"}`, p)
	f2.transition(t, "trn_df_start")
	if traceEnv(t, f2.launcher.spawns[0]) == nil {
		t.Fatal("the paired kernel got no config")
	}
}

// appendFixture is a traced item with an issued capability.
func appendFixture(t *testing.T) (*workerFixture, *domain.WorkerTraceAttempt, string) {
	t.Helper()
	f := traceFixture(t, `{"image":"`+traceImage+`","worker_identity":["flow-dev"]}`, tracePolicy(true, traceImage))
	f.transition(t, "trn_df_start")
	att, err := f.store.LiveWorkerTraceAttempt(context.Background(), "wi_wk")
	if err != nil {
		t.Fatal(err)
	}
	const capability = "capability-for-tests"
	if err := f.store.SetWorkerTraceCapability(context.Background(), att.AttemptID, TraceCapabilityHash(capability)); err != nil {
		t.Fatal(err)
	}
	return f, att, capability
}

func evStart(attempt string, seq int64, task string) *adjutantv1.WorkerTraceEvent {
	return &adjutantv1.WorkerTraceEvent{Version: 1, AttemptId: attempt, Seq: seq, Body: &adjutantv1.WorkerTraceEvent_Start{Start: &adjutantv1.WorkerTraceStart{Task: task}}}
}

func evText(attempt string, seq int64, text string) *adjutantv1.WorkerTraceEvent {
	return &adjutantv1.WorkerTraceEvent{Version: 1, AttemptId: attempt, Seq: seq, Body: &adjutantv1.WorkerTraceEvent_AssistantText{AssistantText: &adjutantv1.WorkerTraceAssistantText{Text: text}}}
}

func TestWorkerTrace_Authorize(t *testing.T) {
	f, att, capability := appendFixture(t)
	ctx := context.Background()
	if got, err := f.svc.AuthorizeTraceAppend(ctx, "wi_wk", capability, []string{"Flow-Dev"}); err != nil || got.AttemptID != att.AttemptID {
		t.Fatalf("worker with the capability: %v", err)
	}
	for name, c := range map[string]struct {
		capability string
		callers    []string
		item       string
	}{
		"no capability":    {"", []string{"flow-dev"}, "wi_wk"},
		"wrong capability": {"nope", []string{"flow-dev"}, "wi_wk"},
		"not the worker":   {capability, []string{"flow-lead"}, "wi_wk"},
		"nobody":           {capability, nil, "wi_wk"},
		"other item":       {capability, []string{"flow-dev"}, "wi_other"},
	} {
		if _, err := f.svc.AuthorizeTraceAppend(ctx, c.item, c.capability, c.callers); !errors.Is(err, ErrTraceForbidden) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A policy that was turned off stops appends at once.
	if err := f.store.PutWorkerTracePolicy(ctx, tracePolicy(false, traceImage)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.AuthorizeTraceAppend(ctx, "wi_wk", capability, []string{"flow-dev"}); !errors.Is(err, ErrTraceForbidden) {
		t.Errorf("policy off: %v", err)
	}
}

func TestWorkerTrace_AppendScrubsValidatesAndIsIdempotent(t *testing.T) {
	f, att, _ := appendFixture(t)
	ctx := context.Background()
	id := att.AttemptID
	secret := "sfk_abcdefgh12345678"

	resp, err := f.svc.AppendWorkerTrace(ctx, att, &flowv1.AppendWorkerTraceRequest{AttemptId: id, Events: []*adjutantv1.WorkerTraceEvent{
		evStart(id, 1, "task "+secret), evText(id, 2, "says "+secret),
	}})
	if err != nil || resp.AcceptedThroughSeq != 2 {
		t.Fatalf("append = %v, %v", resp, err)
	}
	evs, _ := f.store.ListWorkerTraceEvents(ctx, id, 0, 10)
	for _, e := range evs {
		if strings.Contains(e.JSON, secret) || !strings.Contains(e.JSON, "REDACTED") {
			t.Fatalf("stored event %d: %s", e.Seq, e.JSON)
		}
	}
	if a, _ := f.store.GetWorkerTraceAttempt(ctx, id); a.Redactions[tracescrub.KindSharkfin] != 2 {
		t.Fatalf("redactions = %v", a.Redactions)
	}

	// An identical retry is accepted again and counts nothing twice.
	again := &flowv1.AppendWorkerTraceRequest{AttemptId: id, Events: []*adjutantv1.WorkerTraceEvent{evText(id, 2, "says "+secret), evText(id, 3, "next")}}
	if resp, err = f.svc.AppendWorkerTrace(ctx, att, again); err != nil || resp.AcceptedThroughSeq != 3 {
		t.Fatalf("retry = %v, %v", resp, err)
	}
	if a, _ := f.store.GetWorkerTraceAttempt(ctx, id); a.Redactions[tracescrub.KindSharkfin] != 2 {
		t.Fatalf("redactions after a retry = %v", a.Redactions)
	}
	// A different event at a stored seq, and a gap.
	var appendErr *TraceAppendError
	_, err = f.svc.AppendWorkerTrace(ctx, att, &flowv1.AppendWorkerTraceRequest{AttemptId: id, Events: []*adjutantv1.WorkerTraceEvent{evText(id, 3, "different")}})
	if !errors.As(err, &appendErr) || appendErr.Code != flowv1.WorkerTraceErrorCode_WORKER_TRACE_ERROR_CODE_CONFLICT || appendErr.AcceptedSeq != 3 {
		t.Fatalf("conflict: %v", err)
	}
	_, err = f.svc.AppendWorkerTrace(ctx, att, &flowv1.AppendWorkerTraceRequest{AttemptId: id, Events: []*adjutantv1.WorkerTraceEvent{evText(id, 9, "far")}})
	if !errors.As(err, &appendErr) || appendErr.Code != flowv1.WorkerTraceErrorCode_WORKER_TRACE_ERROR_CODE_GAP {
		t.Fatalf("gap: %v", err)
	}

	// Malformed requests never echo content.
	bad := map[string][]*adjutantv1.WorkerTraceEvent{
		"wrong version":         {{Version: 2, AttemptId: id, Seq: 4, Body: evText(id, 4, "").Body}},
		"other attempt":         {evText("other", 4, secret)},
		"no body":               {{Version: 1, AttemptId: id, Seq: 4}},
		"second start":          {evStart(id, 4, secret)},
		"not contiguous":        {evText(id, 4, secret), evText(id, 6, secret)},
		"end not last":          {{Version: 1, AttemptId: id, Seq: 4, Body: &adjutantv1.WorkerTraceEvent_End{End: &adjutantv1.WorkerTraceEnd{}}}, evText(id, 5, secret)},
		"result without a call": {{Version: 1, AttemptId: id, Seq: 4, Body: &adjutantv1.WorkerTraceEvent_ToolResult{ToolResult: &adjutantv1.WorkerTraceToolResult{CallId: "nope", Text: secret}}}},
	}
	for name, events := range bad {
		_, err := f.svc.AppendWorkerTrace(ctx, att, &flowv1.AppendWorkerTraceRequest{AttemptId: id, Events: events})
		if err == nil || strings.Contains(err.Error(), secret) {
			t.Errorf("%s: %v", name, err)
		} else if !errors.Is(err, ErrTraceBadRequest) && !errors.Is(err, ErrTraceForbidden) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := f.svc.AppendWorkerTrace(ctx, att, &flowv1.AppendWorkerTraceRequest{AttemptId: "old", Events: []*adjutantv1.WorkerTraceEvent{evText("old", 4, "x")}}); !errors.Is(err, ErrTraceForbidden) {
		t.Errorf("another attempt id: %v", err)
	}
}

func TestWorkerTrace_LimitsMarkTheAttemptIncomplete(t *testing.T) {
	f, att, _ := appendFixture(t)
	ctx := context.Background()
	id := att.AttemptID
	var large *TraceTooLargeError

	big := evText(id, 1, strings.Repeat("a", domain.TraceMaxEventBytes+1))
	if _, err := f.svc.AppendWorkerTrace(ctx, att, &flowv1.AppendWorkerTraceRequest{AttemptId: id, Events: []*adjutantv1.WorkerTraceEvent{big}}); !errors.As(err, &large) {
		t.Fatalf("event over 64 KiB: %v", err)
	}
	if a, _ := f.store.GetWorkerTraceAttempt(ctx, id); !a.MarkedPartial || !a.Incomplete {
		t.Fatalf("attempt = %+v", a)
	}
	many := make([]*adjutantv1.WorkerTraceEvent, domain.TraceMaxEventsPerRequest+1)
	for i := range many {
		many[i] = evText(id, int64(i+1), "x")
	}
	if _, err := f.svc.AppendWorkerTrace(ctx, att, &flowv1.AppendWorkerTraceRequest{AttemptId: id, Events: many}); !errors.As(err, &large) {
		t.Fatalf("257 events: %v", err)
	}
	// 20 events of 60 KiB are over the 1 MiB request limit.
	heavy := []*adjutantv1.WorkerTraceEvent{evStart(id, 1, strings.Repeat("b", 60<<10))}
	for i := 2; i <= 20; i++ {
		heavy = append(heavy, evText(id, int64(i), strings.Repeat("b", 60<<10)))
	}
	if _, err := f.svc.AppendWorkerTrace(ctx, att, &flowv1.AppendWorkerTraceRequest{AttemptId: id, Events: heavy}); !errors.As(err, &large) {
		t.Fatalf("1 MiB request: %v", err)
	}
	if large.AcceptedSeq != 0 {
		t.Fatalf("accepted = %d", large.AcceptedSeq)
	}
}

func TestWorkerTrace_ListPagesAndAudits(t *testing.T) {
	f, att, _ := appendFixture(t)
	ctx := context.Background()
	id := att.AttemptID
	end := &adjutantv1.WorkerTraceEvent{Version: 1, AttemptId: id, Seq: 4, Body: &adjutantv1.WorkerTraceEvent_End{End: &adjutantv1.WorkerTraceEnd{Status: adjutantv1.WorkerTraceEndStatus_WORKER_TRACE_END_STATUS_COMPLETE}}}
	if _, err := f.svc.AppendWorkerTrace(ctx, att, &flowv1.AppendWorkerTraceRequest{AttemptId: id, Events: []*adjutantv1.WorkerTraceEvent{
		evStart(id, 1, "t"), evText(id, 2, "a"), evText(id, 3, "b"), end}}); err != nil {
		t.Fatal(err)
	}
	p1, err := f.svc.ListWorkerTrace(ctx, "wi_wk", "kaz", &flowv1.ListWorkerTraceRequest{PageSize: 3})
	if err != nil || len(p1.Events) != 3 || p1.NextPageToken == "" || p1.Complete {
		t.Fatalf("page 1 = %+v, %v", p1, err)
	}
	p2, err := f.svc.ListWorkerTrace(ctx, "wi_wk", "kaz", &flowv1.ListWorkerTraceRequest{AttemptId: id, PageSize: 3, PageToken: p1.NextPageToken})
	if err != nil || len(p2.Events) != 1 || p2.NextPageToken != "" || !p2.Complete {
		t.Fatalf("page 2 = %+v, %v", p2, err)
	}
	if _, err := f.svc.ListWorkerTrace(ctx, "wi_wk", "kaz", &flowv1.ListWorkerTraceRequest{AttemptId: "nope"}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown attempt: %v", err)
	}
	if _, err := f.svc.ListWorkerTrace(ctx, "wi_wk", "kaz", &flowv1.ListWorkerTraceRequest{PageToken: "x"}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("bad token: %v", err)
	}
	if n := auditTypes(t, f.store, "ins_wk")[domain.AuditEventWorkerTraceRead]; n != 2 {
		t.Fatalf("worker_trace_read audits = %d, want 2", n)
	}
	evs, _ := f.store.ListAuditEventsByWorkflow(ctx, "ins_wk")
	for _, e := range evs {
		if e.Type == domain.AuditEventWorkerTraceRead && strings.Contains(string(e.Payload), `"a"`) && strings.Contains(string(e.Payload), "assistant_text") {
			t.Fatalf("audit carries event content: %s", e.Payload)
		}
	}
}

func TestWorkerTrace_ReconcilerDeletesExpiredTraces(t *testing.T) {
	f, att, _ := appendFixture(t)
	ctx := context.Background()
	if _, err := f.svc.AppendWorkerTrace(ctx, att, &flowv1.AppendWorkerTraceRequest{AttemptId: att.AttemptID, Events: []*adjutantv1.WorkerTraceEvent{evStart(att.AttemptID, 1, "t")}}); err != nil {
		t.Fatal(err)
	}
	f.transition(t, "trn_df_review") // closes it, incomplete: kept 7 days
	now := time.Now()
	f.svc.workers.now = func() time.Time { return now.Add(6 * 24 * time.Hour) }
	f.svc.pruneTraces(ctx)
	if _, err := f.store.GetWorkerTraceAttempt(ctx, att.AttemptID); err != nil {
		t.Fatalf("deleted after 6 days: %v", err)
	}
	f.svc.workers.now = func() time.Time { return now.Add(8 * 24 * time.Hour) }
	f.svc.pruneTraces(ctx)
	if _, err := f.store.GetWorkerTraceAttempt(ctx, att.AttemptID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("kept after 8 days: %v", err)
	}
}
