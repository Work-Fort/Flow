// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
)

// unblockFixture has an instance with a given runtime config and a launcher
// that can be inspected. The blockers are in another instance, which has no
// workers.
type unblockFixture struct{ *livenessFixture }

func newUnblockFixture(t *testing.T, runtimeCfg string) *unblockFixture {
	t.Helper()
	f := &unblockFixture{newLivenessFixture(t, runtimeCfg, `{}`)}
	f.set(t, "wi_wk", func(w *domain.WorkItem) { w.CurrentStepID = "stp_df_done" })
	if err := f.store.CreateInstance(context.Background(), &domain.WorkflowInstance{
		ID: "ins_other", TemplateID: BuiltinDualForgeSDLCTemplateID, TemplateVersion: 1, TeamID: "team_2", Name: "other",
	}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *unblockFixture) set(t *testing.T, id string, mut func(*domain.WorkItem)) {
	t.Helper()
	w, err := f.store.GetWorkItem(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	mut(w)
	if err := f.store.UpdateWorkItem(context.Background(), w); err != nil {
		t.Fatal(err)
	}
}

func (f *unblockFixture) create(t *testing.T, w *domain.WorkItem, blockers ...string) {
	t.Helper()
	ctx := context.Background()
	w.Title = "Title " + w.ID
	if w.Fields == nil {
		w.Fields = withBranch(t, `{}`)
	}
	if err := f.store.CreateWorkItem(ctx, w); err != nil {
		t.Fatal(err)
	}
	for _, b := range blockers {
		if err := f.store.LinkWorkItems(ctx, &domain.ExternalLink{
			WorkItemID: w.ID, Adapter: domain.RuleLinkAdapter, ServiceType: domain.LinkTypeBlockedBy, ExternalID: b,
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// blocked creates two blockers in the other instance and wi_a, which waits for
// both, at a step of this one.
func (f *unblockFixture) blocked(t *testing.T, step string, mut func(*domain.WorkItem)) {
	t.Helper()
	for _, id := range []string{"wi_b1", "wi_b2"} {
		f.create(t, &domain.WorkItem{ID: id, InstanceID: "ins_other", CurrentStepID: "stp_df_github_pr_open"})
	}
	w := &domain.WorkItem{ID: "wi_a", InstanceID: "ins_wk", CurrentStepID: step}
	if mut != nil {
		mut(w)
	}
	f.create(t, w, "wi_b1", "wi_b2")
}

func (f *unblockFixture) close(t *testing.T, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if _, err := f.svc.TransitionItem(context.Background(), TransitionRequest{
			WorkItemID: id, TransitionID: "trn_df_merge_close", ActorAgentID: "a",
		}); err != nil {
			t.Fatal(err)
		}
		f.svc.WaitAutoStart()
		f.svc.WaitWorkers()
		f.svc.WaitRules()
	}
}

func (f *unblockFixture) want(t *testing.T, step string, spawns int) *domain.WorkItem {
	t.Helper()
	w, err := f.store.GetWorkItem(context.Background(), "wi_a")
	if err != nil {
		t.Fatal(err)
	}
	if w.CurrentStepID != step {
		t.Errorf("wi_a at %s, want %s", w.CurrentStepID, step)
	}
	f.launcher().mu.Lock()
	defer f.launcher().mu.Unlock()
	if n := len(f.launcher().spawns); n != spawns {
		t.Errorf("spawns = %d, want %d", n, spawns)
	}
	return w
}

func (f *unblockFixture) launcher() *fakeLauncher { return f.l.fakeLauncher }

type autoStartedPayload struct {
	WorkItemID string   `json:"work_item_id"`
	Reason     string   `json:"reason"`
	Blockers   []string `json:"blockers"`
	Started    bool     `json:"started"`
	Resumed    bool     `json:"resumed"`
	Error      string   `json:"error"`
}

func (f *unblockFixture) audits(t *testing.T) []autoStartedPayload {
	t.Helper()
	evs, err := f.store.ListAuditEventsFiltered(context.Background(), domain.AuditFilter{
		WorkflowID: "ins_wk", EventType: string(domain.AuditEventWorkItemAutoStarted)})
	if err != nil {
		t.Fatal(err)
	}
	var out []autoStartedPayload
	for _, e := range evs {
		var p autoStartedPayload
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			t.Fatal(err)
		}
		if e.AgentID != "service-flow" {
			t.Errorf("actor = %s", e.AgentID)
		}
		out = append(out, p)
	}
	return out
}

func (f *unblockFixture) posts(substr string) int {
	n := 0
	for _, m := range f.chat.notices {
		if strings.Contains(m.Content, substr) {
			n++
		}
	}
	return n
}

const unblockedCfg = `{"auto_start":"unblocked","notify_channel":"flow"}`

func TestUnblocked_LastBlockerStartsItem(t *testing.T) {
	f := newUnblockFixture(t, unblockedCfg)
	f.blocked(t, "stp_df_triage", nil)
	f.close(t, "wi_b1") // one of two
	f.want(t, "stp_df_triage", 0)
	if a := f.audits(t); len(a) != 0 {
		t.Fatalf("audits = %+v", a)
	}

	f.close(t, "wi_b2")
	f.want(t, "stp_df_in_progress", 1)
	hist, err := f.store.GetTransitionHistory(context.Background(), "wi_a")
	if err != nil || len(hist) != 1 || hist[0].TriggeredBy != "service-flow" || hist[0].Reason != "unblocked" {
		t.Errorf("history = %+v, %v", hist, err)
	}
	a := f.audits(t)
	if len(a) != 1 || !a[0].Started || a[0].Resumed || a[0].Reason != "unblocked" || strings.Join(a[0].Blockers, ",") != "wi_b2,wi_b1" {
		t.Errorf("audits = %+v", a)
	}
	if n := f.posts("▶️ started wi_a (Title wi_a): its last blocker wi_b2 is done"); n != 1 {
		t.Errorf("start posts = %d in %+v", n, f.chat.notices)
	}
}

// Only items that were blocked start in this mode, whatever else is ready.
func TestUnblocked_OtherReadyItemsStay(t *testing.T) {
	f := newUnblockFixture(t, unblockedCfg)
	ready := &domain.WorkItem{ID: "wi_a", InstanceID: "ins_wk", CurrentStepID: "stp_df_triage"}
	f.create(t, ready)
	f.svc.ItemCreated(context.Background(), ready)
	f.svc.RunAutoStart(context.Background())
	f.svc.WaitAutoStart()
	f.want(t, "stp_df_triage", 0)
}

func asUmbrella(w *domain.WorkItem) { w.Tags = []string{"release", "umbrella"} }

func withoutWorker(w *domain.WorkItem) {
	w.Fields = json.RawMessage(`{"combine_branch":"feat/x","no_worker":true}`)
}

// Only the exact tag, and only the JSON value true, keep an item from starting.
func TestUnblocked_NearlyNoWorkerStarts(t *testing.T) {
	for name, mut := range map[string]func(*domain.WorkItem){
		"other tag": func(w *domain.WorkItem) { w.Tags = []string{"umbrella-child"} },
		"false":     func(w *domain.WorkItem) { w.Fields = json.RawMessage(`{"combine_branch":"feat/x","no_worker":false}`) },
		"text":      func(w *domain.WorkItem) { w.Fields = json.RawMessage(`{"combine_branch":"feat/x","no_worker":"true"}`) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newUnblockFixture(t, unblockedCfg)
			f.blocked(t, "stp_df_triage", mut)
			f.close(t, "wi_b1", "wi_b2")
			f.want(t, "stp_df_in_progress", 1)
		})
	}
}

func TestUnblocked_NotStarted(t *testing.T) {
	for name, tc := range map[string]struct {
		cfg, step string
		mut       func(*domain.WorkItem)
	}{
		"icebox": {unblockedCfg, "stp_df_triage", func(w *domain.WorkItem) { w.Bucket = domain.BucketIcebox }},
		"waiting on a human": {unblockedCfg, "stp_df_triage", func(w *domain.WorkItem) {
			w.Fields = json.RawMessage(`{"combine_branch":"feat/x","waiting_on_human":true}`)
		}},
		"parked, waiting on a human": {unblockedCfg, "stp_df_in_progress", func(w *domain.WorkItem) {
			w.Fields = json.RawMessage(`{"combine_branch":"feat/x","waiting_on_human":true}`)
		}},
		"umbrella":              {unblockedCfg, "stp_df_triage", asUmbrella},
		"umbrella, parked":      {unblockedCfg, "stp_df_in_progress", asUmbrella},
		"umbrella, mode true":   {`{"auto_start":true}`, "stp_df_triage", asUmbrella},
		"umbrella, true parked": {`{"auto_start":true}`, "stp_df_in_progress", asUmbrella},
		"no worker":             {unblockedCfg, "stp_df_triage", withoutWorker},
		"no worker, parked":     {unblockedCfg, "stp_df_in_progress", withoutWorker},
		"no worker, mode true":  {`{"auto_start":true}`, "stp_df_triage", withoutWorker},
		"mode false":            {`{"auto_start":false}`, "stp_df_triage", nil},
		"mode false, parked":    {`{"auto_start":false}`, "stp_df_in_progress", nil},
		"mode unset, parked":    {`{}`, "stp_df_in_progress", nil},
		"review step":           {unblockedCfg, "stp_df_local_review", nil},
	} {
		t.Run(name, func(t *testing.T) {
			f := newUnblockFixture(t, tc.cfg)
			f.blocked(t, tc.step, tc.mut)
			f.close(t, "wi_b1", "wi_b2")
			f.want(t, tc.step, 0)
			if a := f.audits(t); len(a) != 0 {
				t.Errorf("audits = %+v", a)
			}
		})
	}
}

func TestUnblocked_ResumesParkedItem(t *testing.T) {
	for _, cfg := range []string{unblockedCfg, `{"auto_start":true,"notify_channel":"flow"}`} {
		f := newUnblockFixture(t, cfg)
		f.blocked(t, "stp_df_in_progress", nil)
		info, err := f.svc.InspectItemWorker(context.Background(), "wi_a")
		if err != nil || strings.Join(info.WaitingForBlockers, ",") != "wi_b1,wi_b2" {
			t.Fatalf("info = %+v, %v", info, err)
		}
		f.close(t, "wi_b1")
		f.want(t, "stp_df_in_progress", 0)
		f.close(t, "wi_b2")
		w := f.want(t, "stp_df_in_progress", 1)
		if got := stringField(w.Fields, "unblocked_by"); got != "wi_b2 (Title wi_b2) is done; done before it: wi_b1" {
			t.Errorf("unblocked_by = %q", got)
		}
		if stringField(w.Fields, "combine_branch") != "feat/x" {
			t.Errorf("fields lost: %s", w.Fields)
		}
		if a := f.audits(t); len(a) != 1 || !a[0].Started || !a[0].Resumed || a[0].Reason != "unblocked" {
			t.Errorf("audits = %+v", a)
		}
		if n := f.posts("▶️ started wi_a"); n != 1 {
			t.Errorf("start posts = %d", n)
		}
		if info, err := f.svc.InspectItemWorker(context.Background(), "wi_a"); err != nil || info.WaitingForBlockers != nil {
			t.Errorf("info = %+v, %v", info, err)
		}
	}
}

// parkedAfterWorker starts wi_a's worker before its blockers are done.
func parkedAfterWorker(t *testing.T) *unblockFixture {
	t.Helper()
	f := newUnblockFixture(t, unblockedCfg)
	f.blocked(t, "stp_df_triage", nil)
	if _, err := f.svc.TransitionItem(context.Background(), TransitionRequest{WorkItemID: "wi_a", TransitionID: "trn_df_start", ActorAgentID: "a"}); err != nil {
		t.Fatal(err)
	}
	f.want(t, "stp_df_in_progress", 1)
	return f
}

func TestUnblocked_WorkerPresence(t *testing.T) {
	for name, tc := range map[string]struct {
		prepare func(*testing.T, *unblockFixture)
		spawns  int
		audits  int
	}{
		"running": {func(*testing.T, *unblockFixture) {}, 1, 0},
		"exited": {func(_ *testing.T, f *unblockFixture) {
			st := f.l.status["wi_a"]
			st.State = domain.WorkerStateExited
			f.l.status["wi_a"] = st
		}, 2, 1},
		"stopped by a person": {func(t *testing.T, f *unblockFixture) {
			if _, err := f.svc.StopItemWorker(context.Background(), "wi_a", "lead"); err != nil {
				t.Fatal(err)
			}
		}, 2, 1},
		"queued": {func(t *testing.T, f *unblockFixture) {
			f.l.vanish("wi_a")
			if _, err := f.svc.putQueuedSpawn(context.Background(), domain.WorkerSpec{WorkItemID: "wi_a", InstanceID: "ins_wk"}, nil); err != nil {
				t.Fatal(err)
			}
		}, 1, 0},
		// It may be running, so it is not replaced, and people are told.
		"unknown": {func(_ *testing.T, f *unblockFixture) { f.l.inspectErr = errors.New("nexus is down") }, 1, 1},
	} {
		t.Run(name, func(t *testing.T) {
			f := parkedAfterWorker(t)
			tc.prepare(t, f)
			f.close(t, "wi_b1", "wi_b2")
			f.want(t, "stp_df_in_progress", tc.spawns)
			if a := f.audits(t); len(a) != tc.audits {
				t.Errorf("audits = %+v, want %d", a, tc.audits)
			}
		})
	}
}

// A refused start is audited and posted once, and not tried again.
func TestUnblocked_RefusedOnce(t *testing.T) {
	for _, step := range []string{"stp_df_triage", "stp_df_in_progress"} {
		f := newUnblockFixture(t, unblockedCfg)
		f.blocked(t, step, nil)
		h := holdWorker(t, f.svc, "wi_a")
		f.close(t, "wi_b1", "wi_b2")
		f.want(t, step, 0)
		releaseHold(t, f.svc, h)
		f.svc.RunAutoStart(context.Background())
		f.svc.WaitAutoStart()
		f.want(t, step, 0)
		if a := f.audits(t); len(a) != 1 || a[0].Started || !strings.Contains(a[0].Error, "release the hold") {
			t.Errorf("%s: audits = %+v", step, a)
		}
		if n := f.posts("couldn't start wi_a"); n != 1 {
			t.Errorf("%s: posts = %d", step, n)
		}
	}
}

func TestUnblocked_Post(t *testing.T) {
	for step, want := range map[string]string{
		"stp_df_triage":         "is now unblocked: `wi_b2`",
		"stp_df_github_pr_open": "is now unblocked: `wi_b2`",
		"stp_df_local_review":   "🔓 `wi_a` Title wi_a is unblocked and waits for review: `wi_b2`",
		"stp_df_publish_gate":   "🔓 `wi_a` Title wi_a is unblocked and waits for review: `wi_b2`",
	} {
		f := newUnblockFixture(t, `{"notify_channel":"flow","notify_mentions":["flow"]}`)
		f.blocked(t, step, nil)
		f.close(t, "wi_b1", "wi_b2")
		f.want(t, step, 0)
		f.svc.WaitRules()
		if n := f.posts(want); n != 1 || f.posts("🔓") != 1 {
			t.Errorf("%s: %d posts of %q in %+v", step, n, want, f.chat.notices)
		}
		for _, m := range f.chat.notices {
			if strings.Contains(m.Content, "🔓") && (m.Channel != "flow" || len(m.Mentions) != 1) {
				t.Errorf("%s: notice = %+v", step, m)
			}
		}
	}
}

func TestAutoStartMode_Config(t *testing.T) {
	svc := New(nil, nil, evaluators.New())
	for cfg, want := range map[string]autoStartMode{
		`{}`: autoStartOff, `{"auto_start":null}`: autoStartOff, `{"auto_start":false}`: autoStartOff,
		`{"auto_start":true}`: autoStartAll, `{"auto_start":"unblocked"}`: autoStartUnblocked,
	} {
		configs := []domain.IntegrationConfig{{AdapterType: RuntimeAdapterType, Config: json.RawMessage(cfg)}}
		if err := svc.CheckInstanceAutoStart(configs); err != nil {
			t.Errorf("%s: %v", cfg, err)
		}
		inst := &domain.WorkflowInstance{TemplateID: BuiltinDualForgeSDLCTemplateID, IntegrationConfigs: configs}
		if got, ok := runtimeConfig(inst); !ok || got.AutoStart != want {
			t.Errorf("%s: mode = %q, %v, want %q", cfg, got.AutoStart, ok, want)
		}
		// The idle_backlog post only goes away when Flow starts every item.
		if got, want := len(wakePresets(inst)) == len(wakePresetList()), want != autoStartAll; got != want {
			t.Errorf("%s: idle_backlog kept = %v", cfg, got)
		}
	}
	for _, cfg := range []string{`{"auto_start":"all"}`, `{"auto_start":"true"}`, `{"auto_start":1}`, `{"auto_start":{}}`} {
		err := svc.CheckInstanceAutoStart([]domain.IntegrationConfig{{AdapterType: RuntimeAdapterType, Config: json.RawMessage(cfg)}})
		if !errors.Is(err, domain.ErrValidation) || !strings.Contains(err.Error(), "auto_start must be") {
			t.Errorf("%s: err = %v", cfg, err)
		}
	}
}
