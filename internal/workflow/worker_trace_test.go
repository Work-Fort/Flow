// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/base64"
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
		p.Images = append(p.Images, domain.TraceImage{Image: i, Kernel: "k1", LaunchPolicy: "lp1"})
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
			f := traceFixture(t, `{"image":"`+traceImage+`","kernel":"k1","launch_policy":"lp1","env":{"`+EnvWorkerTrace+`":"{\"enabled\":true}"}}`, policy)
			f.transition(t, "trn_df_start")
			if len(f.launcher.spawns) != 1 {
				t.Fatalf("spawns = %d", len(f.launcher.spawns))
			}
			if _, ok := f.launcher.spawns[0].Env[EnvWorkerTrace]; ok {
				t.Fatalf("env has %s: %v", EnvWorkerTrace, f.launcher.spawns[0].Env)
			}
			if n := len(f.launcher.spawns[0].SecretFiles); n != 0 {
				t.Fatalf("secret files = %d", n)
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
	f := traceFixture(t, `{"image":"`+traceImage+`","kernel":"k1","launch_policy":"lp1"}`, tracePolicy(true, traceImage))
	f.transition(t, "trn_df_start")
	cfg := traceEnv(t, f.launcher.spawns[0])
	if cfg == nil || !cfg.Enabled || cfg.AttemptId == "" || cfg.MaxBytes != domain.TraceMaxAttemptBytes {
		t.Fatalf("config = %+v", cfg)
	}
	att, err := f.store.LiveWorkerTraceAttempt(ctx, "wi_wk")
	if err != nil || att.AttemptID != cfg.AttemptId || att.Isolation != domain.TraceIsolationVerified ||
		att.CapabilityHash != TraceCapabilityHash(spawnCapability(t, f, 0)) {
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
	f := traceFixture(t, `{"image":"`+traceImage+`","kernel":"k1","launch_policy":"lp1"}`, tracePolicy(true, traceImage))
	f.launcher.spawnErr = errors.New("boom")
	f.transition(t, "trn_df_start")
	if _, err := f.store.LiveWorkerTraceAttempt(context.Background(), "wi_wk"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("an attempt stayed open after a failed spawn: %v", err)
	}
}

// Only the exact combination that passed the canary is traced.
func TestWorkerTrace_AllowlistNeedsImageKernelAndLaunchPolicy(t *testing.T) {
	entry := domain.TraceImage{Image: traceImage, Kernel: "k1", LaunchPolicy: "lp1"}
	for name, c := range map[string]struct {
		cfg   string
		entry domain.TraceImage
		want  bool
	}{
		"exact":                         {`"kernel":"k1","launch_policy":"lp1"`, entry, true},
		"other kernel":                  {`"kernel":"k2","launch_policy":"lp1"`, entry, false},
		"other launch policy":           {`"kernel":"k1","launch_policy":"lp2"`, entry, false},
		"instance names neither":        {`"network_id":""`, entry, false},
		"entry without a launch policy": {`"kernel":"k1"`, domain.TraceImage{Image: traceImage, Kernel: "k1"}, false},
		"entry with only an image":      {`"network_id":""`, domain.TraceImage{Image: traceImage}, false},
	} {
		t.Run(name, func(t *testing.T) {
			p := tracePolicy(true)
			p.Images = []domain.TraceImage{c.entry}
			f := traceFixture(t, `{"image":"`+traceImage+`",`+c.cfg+`}`, p)
			f.transition(t, "trn_df_start")
			spec := f.launcher.spawns[0]
			if got := traceEnv(t, spec) != nil; got != c.want || (len(spec.SecretFiles) == 1) != c.want {
				t.Fatalf("traced = %v with %d secret files, want %v", got, len(spec.SecretFiles), c.want)
			}
		})
	}
}

// spawnCapability returns the capability that the nth spawn delivers, and checks
// how it is delivered.
func spawnCapability(t *testing.T, f *workerFixture, n int) string {
	t.Helper()
	files := f.launcher.spawns[n].SecretFiles
	if len(files) != 1 {
		t.Fatalf("spawn %d has %d secret files", n, len(files))
	}
	file := files[0]
	if file.Name != "flow-trace-capability" || file.Mode != 0o400 || file.UID != 999 || file.GID != 999 {
		t.Fatalf("spawn %d: %v", n, file)
	}
	if raw, err := base64.RawURLEncoding.DecodeString(string(file.Content)); err != nil || len(raw) != 32 {
		t.Fatalf("spawn %d: capability of %d bytes, %v", n, len(raw), err)
	}
	return string(file.Content)
}

func TestWorkerTrace_EverySpawnGetsItsOwnCapability(t *testing.T) {
	ctx := context.Background()
	f := traceFixture(t, `{"image":"`+traceImage+`","kernel":"k1","launch_policy":"lp1","worker_identity":["flow-dev"]}`, tracePolicy(true, traceImage))
	allowed := func(capability string) bool {
		_, err := f.svc.AuthorizeTraceAppend(ctx, "wi_wk", capability, []string{"flow-dev"})
		return err == nil
	}
	f.transition(t, "trn_df_start")
	first := spawnCapability(t, f, 0)
	if !allowed(first) {
		t.Fatal("the worker's capability is refused")
	}
	// The hand-in ends the capability, even when the worker's drives can't be removed.
	f.launcher.teardownErrs = []error{errors.New("stuck")}
	f.transition(t, "trn_df_review")
	if allowed(first) {
		t.Fatal("the capability outlived the hand-in")
	}
	f.transition(t, "trn_df_gate")
	f.reject(t)
	second := spawnCapability(t, f, len(f.launcher.spawns)-1)
	if second == first || allowed(first) || !allowed(second) {
		t.Fatalf("after rework: same=%v, old allowed=%v, new allowed=%v", second == first, allowed(first), allowed(second))
	}
	// Only the launcher ever saw either.
	evs, _ := f.store.ListAuditEventsByWorkflow(ctx, "ins_wk")
	for _, e := range evs {
		if strings.Contains(string(e.Payload), first) || strings.Contains(string(e.Payload), second) {
			t.Fatalf("audit %s holds a capability", e.Type)
		}
	}
	for _, spec := range f.launcher.spawns {
		for k, v := range spec.Env {
			if strings.Contains(v, first) || strings.Contains(v, second) {
				t.Fatalf("env %s holds a capability", k)
			}
		}
	}
}

// A start that finds the worker running leaves its attempt and capability alone.
func TestWorkerTrace_RunningWorkerKeepsItsCapability(t *testing.T) {
	ctx := context.Background()
	f, att, capability := appendFixture(t)
	f.launcher.running = true
	_, used, err := f.svc.launchWorker(ctx, f.launcher.spawns[0], "")
	if err != nil || used.TraceAttemptID != "" || used.SecretFiles != nil {
		t.Fatalf("attempt %q, secret files %v, %v", used.TraceAttemptID, used.SecretFiles, err)
	}
	if got, err := f.svc.AuthorizeTraceAppend(ctx, "wi_wk", capability, []string{"flow-dev"}); err != nil || got.AttemptID != att.AttemptID {
		t.Fatalf("the running worker's capability: %v", err)
	}
}

// A runtime that can't deliver the capability starts the worker without a trace.
func TestWorkerTrace_UndeliverableCapabilityNeverCostsTheStart(t *testing.T) {
	ctx := context.Background()
	cfg := `{"image":"` + traceImage + `","kernel":"k1","launch_policy":"lp1"}`
	for name, set := range map[string]func(*fakeLauncher){
		"not supported": func(l *fakeLauncher) { l.noSecretFiles = true },
		"refused":       func(l *fakeLauncher) { l.refuseSecretFiles = true },
	} {
		t.Run(name, func(t *testing.T) {
			f := traceFixture(t, cfg, tracePolicy(true, traceImage))
			set(f.launcher)
			f.transition(t, "trn_df_start")
			last := f.launcher.spawns[len(f.launcher.spawns)-1]
			if traceEnv(t, last) != nil || len(last.SecretFiles) != 0 || last.TraceAttemptID != "" {
				t.Fatalf("the worker still has a trace: %+v", last.Env)
			}
			if _, err := f.store.LiveWorkerTraceAttempt(ctx, "wi_wk"); !errors.Is(err, domain.ErrNotFound) {
				t.Fatalf("an attempt is open: %v", err)
			}
			evs, _ := f.store.ListAuditEventsByWorkflow(ctx, "ins_wk")
			spawned := ""
			for _, e := range evs {
				if e.Type == domain.AuditEventWorkerSpawned {
					spawned = string(e.Payload)
				}
			}
			if spawned == "" || strings.Contains(spawned, "trace_attempt_id") {
				t.Fatalf("spawn audit = %q", spawned)
			}
			if f.launcher.refuseSecretFiles && !strings.Contains(spawned, `"first"`) {
				t.Fatalf("the refused try's secrets clone is not audited: %s", spawned)
			}
		})
	}
}

// appendFixture is a traced item with a started worker, and its capability.
func appendFixture(t *testing.T) (*workerFixture, *domain.WorkerTraceAttempt, string) {
	t.Helper()
	f := traceFixture(t, `{"image":"`+traceImage+`","kernel":"k1","launch_policy":"lp1","worker_identity":["flow-dev"]}`, tracePolicy(true, traceImage))
	f.transition(t, "trn_df_start")
	att, err := f.store.LiveWorkerTraceAttempt(context.Background(), "wi_wk")
	if err != nil {
		t.Fatal(err)
	}
	return f, att, spawnCapability(t, f, 0)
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
