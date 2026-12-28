// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
)

func postAction(text string) []domain.RuleAction {
	return []domain.RuleAction{{Post: &domain.RulePost{Text: text}}}
}

// finish moves an item from todo or doing to done: start, submit, approve,
// accept.
func (f *rulesFixture) finish(t *testing.T, id string) {
	t.Helper()
	ctx := context.Background()
	if w, _ := f.store.GetWorkItem(ctx, id); w.CurrentStepID == "stp_todo" {
		f.transition(t, id, "start")
	}
	f.transition(t, id, "submit")
	if _, err := f.svc.ApproveItem(ctx, ApproveRequest{WorkItemID: id, AgentID: "lead"}); err != nil {
		t.Fatal(err)
	}
	f.svc.WaitRules()
	if w, _ := f.store.GetWorkItem(ctx, id); w.CurrentStepID != "stp_done" {
		f.transition(t, id, "accept")
	}
}

// postsWith returns the posted messages containing s.
func (f *rulesFixture) postsWith(s string) []string {
	var out []string
	for _, m := range f.chat.all() {
		if strings.Contains(m, s) {
			out = append(out, m)
		}
	}
	return out
}

func (f *rulesFixture) setPriority(t *testing.T, id string, p domain.Priority) {
	t.Helper()
	w, err := f.store.GetWorkItem(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	w.Priority = p
	if err := f.store.UpdateWorkItem(context.Background(), w); err != nil {
		t.Fatal(err)
	}
}

func TestWake_IdleListsReadyItemsInOrderWithCooldown(t *testing.T) {
	ctx := context.Background()
	f := newRulesFixture(t)
	f.addInstance(t, "lib", nil)
	f.addInstance(t, "app", nil, domain.InstanceRule{
		Key: "idle", On: domain.TriggerInstanceIdle, When: `size(ready) > 0 && wip == 0`, Cooldown: "6h",
		Do: postAction("IDLE wip={{wip}} n={{ready_count}} top={{item.id}} floor={{floor}}\n{{ready_text}}"),
	})
	f.newItem(t, "ins_app", "wi_a", "")
	f.newItem(t, "ins_app", "wi_b", "")
	f.setPriority(t, "wi_b", domain.PriorityHigh)
	f.newItem(t, "ins_app", "wi_c", "")                          // blocked by an open item of lib
	f.newItem(t, "ins_app", "wi_d", `{"waiting_on_human":true}`) // paused on a human
	f.newItem(t, "ins_app", "wi_e", "")                          // iceboxed
	if _, err := f.store.PlaceWorkItem(ctx, "wi_e", &domain.WorkItemPlacement{Bucket: new(domain.BucketIcebox)}); err != nil {
		t.Fatal(err)
	}
	f.newItem(t, "ins_lib", "wi_x", "")
	f.transition(t, "wi_x", "start")
	if err := f.svc.LinkItems(ctx, "wi_c", "wi_x", domain.LinkTypeBlockedBy); err != nil {
		t.Fatal(err)
	}
	f.newItem(t, "ins_app", "wi_w", "")

	f.transition(t, "wi_w", "start")
	if got := f.postsWith("IDLE"); len(got) != 0 {
		t.Fatalf("idle posted with work in progress: %v", got)
	}
	f.finish(t, "wi_w")
	got := f.postsWith("IDLE")
	if len(got) != 1 {
		t.Fatalf("idle posts = %v, want 1", got)
	}
	msg := got[0]
	if !strings.Contains(msg, "wip=0 n=2 top=wi_b floor=1") {
		t.Errorf("idle post = %q", msg)
	}
	if b, a := strings.Index(msg, "`wi_b`"), strings.Index(msg, "`wi_a`"); b < 0 || a < 0 || b > a {
		t.Errorf("ready list not wi_b (high) then wi_a: %q", msg)
	}
	for _, skipped := range []string{"wi_c", "wi_d", "wi_e"} {
		if strings.Contains(msg, skipped) {
			t.Errorf("%s listed as ready: %q", skipped, msg)
		}
	}

	// Another idle moment with the same top item is in the cooldown.
	f.newItem(t, "ins_app", "wi_v", "")
	f.finish(t, "wi_v")
	if got := f.postsWith("IDLE"); len(got) != 1 {
		t.Fatalf("idle posts after the cooldown'd moment = %d, want 1", len(got))
	}
	// Once the blocker is done, wi_c is ready too.
	f.finish(t, "wi_x")
	ready, err := f.svc.readyItems(ctx, mustTemplate(t, f), wakeInstance(t, f, "ins_app"))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, w := range ready {
		ids = append(ids, w.ID)
	}
	if !slices.Equal(ids, []string{"wi_b", "wi_a", "wi_c"}) {
		t.Errorf("ready = %v", ids)
	}
}

func mustTemplate(t *testing.T, f *rulesFixture) *domain.WorkflowTemplate {
	t.Helper()
	tmpl, err := f.store.GetTemplate(context.Background(), rulesTemplate)
	if err != nil {
		t.Fatal(err)
	}
	return tmpl
}

func wakeInstance(t *testing.T, f *rulesFixture, id string) *domain.WorkflowInstance {
	t.Helper()
	inst, err := f.store.GetInstance(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return inst
}

func TestWake_IdleFloorAndOpenGateCard(t *testing.T) {
	ctx := context.Background()
	f := newRulesFixture(t)
	f.addInstance(t, "app", nil, domain.InstanceRule{
		Key: "low", On: domain.TriggerInstanceIdle, Floor: 2,
		Do: postAction("LOW wip={{wip}} top={{item.id | default('none')}}"),
	})
	f.newItem(t, "ins_app", "wi_a", "")
	f.newItem(t, "ins_app", "wi_q", "")
	if err := f.store.CreateGateCard(ctx, &domain.GateCard{ID: "gc_1", WorkItemID: "wi_q", StepID: "stp_todo", Channel: "app",
		Status: domain.GateCardOpen, Options: []domain.GateCardOption{{ID: "A", Label: "Go", Action: "approve"}}, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	f.newItem(t, "ins_app", "wi_w", "")
	f.transition(t, "wi_w", "start") // wip 1 < floor 2
	got := f.postsWith("LOW")
	if len(got) != 1 || !strings.Contains(got[0], "wip=1 top=wi_a") {
		t.Fatalf("floor posts = %v, want one with wip=1 top=wi_a (wi_q has an open gate card)", got)
	}
}

func TestWake_UnblockedWhenLastBlockerIsDone(t *testing.T) {
	ctx := context.Background()
	f := newRulesFixture(t)
	f.addInstance(t, "lib", nil)
	f.addInstance(t, "app", nil, domain.InstanceRule{
		Key: "unblocked", On: domain.TriggerItemUnblocked,
		Do: postAction("UNBLOCKED {{item.id}} by {{blocker}} ({{blocker_title}}) at {{step}}"),
	})
	f.newItem(t, "ins_app", "wi_b", "")
	f.newItem(t, "ins_lib", "wi_a1", "")
	f.newItem(t, "ins_lib", "wi_a2", "")
	if err := f.svc.LinkItems(ctx, "wi_a1", "wi_b", domain.LinkTypeBlocks); err != nil {
		t.Fatal(err)
	}
	// A link written in one direction only still blocks.
	if err := f.store.UpsertExternalLink(ctx, &domain.ExternalLink{WorkItemID: "wi_b", ServiceType: domain.LinkTypeBlockedBy,
		Adapter: domain.RuleLinkAdapter, ExternalID: "wi_a2"}); err != nil {
		t.Fatal(err)
	}
	links, _ := f.store.ListExternalLinks(ctx, "wi_b")
	if !slices.ContainsFunc(links, func(l domain.ExternalLink) bool {
		return l.ServiceType == domain.LinkTypeBlockedBy && l.ExternalID == "wi_a1"
	}) {
		t.Errorf("reverse link of blocks missing: %+v", links)
	}

	f.finish(t, "wi_a1")
	if got := f.postsWith("UNBLOCKED"); len(got) != 0 {
		t.Fatalf("unblocked while wi_a2 is open: %v", got)
	}
	f.finish(t, "wi_a2")
	got := f.postsWith("UNBLOCKED")
	if len(got) != 1 || !strings.HasPrefix(got[0], "app: ") || !strings.Contains(got[0], "UNBLOCKED wi_b by wi_a2 (Item wi_a2) at todo") {
		t.Fatalf("unblocked posts = %v", got)
	}
}

func TestWake_StaleFiresOncePerSpell(t *testing.T) {
	ctx := context.Background()
	f := newRulesFixture(t)
	f.addInstance(t, "app", nil, domain.InstanceRule{
		Key: "stale", On: domain.TriggerItemStale, After: "1h", When: `reason == "step" && step == "review"`,
		Do: postAction("STALE {{item.id}} at {{step}} for {{idle_for}} ({{reason}})"),
	})
	f.newItem(t, "ins_app", "wi_r", "")
	f.transition(t, "wi_r", "start")
	f.transition(t, "wi_r", "submit")
	f.newItem(t, "ins_app", "wi_d", "")
	f.transition(t, "wi_d", "start")
	w, _ := f.store.GetWorkItem(ctx, "wi_r")
	t0 := w.UpdatedAt

	f.svc.SweepStaleItems(ctx, t0.Add(30*time.Minute))
	f.svc.WaitRules()
	if got := f.postsWith("STALE"); len(got) != 0 {
		t.Fatalf("stale before after: %v", got)
	}
	f.svc.SweepStaleItems(ctx, t0.Add(2*time.Hour))
	f.svc.WaitRules()
	f.svc.SweepStaleItems(ctx, t0.Add(5*time.Hour))
	f.svc.WaitRules()
	got := f.postsWith("STALE")
	if len(got) != 1 || !strings.Contains(got[0], "STALE wi_r at review for 2h 0m (step)") {
		t.Fatalf("stale posts = %v, want one for wi_r", got)
	}
}

// A sweep that sends an event already handled again must not renew the
// cooldown and hold back the next worker exit.
func TestWake_HandledEventKeepsCooldown(t *testing.T) {
	ctx := context.Background()
	f := newRulesFixture(t)
	inst := f.addInstance(t, "app", nil, domain.InstanceRule{
		Key: "exited", On: domain.TriggerItemStale, After: "15m", Cooldown: "6h", When: `reason == "worker_exited"`,
		Do: postAction("EXITED {{idle_since}}"),
	})
	w := f.newItem(t, "ins_app", "wi_w", "")
	t0 := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	sweep := func(exit, at time.Duration, want int) {
		t.Helper()
		f.svc.fireStale(ctx, inst, rulesOn(inst, domain.TriggerItemStale), w, domain.StaleReasonWorkerExited, t0.Add(exit), t0.Add(at), nil)
		f.svc.WaitRules()
		if got := f.postsWith("EXITED"); len(got) != want {
			t.Fatalf("posts at %s = %v, want %d", at, got, want)
		}
	}
	second := 6*time.Hour + 30*time.Minute
	sweep(0, 15*time.Minute, 1)
	sweep(0, 6*time.Hour+15*time.Minute, 1)
	sweep(second, second+15*time.Minute, 2)
	// An exit within the cooldown is reported once the cooldown is over.
	third := 8 * time.Hour
	sweep(third, third+15*time.Minute, 2)
	if _, err := f.store.GetRuleRun(ctx, inst.ID, "exited", "item.stale:wi_w:worker_exited:"+strconv.FormatInt(t0.Add(third).UnixMilli(), 10)); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("run refused by the cooldown: %v, want none recorded", err)
	}
	sweep(third, second+6*time.Hour+15*time.Minute, 3)
}

func TestWake_RemovingTheLastBlockerMakesTheItemReady(t *testing.T) {
	ctx := context.Background()
	f := newRulesFixture(t)
	f.addInstance(t, "app", nil, domain.InstanceRule{Key: "unblocked", On: domain.TriggerItemUnblocked, Do: postAction("UNBLOCKED {{item.id}}")})
	f.newItem(t, "ins_app", "wi_a", "")
	f.newItem(t, "ins_app", "wi_b", "")
	ready := func(want ...string) {
		t.Helper()
		items, err := f.svc.readyItems(ctx, mustTemplate(t, f), wakeInstance(t, f, "ins_app"))
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, w := range items {
			ids = append(ids, w.ID)
		}
		if !slices.Equal(ids, want) {
			t.Fatalf("ready = %v, want %v", ids, want)
		}
	}
	if err := f.svc.LinkItems(ctx, "wi_b", "wi_a", domain.LinkTypeBlockedBy); err != nil {
		t.Fatal(err)
	}
	ready("wi_a")
	if err := f.store.DeleteExternalLink(ctx, &domain.ExternalLink{WorkItemID: "wi_a", Adapter: domain.RuleLinkAdapter,
		ServiceType: domain.LinkTypeBlocks, ExternalID: "wi_b"}); err != nil {
		t.Fatal(err)
	}
	ready("wi_a", "wi_b")
	f.svc.WaitRules()
	if got := f.postsWith("UNBLOCKED"); len(got) != 0 {
		t.Errorf("removing a link fired item.unblocked: %v", got)
	}
}

func TestWake_RestartWorkerAtMostOncePerStep(t *testing.T) {
	ctx := context.Background()
	f := newRulesFixture(t)
	inst := f.addInstance(t, "app", nil, domain.InstanceRule{
		Key: "revive", On: domain.TriggerItemStale, After: "1h",
		Do: []domain.RuleAction{{RestartWorker: &domain.RuleRestartWorker{}}},
	})
	f.newItem(t, "ins_app", "wi_r", "")
	f.transition(t, "wi_r", "start")
	if err := f.store.RecordAuditEvent(ctx, &domain.AuditEvent{Type: domain.AuditEventWorkerRestarted, WorkflowID: inst.ID,
		AgentID: ruleActor(inst), OccurredAt: time.Now().UTC().Add(time.Second),
		Payload: json.RawMessage(`{"work_item_id":"wi_r"}`)}); err != nil {
		t.Fatal(err)
	}
	w, _ := f.store.GetWorkItem(ctx, "wi_r")
	f.svc.SweepStaleItems(ctx, w.UpdatedAt.Add(2*time.Hour))
	f.svc.WaitRules()
	runs, err := f.store.ListRuleRuns(ctx, inst.ID, 10)
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs = %v, %v", runs, err)
	}
	if runs[0].Status != domain.RuleRunFailed || !strings.Contains(runs[0].Error, "already restarted") {
		t.Errorf("run = %+v, want failed: already restarted", runs[0])
	}
}

func TestWake_PresetsOfDualForgeInstances(t *testing.T) {
	inst := &domain.WorkflowInstance{ID: "ins_1", Key: "flow", TemplateID: BuiltinDualForgeSDLCTemplateID}
	presets := wakePresets(inst)
	if err := evaluators.New().ValidateRules(presets); err != nil {
		t.Fatalf("presets don't validate: %v", err)
	}
	keys := func(trigger string) []string {
		var out []string
		for _, r := range rulesOn(inst, trigger) {
			out = append(out, r.Key)
		}
		return out
	}
	if got := keys(domain.TriggerItemStale); !slices.Equal(got, []string{PresetStaleGate, PresetWorkerExited}) {
		t.Errorf("stale rules = %v", got)
	}
	inst.Rules = []domain.InstanceRule{
		{Key: PresetStaleGate, Disabled: true},
		{Key: PresetIdleBacklog, On: domain.TriggerInstanceIdle, Do: postAction("mine")},
	}
	if err := evaluators.New().ValidateRules(inst.Rules); err != nil {
		t.Fatal(err)
	}
	if got := keys(domain.TriggerItemStale); !slices.Equal(got, []string{PresetWorkerExited}) {
		t.Errorf("stale rules with stale_gate disabled = %v", got)
	}
	idle := rulesOn(inst, domain.TriggerInstanceIdle)
	if len(idle) != 1 || idle[0].Preset != "" || idle[0].Do[0].Post.Text != "mine" {
		t.Errorf("idle rules = %+v, want the declared one", idle)
	}
	if other := wakePresets(&domain.WorkflowInstance{TemplateID: rulesTemplate}); other != nil {
		t.Errorf("presets of another template = %v", other)
	}
}

func TestWake_PresetStaleGateFilter(t *testing.T) {
	var gate domain.InstanceRule
	for _, r := range wakePresets(&domain.WorkflowInstance{TemplateID: BuiltinDualForgeSDLCTemplateID}) {
		if r.Key == PresetStaleGate {
			gate = r
		}
	}
	for _, c := range []struct {
		step, ci string
		want     bool
	}{
		{"local_review", "", true}, {"publish_gate", "", true}, {"github_pr_open", "passed", true},
		{"github_pr_open", "failed", false}, {"github_pr_open", "", false}, {"in_progress", "", false},
	} {
		ok, err := evaluators.New().EvaluateRuleFilter(&gate, map[string]any{"reason": "step", "step": c.step, "ci": c.ci})
		if err != nil || ok != c.want {
			t.Errorf("%s ci=%q: %v, %v; want %v", c.step, c.ci, ok, err, c.want)
		}
	}
}

func TestHumanDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		90 * time.Second: "2m", 2*time.Hour + 5*time.Minute: "2h 5m", 50 * time.Hour: "2d 2h",
	} {
		if got := humanDuration(d); got != want {
			t.Errorf("humanDuration(%s) = %q, want %q", d, got, want)
		}
	}
}
