// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
)

type autoStartFixture struct {
	*workerFixture
	chat *recordingChat
}

// newAutoStartFixture has an instance with the given runtime config and no
// open items (the fixture's own item is done).
func newAutoStartFixture(t *testing.T, runtimeCfg string) *autoStartFixture {
	t.Helper()
	f := newWorkerFixture(t, runtimeCfg, `{}`, false)
	chat := &recordingChat{}
	f.svc.WithChat(chat)
	ctx := context.Background()
	w, err := f.store.GetWorkItem(ctx, "wi_wk")
	if err != nil {
		t.Fatal(err)
	}
	w.CurrentStepID = "stp_df_done"
	if err := f.store.UpdateWorkItem(ctx, w); err != nil {
		t.Fatal(err)
	}
	return &autoStartFixture{workerFixture: f, chat: chat}
}

// add creates a ready item as the API does, and waits for the check.
func (f *autoStartFixture) add(t *testing.T, id string, mut func(*domain.WorkItem)) {
	t.Helper()
	w := &domain.WorkItem{ID: id, InstanceID: "ins_wk", Title: "Item " + id, CurrentStepID: "stp_df_triage",
		Fields: withBranch(t, `{}`)}
	if mut != nil {
		mut(w)
	}
	if err := f.store.CreateWorkItem(context.Background(), w); err != nil {
		t.Fatal(err)
	}
	f.svc.ItemCreated(context.Background(), w)
	f.svc.WaitAutoStart()
}

func (f *autoStartFixture) step(t *testing.T, id string) string {
	t.Helper()
	w, err := f.store.GetWorkItem(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return w.CurrentStepID
}

func (f *autoStartFixture) started(t *testing.T, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if got := f.step(t, id); got != "stp_df_in_progress" {
			t.Errorf("%s at %s, want stp_df_in_progress", id, got)
		}
	}
}

func (f *autoStartFixture) notStarted(t *testing.T, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if got := f.step(t, id); got != "stp_df_triage" {
			t.Errorf("%s at %s, want stp_df_triage", id, got)
		}
	}
}

func (f *autoStartFixture) spawns() int {
	f.launcher.mu.Lock()
	defer f.launcher.mu.Unlock()
	return len(f.launcher.spawns)
}

func TestAutoStart_CreatedItemStarts(t *testing.T) {
	f := newAutoStartFixture(t, `{"auto_start":true}`)
	f.add(t, "wi_a", nil)
	f.started(t, "wi_a")
	if n := f.spawns(); n != 1 {
		t.Errorf("spawns = %d, want 1", n)
	}
	hist, err := f.store.GetTransitionHistory(context.Background(), "wi_a")
	if err != nil || len(hist) != 1 {
		t.Fatalf("history = %v, %v", hist, err)
	}
	if h := hist[0]; h.TriggeredBy != "service-flow" || h.Reason != "auto_start" || h.TransitionID != "trn_df_start" {
		t.Errorf("history = %+v", h)
	}
	events, err := f.store.ListAuditEventsByWorkflow(context.Background(), "ins_wk")
	if err != nil {
		t.Fatal(err)
	}
	var audited int
	for _, e := range events {
		if e.Type == domain.AuditEventWorkItemAutoStarted {
			audited++
		}
	}
	if audited != 1 {
		t.Errorf("work_item_auto_started events = %d, want 1", audited)
	}
	want := "▶️ Started wi_a Item wi_a (auto start, 1/1)"
	var found bool
	for _, n := range f.chat.notices {
		found = found || n.Content == want
	}
	if !found {
		t.Errorf("notices = %+v, want %q", f.chat.notices, want)
	}
}

func TestAutoStart_Off(t *testing.T) {
	for _, cfg := range []string{`{}`, `{"auto_start":false}`, `{"max_parallel":3}`, ""} {
		f := newAutoStartFixture(t, cfg)
		f.add(t, "wi_a", nil)
		f.notStarted(t, "wi_a")
		if n := f.spawns(); n != 0 {
			t.Errorf("config %q: spawns = %d, want 0", cfg, n)
		}
	}
}

// Umbrella and no_worker items are passed over without using a slot, and people
// can still start and close them.
func TestAutoStart_NeedsNoWorker(t *testing.T) {
	ctx := context.Background()
	f := newAutoStartFixture(t, `{"auto_start":true,"worker_identity":"flow-worker"}`)
	f.add(t, "wi_umbrella", asUmbrella)
	f.add(t, "wi_none", withoutWorker)
	f.svc.RunAutoStart(ctx)
	f.svc.WaitAutoStart()
	f.notStarted(t, "wi_umbrella", "wi_none")
	f.add(t, "wi_a", nil)
	f.started(t, "wi_a")
	f.notStarted(t, "wi_umbrella", "wi_none")
	if n := f.spawns(); n != 1 {
		t.Errorf("spawns = %d, want 1", n)
	}

	if _, err := f.svc.TransitionItem(ctx, TransitionRequest{WorkItemID: "wi_none", TransitionID: "trn_df_start", ActorAgentID: "lead"}); err != nil {
		t.Fatal(err)
	}
	f.started(t, "wi_none")
	for id, transition := range map[string]string{"wi_umbrella": "trn_df_triage_close", "wi_none": "trn_df_progress_close"} {
		req := leadClose()
		req.WorkItemID, req.TransitionID = id, transition
		if _, err := f.svc.TransitionItem(ctx, req); err != nil {
			t.Fatal(err)
		}
		if got := f.step(t, id); got != "stp_df_done" {
			t.Errorf("%s at %s", id, got)
		}
	}
}

func TestAutoStart_Icebox(t *testing.T) {
	f := newAutoStartFixture(t, `{"auto_start":true}`)
	f.add(t, "wi_ice", func(w *domain.WorkItem) { w.Bucket = domain.BucketIcebox })
	f.notStarted(t, "wi_ice")

	backlog := domain.BucketBacklog
	if _, err := f.svc.PatchWorkItem(context.Background(), "wi_ice", &domain.WorkItemPatch{Placement: &domain.WorkItemPlacement{Bucket: &backlog}}); err != nil {
		t.Fatal(err)
	}
	f.svc.WaitAutoStart()
	f.started(t, "wi_ice")
}

func TestAutoStart_Blocked(t *testing.T) {
	f := newAutoStartFixture(t, `{"auto_start":true}`)
	ctx := context.Background()
	// The blocker waits on a human, so it is not ready and holds no slot.
	for id, fields := range map[string]string{"wi_blocker": `{"waiting_on_human":true}`, "wi_blocked": `{}`} {
		w := &domain.WorkItem{ID: id, InstanceID: "ins_wk", Title: id, CurrentStepID: "stp_df_triage", Fields: withBranch(t, fields)}
		if err := f.store.CreateWorkItem(ctx, w); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.store.LinkWorkItems(ctx, &domain.ExternalLink{
		WorkItemID: "wi_blocked", Adapter: domain.RuleLinkAdapter, ServiceType: domain.LinkTypeBlockedBy, ExternalID: "wi_blocker",
	}); err != nil {
		t.Fatal(err)
	}
	f.svc.RunAutoStart(ctx)
	f.svc.WaitAutoStart()
	f.notStarted(t, "wi_blocked", "wi_blocker")

	// The blocker moves to a final step: the blocked item starts.
	w, _ := f.store.GetWorkItem(ctx, "wi_blocker")
	w.CurrentStepID = "stp_df_github_pr_open"
	if err := f.store.UpdateWorkItem(ctx, w); err != nil {
		t.Fatal(err)
	}
	f.transition2(t, "wi_blocker", "trn_df_merge_close")
	f.svc.WaitAutoStart()
	f.started(t, "wi_blocked")
}

func (f *autoStartFixture) transition2(t *testing.T, id, trID string) {
	t.Helper()
	if _, err := f.svc.TransitionItem(context.Background(), TransitionRequest{WorkItemID: id, TransitionID: trID, ActorAgentID: "a", OverrideWorkCheck: false}); err != nil {
		t.Fatalf("transition %s %s: %v", id, trID, err)
	}
}

func TestAutoStart_MaxParallel(t *testing.T) {
	f := newAutoStartFixture(t, `{"auto_start":true,"max_parallel":3}`)
	for i := 1; i <= 5; i++ {
		f.add(t, fmt.Sprintf("wi_%d", i), nil)
	}
	f.started(t, "wi_1", "wi_2", "wi_3")
	f.notStarted(t, "wi_4", "wi_5")
	f.transition2(t, "wi_1", "trn_df_review")
	f.svc.WaitAutoStart()
	f.started(t, "wi_4")
	f.notStarted(t, "wi_5")
	if n := f.spawns(); n != 4 {
		t.Errorf("spawns = %d, want 4", n)
	}
}

func TestAutoStart_ConcurrentChecksStartOne(t *testing.T) {
	f := newAutoStartFixture(t, `{"auto_start":true}`)
	ctx := context.Background()
	for _, id := range []string{"wi_a", "wi_b"} {
		w := &domain.WorkItem{ID: id, InstanceID: "ins_wk", Title: id, CurrentStepID: "stp_df_triage", Fields: withBranch(t, `{}`)}
		if err := f.store.CreateWorkItem(ctx, w); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { f.svc.autoStartCheck(ctx, "ins_wk") })
	}
	wg.Wait()
	started := 0
	for _, id := range []string{"wi_a", "wi_b"} {
		if f.step(t, id) == "stp_df_in_progress" {
			started++
		}
	}
	if started != 1 {
		t.Errorf("started = %d, want 1", started)
	}
}

func TestAutoStart_NoIdleBacklogPost(t *testing.T) {
	on := &domain.WorkflowInstance{TemplateID: BuiltinDualForgeSDLCTemplateID,
		IntegrationConfigs: []domain.IntegrationConfig{{AdapterType: RuntimeAdapterType, Config: []byte(`{"auto_start":true}`)}}}
	for _, r := range wakePresets(on) {
		if r.Key == PresetIdleBacklog {
			t.Error("idle_backlog preset kept with auto_start on")
		}
	}
	off := &domain.WorkflowInstance{TemplateID: BuiltinDualForgeSDLCTemplateID}
	var has bool
	for _, r := range wakePresets(off) {
		has = has || r.Key == PresetIdleBacklog
	}
	if !has {
		t.Error("idle_backlog preset missing with auto_start off")
	}
}

func TestAutoStart_DaemonStart(t *testing.T) {
	f := newAutoStartFixture(t, `{"auto_start":true}`)
	ctx := context.Background()
	w := &domain.WorkItem{ID: "wi_late", InstanceID: "ins_wk", Title: "late", CurrentStepID: "stp_df_triage", Fields: withBranch(t, `{}`)}
	if err := f.store.CreateWorkItem(ctx, w); err != nil {
		t.Fatal(err)
	}
	f.svc.RunAutoStart(ctx)
	f.svc.WaitAutoStart()
	f.started(t, "wi_late")
}

func TestCheckInstanceAutoStart(t *testing.T) {
	svc := New(nil, nil, evaluators.New())
	cfg := func(s string) []domain.IntegrationConfig {
		return []domain.IntegrationConfig{{AdapterType: RuntimeAdapterType, Config: []byte(s)}}
	}
	for _, s := range []string{`{}`, `{"auto_start":true}`, `{"auto_start":true,"max_parallel":2}`} {
		if err := svc.CheckInstanceAutoStart(cfg(s)); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	for _, s := range []string{`{"max_parallel":0}`, `{"auto_start":true,"max_parallel":-1}`} {
		err := svc.CheckInstanceAutoStart(cfg(s))
		if !errors.Is(err, domain.ErrValidation) || !strings.Contains(err.Error(), "max_parallel") {
			t.Errorf("%s: err = %v", s, err)
		}
	}
}

// Turning auto_start on starts the items that are already ready.
func TestAutoStart_TurnedOn(t *testing.T) {
	f := newAutoStartFixture(t, `{}`)
	f.add(t, "wi_a", nil)
	f.notStarted(t, "wi_a")
	ctx := context.Background()
	inst, err := f.store.GetInstance(ctx, "ins_wk")
	if err != nil {
		t.Fatal(err)
	}
	for i := range inst.IntegrationConfigs {
		if inst.IntegrationConfigs[i].AdapterType == RuntimeAdapterType {
			inst.IntegrationConfigs[i].Config = []byte(`{"auto_start":true}`)
		}
	}
	if err := f.store.UpdateInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}
	f.svc.CheckAutoStart(ctx, "ins_wk")
	f.svc.WaitAutoStart()
	f.started(t, "wi_a")
}
