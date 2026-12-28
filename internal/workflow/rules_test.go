// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
)

// rulesFixture has a template todo -> doing -> review (gate) -> done, with
// review rejecting back to doing, and instances made with addInstance.
type rulesFixture struct {
	store domain.Store
	svc   *Service
	chat  *recordingChat
}

const rulesTemplate = "tpl_rules"

func newRulesFixture(t *testing.T) *rulesFixture {
	t.Helper()
	ctx := context.Background()
	store, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	steps := []domain.Step{
		{ID: "stp_todo", Key: "todo", Name: "Todo", Type: domain.StepTypeTask, Position: 0},
		{ID: "stp_doing", Key: "doing", Name: "Doing", Type: domain.StepTypeTask, Position: 1},
		{ID: "stp_review", Key: "review", Name: "Review", Type: domain.StepTypeGate, Position: 2,
			Approval: &domain.ApprovalConfig{Mode: domain.ApprovalModeAny, RequiredApprovers: 1, RejectionStepID: "stp_doing"}},
		{ID: "stp_done", Key: "done", Name: "Done", Type: domain.StepTypeTask, Position: 3},
	}
	for i := range steps {
		steps[i].TemplateID = rulesTemplate
	}
	trs := []domain.Transition{
		{ID: "tr_start", Key: "start", Name: "Start", FromStepID: "stp_todo", ToStepID: "stp_doing"},
		{ID: "tr_submit", Key: "submit", Name: "Submit", FromStepID: "stp_doing", ToStepID: "stp_review"},
		{ID: "tr_accept", Key: "accept", Name: "Accept", FromStepID: "stp_review", ToStepID: "stp_done"},
		{ID: "tr_rework", Key: "rework", Name: "Rework", FromStepID: "stp_review", ToStepID: "stp_doing"},
	}
	for i := range trs {
		trs[i].TemplateID = rulesTemplate
	}
	if err := store.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: rulesTemplate, Name: "rules", Version: 1, Steps: steps, Transitions: trs}); err != nil {
		t.Fatal(err)
	}
	chat := &recordingChat{}
	svc := New(store, nil, evaluators.New()).WithChat(chat)
	svc.rules.delays = []time.Duration{0, 0}
	return &rulesFixture{store: store, svc: svc, chat: chat}
}

// addInstance creates instance ins_<key> with key, rules and accepts. Its
// notices go to #<key>, pinging @<key>-lead.
func (f *rulesFixture) addInstance(t *testing.T, key string, accepts []string, rules ...domain.InstanceRule) *domain.WorkflowInstance {
	t.Helper()
	inst := &domain.WorkflowInstance{
		ID: "ins_" + key, Key: key, TemplateID: rulesTemplate, TemplateVersion: 1, TeamID: "team", Name: key,
		Rules: rules, AcceptsItemsFrom: accepts,
		IntegrationConfigs: []domain.IntegrationConfig{{ID: "ic_" + key, InstanceID: "ins_" + key, AdapterType: RuntimeAdapterType,
			Config: json.RawMessage(`{"notify_channel":"` + key + `","notify_mentions":["` + key + `-lead"]}`)}},
	}
	if err := f.svc.CheckInstanceRules(context.Background(), inst); err != nil {
		t.Fatalf("rules of %s: %v", key, err)
	}
	if err := f.store.CreateInstance(context.Background(), inst); err != nil {
		t.Fatal(err)
	}
	return inst
}

// newItem creates an item in an instance the way the API does.
func (f *rulesFixture) newItem(t *testing.T, instID, id string, fields string) *domain.WorkItem {
	t.Helper()
	w := &domain.WorkItem{ID: id, InstanceID: instID, Title: "Item " + id, CurrentStepID: "stp_todo", Priority: domain.PriorityNormal}
	if fields != "" {
		w.Fields = json.RawMessage(fields)
	}
	if err := f.store.CreateWorkItem(context.Background(), w); err != nil {
		t.Fatal(err)
	}
	f.svc.ItemCreated(context.Background(), w)
	f.svc.WaitRules()
	return w
}

func (f *rulesFixture) items(t *testing.T, instID string) []*domain.WorkItem {
	t.Helper()
	items, err := f.store.ListWorkItems(context.Background(), instID, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	return items
}

func (f *rulesFixture) run(t *testing.T, inst, rule, event string) *domain.RuleRun {
	t.Helper()
	r, err := f.store.GetRuleRun(context.Background(), inst, rule, event)
	if err != nil {
		t.Fatalf("run %s/%s/%s: %v", inst, rule, event, err)
	}
	return r
}

func (f *rulesFixture) transition(t *testing.T, id, tr string) {
	t.Helper()
	if _, err := f.svc.TransitionItem(context.Background(), TransitionRequest{WorkItemID: id, TransitionID: tr, ActorAgentID: "agent"}); err != nil {
		t.Fatalf("transition %s %s: %v", id, tr, err)
	}
	f.svc.WaitRules()
}

func fieldsOf(t *testing.T, w *domain.WorkItem) map[string]any {
	t.Helper()
	m := map[string]any{}
	if len(w.Fields) > 0 {
		if err := json.Unmarshal(w.Fields, &m); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

func createIn(instance, title string, fields map[string]string) domain.RuleAction {
	return domain.RuleAction{CreateItem: &domain.RuleCreateItem{Instance: instance, Title: title, Fields: fields}}
}

func TestRules_ItemCreatedCreatesInAcceptingInstanceAndPosts(t *testing.T) {
	ctx := context.Background()
	f := newRulesFixture(t)
	f.addInstance(t, "infra", []string{"app"})
	f.addInstance(t, "app", nil, domain.InstanceRule{
		Key: "escalate", On: domain.TriggerItemCreated, When: `item.fields.kind == "infra"`,
		Vars: map[string]string{"team": "app"},
		Do: []domain.RuleAction{
			createIn("infra", "{{team}}: {{item.title}}", map[string]string{"source": "{{source.id}}", "kind": "{{item.fields.kind | upper}}"}),
			{Link: &domain.RuleLink{Type: "escalation"}},
			{Post: &domain.RulePost{Channel: "#ops", Mentions: []string{"{{team}}-lead"}, Text: "Queued {{created.id}} for {{source.id}}."}},
		},
	})
	f.newItem(t, "ins_app", "wi_other", `{"kind":"app"}`)
	src := f.newItem(t, "ins_app", "wi_src", `{"kind":"infra"}`)

	got := f.items(t, "ins_infra")
	if len(got) != 1 {
		t.Fatalf("infra items = %d, want 1 (the filter skips kind app)", len(got))
	}
	it := got[0]
	if it.Title != "app: Item wi_src" || it.CurrentStepID != "stp_todo" {
		t.Errorf("created item = %q at %s", it.Title, it.CurrentStepID)
	}
	if fl := fieldsOf(t, it); fl["source"] != "wi_src" || fl["kind"] != "INFRA" {
		t.Errorf("created fields = %v", fl)
	}
	run := f.run(t, "ins_app", "escalate", "item.created:wi_src")
	if run.Status != domain.RuleRunSucceeded || run.Depth != 1 || len(run.ItemIDs) != 1 || run.ItemIDs[0] != it.ID {
		t.Errorf("run = %+v", run)
	}
	links, _ := f.store.ListExternalLinks(ctx, src.ID)
	if len(links) != 1 || links[0].Adapter != domain.RuleLinkAdapter || links[0].ServiceType != "escalation" || links[0].ExternalID != it.ID {
		t.Errorf("source links = %+v", links)
	}
	back, _ := f.store.ListExternalLinks(ctx, it.ID)
	if len(back) != 1 || back[0].ExternalID != src.ID {
		t.Errorf("created item links = %+v", back)
	}
	posts := f.chat.notices
	if len(posts) != 1 || posts[0].Channel != "ops" || len(posts[0].Mentions) != 1 || posts[0].Mentions[0] != "app-lead" ||
		!strings.Contains(posts[0].Content, "Queued "+it.ID+" for wi_src.") {
		t.Fatalf("posts = %+v", posts)
	}

	// Firing the same event again (a replay) runs nothing.
	inst, _ := f.store.GetInstance(ctx, "ins_app")
	f.svc.emitItemCreated(ctx, inst, src)
	f.svc.WaitRules()
	if n := len(f.items(t, "ins_infra")); n != 1 {
		t.Fatalf("infra items after replay = %d", n)
	}
	if len(f.chat.notices) != 1 {
		t.Fatalf("posts after replay = %d", len(f.chat.notices))
	}
}

func TestRules_CreateItemNeedsAcceptsItemsFrom(t *testing.T) {
	ctx := context.Background()
	f := newRulesFixture(t)
	f.addInstance(t, "infra", nil)
	rule := domain.InstanceRule{Key: "q", On: domain.TriggerItemCreated, Do: []domain.RuleAction{createIn("infra", "x", nil)}}

	// Refused when the rule is applied.
	err := f.svc.CheckInstanceRules(ctx, &domain.WorkflowInstance{ID: "ins_app", Key: "app", Rules: []domain.InstanceRule{rule}})
	if !errors.Is(err, domain.ErrValidation) || !strings.Contains(err.Error(), "accepts_items_from") {
		t.Fatalf("check = %v", err)
	}
	if err := f.svc.CheckInstanceRules(ctx, &domain.WorkflowInstance{ID: "ins_app", Key: "app", Rules: []domain.InstanceRule{
		{Key: "q", On: domain.TriggerItemCreated, Do: []domain.RuleAction{createIn("nowhere", "x", nil)}}}}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("check unknown target = %v", err)
	}

	// And at runtime, when the target stops accepting.
	infra, _ := f.store.GetInstance(ctx, "ins_infra")
	infra.AcceptsItemsFrom = []string{"app"}
	_ = f.store.UpdateInstance(ctx, infra)
	f.addInstance(t, "app", nil, rule)
	infra.AcceptsItemsFrom = []string{}
	_ = f.store.UpdateInstance(ctx, infra)
	f.newItem(t, "ins_app", "wi_1", "")
	if n := len(f.items(t, "ins_infra")); n != 0 {
		t.Fatalf("infra items = %d, want none", n)
	}
	run := f.run(t, "ins_app", "q", "item.created:wi_1")
	if run.Status != domain.RuleRunFailed || run.Attempts != 1 || !strings.Contains(run.Error, "does not accept items") {
		t.Fatalf("run = %+v", run)
	}
	var notices []domain.ChatNotice
	for _, n := range f.chat.notices {
		if n.Channel == "app" {
			notices = append(notices, n)
		}
	}
	if len(notices) != 1 || !strings.Contains(notices[0].Content, "Rule `q` failed") || notices[0].Mentions[0] != "app-lead" {
		t.Fatalf("failure notices = %+v", notices)
	}
	evs, _ := f.store.ListAuditEventsFiltered(ctx, domain.AuditFilter{WorkflowID: "ins_app", EventType: string(domain.AuditEventRuleRunFailed)})
	if len(evs) != 1 || evs[0].AgentID != "system:instance:app" {
		t.Fatalf("audit = %+v", evs)
	}
}

func TestRules_NeverFireOnOwnEvents(t *testing.T) {
	f := newRulesFixture(t)
	// Every new item makes a follow-up item in the same instance: without
	// the loop guard this never ends.
	f.addInstance(t, "app", nil, domain.InstanceRule{Key: "follow", On: domain.TriggerItemCreated,
		Do: []domain.RuleAction{createIn("", "Follow-up of {{item.title}}", nil)}})
	f.newItem(t, "ins_app", "wi_1", "")
	if n := len(f.items(t, "ins_app")); n != 2 {
		t.Fatalf("items = %d, want 2", n)
	}
}

func TestRules_ChainDepthIsBounded(t *testing.T) {
	ctx := context.Background()
	f := newRulesFixture(t)
	// a -> b -> c -> d -> e: each instance's rule queues an item in the next.
	keys := []string{"a", "b", "c", "d", "e"}
	for i := len(keys) - 1; i >= 0; i-- {
		var rules []domain.InstanceRule
		if i+1 < len(keys) {
			rules = []domain.InstanceRule{{Key: "next", On: domain.TriggerItemCreated, Do: []domain.RuleAction{createIn(keys[i+1], "from "+keys[i], nil)}}}
		}
		var accepts []string
		if i > 0 {
			accepts = []string{keys[i-1]}
		}
		f.addInstance(t, keys[i], accepts, rules...)
	}
	f.newItem(t, "ins_a", "wi_1", "")
	for i := 0; i < 10; i++ { // runs start more runs in the background
		f.svc.WaitRules()
	}
	for _, c := range []struct {
		key  string
		want int
	}{{"b", 1}, {"c", 1}, {"d", 1}, {"e", 0}} {
		if n := len(f.items(t, "ins_"+c.key)); n != c.want {
			t.Errorf("items in %s = %d, want %d", c.key, n, c.want)
		}
	}
	d := f.items(t, "ins_d")[0]
	if _, err := f.store.GetRuleRun(ctx, "ins_d", "next", "item.created:"+d.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("depth-4 run recorded: %v", err)
	}
	evs, _ := f.store.ListAuditEventsFiltered(ctx, domain.AuditFilter{WorkflowID: "ins_d", EventType: string(domain.AuditEventRuleSkipped)})
	if len(evs) != 1 {
		t.Errorf("skip audits = %d, want 1", len(evs))
	}
}

func TestRules_StepAndGateTriggers(t *testing.T) {
	ctx := context.Background()
	f := newRulesFixture(t)
	f.addInstance(t, "app", nil,
		domain.InstanceRule{Key: "on-review", On: domain.TriggerItemEnteredStep, When: `step == "review"`, Do: []domain.RuleAction{
			{UpdateFields: &domain.RuleUpdateFields{Fields: map[string]string{"entered": "{{from_step}}->{{to_step}} via {{transition}}"}}},
		}},
		domain.InstanceRule{Key: "on-leave", On: domain.TriggerItemLeftStep, When: `event.step == "todo"`, Do: []domain.RuleAction{
			{UpdateFields: &domain.RuleUpdateFields{Fields: map[string]string{"left_todo": "yes"}}},
		}},
		domain.InstanceRule{Key: "on-approved", On: domain.TriggerGateApproved, Do: []domain.RuleAction{
			{Post: &domain.RulePost{Text: "{{actor}} approved {{item.id}} at {{step}}: {{comment}}"}},
		}},
		domain.InstanceRule{Key: "on-rejected", On: domain.TriggerGateRejected, Do: []domain.RuleAction{
			{Post: &domain.RulePost{Mentions: []string{}, Text: "rejected {{item.id}}"}},
		}},
	)
	w := f.newItem(t, "ins_app", "wi_1", "")
	f.transition(t, w.ID, "start")
	f.transition(t, w.ID, "submit")
	got, _ := f.store.GetWorkItem(ctx, w.ID)
	fl := fieldsOf(t, got)
	if fl["entered"] != "doing->review via submit" || fl["left_todo"] != "yes" {
		t.Fatalf("fields = %v", fl)
	}
	if _, err := f.svc.RejectItem(ctx, RejectRequest{WorkItemID: w.ID, AgentID: "lead", Comment: "no"}); err != nil {
		t.Fatal(err)
	}
	f.svc.WaitRules()
	f.transition(t, w.ID, "submit")
	if _, err := f.svc.ApproveItem(ctx, ApproveRequest{WorkItemID: w.ID, AgentID: "lead", Comment: "lgtm"}); err != nil {
		t.Fatal(err)
	}
	f.svc.WaitRules()
	var texts []string
	for _, n := range f.chat.notices {
		texts = append(texts, n.Content)
		if strings.Contains(n.Content, "rejected") && len(n.Mentions) != 0 {
			t.Errorf("mentions: [] pinged %v", n.Mentions)
		}
		if strings.Contains(n.Content, "approved") && (len(n.Mentions) != 1 || n.Mentions[0] != "app-lead") {
			t.Errorf("default mentions = %v", n.Mentions)
		}
	}
	joined := strings.Join(texts, "\n")
	if !strings.Contains(joined, "rejected wi_1") || !strings.Contains(joined, "lead approved wi_1 at review: lgtm") {
		t.Fatalf("notices = %q", texts)
	}
}

func TestRules_TransitionSourceAndLinkedItems(t *testing.T) {
	ctx := context.Background()
	f := newRulesFixture(t)
	f.addInstance(t, "infra", []string{"app"}, domain.InstanceRule{
		// When an infra item is done, the app items linked to it resume.
		Key: "resume", On: domain.TriggerItemEnteredStep, When: `step == "done"`,
		Do: []domain.RuleAction{{Transition: &domain.RuleTransition{Item: domain.RuleItemLinked, Transition: "start"}}},
	})
	// Rules only act on items of instances that accept items from them.
	f.addInstance(t, "app", []string{"infra"}, domain.InstanceRule{
		Key: "block", On: domain.TriggerItemCreated, When: `item.fields.needs_infra == true`,
		Do: []domain.RuleAction{createIn("infra", "Infra for {{item.id}}", nil), {Link: &domain.RuleLink{}}},
	})
	src := f.newItem(t, "ins_app", "wi_1", `{"needs_infra":true}`)
	other := f.newItem(t, "ins_app", "wi_2", ``)
	infra := f.items(t, "ins_infra")[0]
	// A linked item elsewhere in its workflow is left alone.
	if err := f.store.UpsertExternalLink(ctx, &domain.ExternalLink{WorkItemID: infra.ID, Adapter: domain.RuleLinkAdapter, ServiceType: "related", ExternalID: other.ID}); err != nil {
		t.Fatal(err)
	}
	f.transition(t, other.ID, "start")
	f.transition(t, infra.ID, "start")
	f.transition(t, infra.ID, "submit")
	if _, err := f.svc.ApproveItem(ctx, ApproveRequest{WorkItemID: infra.ID, AgentID: "lead"}); err != nil {
		t.Fatal(err)
	}
	f.svc.WaitRules()
	got, _ := f.store.GetWorkItem(ctx, src.ID)
	if got.CurrentStepID != "stp_doing" {
		t.Fatalf("source item at %s, want doing", got.CurrentStepID)
	}
	run := f.run(t, "ins_infra", "resume", f.lastTransitionEvent(t, infra.ID))
	if run.Status != domain.RuleRunSucceeded {
		t.Fatalf("resume run = %+v", run)
	}
	hist, _ := f.store.GetTransitionHistory(ctx, src.ID)
	if len(hist) != 1 || hist[0].TriggeredBy != "system:instance:infra" {
		t.Fatalf("history = %+v", hist)
	}
}

func (f *rulesFixture) lastTransitionEvent(t *testing.T, itemID string) string {
	t.Helper()
	hist, err := f.store.GetTransitionHistory(context.Background(), itemID)
	if err != nil || len(hist) == 0 {
		t.Fatalf("history: %v", err)
	}
	last := hist[0]
	for _, h := range hist {
		if h.ToStepID == "stp_done" {
			last = h
		}
	}
	return "item.entered_step:" + last.ID
}

func TestRules_ActionRetriedThenOneFailureNotice(t *testing.T) {
	ctx := context.Background()
	f := newRulesFixture(t)
	f.addInstance(t, "app", nil, domain.InstanceRule{Key: "q", On: domain.TriggerItemCreated, When: `item.id == "wi_1"`,
		FailureNotice: "⚠️ could not queue for {{item.id}}: {{error}}",
		Do:            []domain.RuleAction{createIn("", "x", nil)}})
	var calls atomic.Int32
	f.svc.rules.create = func(context.Context, *domain.WorkItem) error {
		calls.Add(1)
		return errors.New("database is locked")
	}
	f.newItem(t, "ins_app", "wi_1", "")
	if n := calls.Load(); n != ruleAttempts {
		t.Fatalf("attempts = %d, want %d", n, ruleAttempts)
	}
	run := f.run(t, "ins_app", "q", "item.created:wi_1")
	if run.Status != domain.RuleRunFailed || run.Attempts != 3 || run.Error != "the work item could not be saved" {
		t.Fatalf("run = %+v", run)
	}
	if len(f.chat.notices) != 1 || f.chat.notices[0].Content != "@app-lead ⚠️ could not queue for wi_1: the work item could not be saved" {
		t.Fatalf("notices = %+v", f.chat.notices)
	}
	evs, _ := f.store.ListAuditEventsFiltered(ctx, domain.AuditFilter{WorkflowID: "ins_app", EventType: string(domain.AuditEventRuleRunFailed)})
	if len(evs) != 1 {
		t.Fatalf("failure audits = %d", len(evs))
	}
}

func TestRules_ScheduleRunsOncePerSlot(t *testing.T) {
	ctx := context.Background()
	f := newRulesFixture(t)
	f.addInstance(t, "app", nil, domain.InstanceRule{Key: "daily", On: domain.TriggerSchedule, Schedule: "0 9 * * *",
		Do: []domain.RuleAction{createIn("", "Standup {{slot}}", nil)}})
	day := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	// No slot in the window: nothing.
	f.svc.FireRuleSchedules(ctx, day, day.Add(8*time.Hour))
	// Missed slots coalesce into the latest one.
	f.svc.FireRuleSchedules(ctx, day.Add(-48*time.Hour), day.Add(10*time.Hour))
	// Two replicas, or a repeated check, see the same slot.
	f.svc.FireRuleSchedules(ctx, day.Add(8*time.Hour), day.Add(10*time.Hour))
	f.svc.WaitRules()
	items := f.items(t, "ins_app")
	if len(items) != 1 || items[0].Title != "Standup 2026-12-18T09:00:00Z" {
		t.Fatalf("items = %d %v", len(items), items)
	}
	f.run(t, "ins_app", "daily", "schedule:2026-12-18T09:00:00Z")
}

// Schedule rules see the instance's runtime integration config, which
// ListInstances leaves out: default post channel and mentions, and the
// failure notice.
func TestRules_ScheduleUsesRuntimeNotifyDefaults(t *testing.T) {
	ctx := context.Background()
	f := newRulesFixture(t)
	f.addInstance(t, "app", nil,
		domain.InstanceRule{Key: "daily-post", On: domain.TriggerSchedule, Schedule: "0 9 * * *",
			Do: []domain.RuleAction{{Post: &domain.RulePost{Text: "standup {{slot}}"}}}},
		domain.InstanceRule{Key: "daily-fail", On: domain.TriggerSchedule, Schedule: "0 9 * * *",
			FailureNotice: "could not open standup {{slot}}: {{error}}",
			Do:            []domain.RuleAction{createIn("", "Standup {{slot}}", nil)}},
	)
	f.svc.rules.create = func(context.Context, *domain.WorkItem) error { return errors.New("database is locked") }
	day := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	f.svc.FireRuleSchedules(ctx, day, day.Add(10*time.Hour))
	f.svc.WaitRules()
	var post, fail *domain.ChatNotice
	for i, n := range f.chat.notices {
		switch {
		case strings.Contains(n.Content, "could not open standup"):
			fail = &f.chat.notices[i]
		case strings.Contains(n.Content, "standup 2026-12-18T09:00:00Z"):
			post = &f.chat.notices[i]
		}
	}
	if post == nil || post.Channel != "app" || len(post.Mentions) != 1 || post.Mentions[0] != "app-lead" {
		t.Fatalf("post notice = %+v (all: %+v)", post, f.chat.notices)
	}
	if fail == nil || fail.Channel != "app" || fail.Content != "@app-lead could not open standup 2026-12-18T09:00:00Z: the work item could not be saved" {
		t.Fatalf("failure notice = %+v (all: %+v)", fail, f.chat.notices)
	}
	if run := f.run(t, "ins_app", "daily-fail", "schedule:2026-12-18T09:00:00Z"); run.Status != domain.RuleRunFailed {
		t.Fatalf("run = %+v", run)
	}
}

func TestRules_UpstreamTriggers(t *testing.T) {
	ctx := context.Background()
	f := newEventsFixture(t, eventsGitHubConfig, `{}`)
	f.svc.rules.delays = []time.Duration{0, 0}
	inst, _ := f.store.GetInstance(ctx, "ins_wk")
	inst.Rules = []domain.InstanceRule{{Key: "pr", On: "upstream.pull_request.*", When: `!event.backfill`,
		Do: []domain.RuleAction{{Post: &domain.RulePost{Channel: "audit", Mentions: []string{}, Text: "{{type}} {{action}} #{{number}} in {{repo}}"}}}}}
	if err := f.store.UpdateInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}
	f.feed.add(domain.UpstreamEvent{Type: "pull_request", Action: "opened", Number: 7})
	backfilled := domain.UpstreamEvent{Type: "pull_request", Action: "closed", Number: 8, Backfill: true}
	f.feed.add(backfilled)
	f.feed.add(domain.UpstreamEvent{Type: "release", Action: "ready", Tag: "v1"})
	f.poll(t)
	f.svc.WaitRules()
	got := f.noticesTo("audit")
	if len(got) != 1 || got[0].Content != "pull_request opened #7 in org/pub" {
		t.Fatalf("audit notices = %+v", got)
	}
}

func TestValidTriggers(t *testing.T) {
	for on, want := range map[string]bool{
		"upstream.release.ready": true, "upstream.pull_request.*": true, "upstream.pull_request.merged": true,
		"upstream.ci.*": true, "upstream.ci.failed": true, "item.created": true, "schedule": true,
		"upstream.pull_request.": false, "upstream.review.*": false, "item.*": false, "": false,
	} {
		if got := domain.ValidTrigger(on); got != want {
			t.Errorf("ValidTrigger(%q) = %v", on, got)
		}
	}
}
