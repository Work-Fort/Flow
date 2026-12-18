// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

const releaseHookTarget = "ins_infra"

// defaultReleaseHookCfg queues updates of "flow" in ins_infra and mentions
// @infrastructure in #infrastructure.
const defaultReleaseHookCfg = `{"tool":"flow","target_instance":"ins_infra","notify_channel":"infrastructure","notify_mentions":["infrastructure"]}`

// newReleaseHookFixture is an opted-in instance with a release hook that
// queues items in ins_infra. hookCfg replaces the default hook config when not
// empty; "-" leaves the hook out.
func newReleaseHookFixture(t *testing.T, hookCfg string) *eventsFixture {
	t.Helper()
	ctx := context.Background()
	f := newEventsFixture(t, eventsGitHubConfig, `{}`)
	if err := f.store.CreateInstance(ctx, &domain.WorkflowInstance{
		ID: releaseHookTarget, TemplateID: BuiltinDualForgeSDLCTemplateID, TemplateVersion: 1, TeamID: "team_1", Name: "infra",
	}); err != nil {
		t.Fatal(err)
	}
	if hookCfg == "" {
		hookCfg = defaultReleaseHookCfg
	}
	if hookCfg != "-" {
		inst, err := f.store.GetInstance(ctx, "ins_wk")
		if err != nil {
			t.Fatal(err)
		}
		inst.IntegrationConfigs = append(inst.IntegrationConfigs, domain.IntegrationConfig{
			ID: "ic_h", InstanceID: "ins_wk", AdapterType: ReleaseHookAdapterType, Config: json.RawMessage(hookCfg),
		})
		if err := f.store.UpdateInstance(ctx, inst); err != nil {
			t.Fatal(err)
		}
	}
	f.svc.rules.delays = []time.Duration{0, 0}
	return f
}

func (f *eventsFixture) pollAndWait(t *testing.T) {
	t.Helper()
	f.poll(t)
	f.svc.rules.wg.Wait()
}

// queued returns the items of the target instance.
func (f *eventsFixture) queued(t *testing.T) []*domain.WorkItem {
	t.Helper()
	items, err := f.store.ListWorkItems(context.Background(), releaseHookTarget, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	return items
}

// noticesTo returns the notices posted to channel.
func (f *eventsFixture) noticesTo(channel string) []domain.ChatNotice {
	f.chat.mu.Lock()
	defer f.chat.mu.Unlock()
	var out []domain.ChatNotice
	for _, n := range f.chat.notices {
		if n.Channel == channel {
			out = append(out, n)
		}
	}
	return out
}

func readyRelease(tag string) domain.UpstreamEvent {
	return domain.UpstreamEvent{Type: "release", Action: "ready", Tag: tag, CommitSHA: mergeSHA, URL: "https://github.com/org/pub/releases/tag/" + tag}
}

func TestReleaseHook_ReadyQueuesOneItemAndMentions(t *testing.T) {
	ctx := context.Background()
	f := newReleaseHookFixture(t, "")
	f.feed.add(readyRelease("v1.2.3"))
	f.pollAndWait(t)

	items := f.queued(t)
	if len(items) != 1 {
		t.Fatalf("queued items = %d, want 1", len(items))
	}
	it := items[0]
	if it.Title != "Update flow to v1.2.3" || it.ID != releaseHookItemID("ins_wk", "ev-1") {
		t.Errorf("item = %s %q", it.ID, it.Title)
	}
	var fields map[string]string
	if err := json.Unmarshal(it.Fields, &fields); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"tool": "flow", "repo": "org/pub", "tag": "v1.2.3", "source_tag": "v1.2.3",
		"commit": mergeSHA, "release_url": "https://github.com/org/pub/releases/tag/v1.2.3", "event_id": "ev-1",
		"source_instance": "ins_wk"}
	if len(fields) != len(want) {
		t.Errorf("fields = %v, want %v", fields, want)
	}
	for k, v := range want {
		if fields[k] != v {
			t.Errorf("fields[%s] = %q, want %q", k, fields[k], v)
		}
	}

	d, err := f.store.GetRuleRun(ctx, "ins_wk", ReleaseHookAdapterType, "ev-1")
	if err != nil || d.Status != domain.RuleRunSucceeded || d.Attempts != 1 {
		t.Fatalf("delivery = %+v, %v", d, err)
	}
	if len(f.audits(t, domain.AuditEventRuleRunSucceeded)) != 1 || len(f.audits(t, domain.AuditEventReleaseHookQueued)) != 1 {
		t.Error("queueing not audited")
	}
	mentions := f.noticesTo("infrastructure")
	if len(mentions) != 1 || len(mentions[0].Mentions) != 1 || mentions[0].Mentions[0] != "infrastructure" ||
		!strings.Contains(mentions[0].Content, "`flow` `v1.2.3`") || !strings.Contains(mentions[0].Content, it.ID) {
		t.Fatalf("mentions = %+v", mentions)
	}
	// The ready notice in the project channel is posted as before.
	var ready int
	for _, n := range f.chat.all() {
		if strings.Contains(n, "is ready") {
			ready++
		}
	}
	if ready != 1 {
		t.Errorf("notices = %q", f.chat.all())
	}
}

func TestReleaseHook_TagFilterAndStripPrefix(t *testing.T) {
	cases := []struct {
		name, cfg, tag string
		want           string // empty: nothing queued
	}{
		{name: "client go tag skipped", tag: "client/go/v1.2.0"},
		{name: "client tag skipped", tag: "client/v1.0.0"},
		{name: "other prefix skipped", tag: "cli-v1.2.0"},
		{name: "stripped prefix", tag: "cli-v1.2.0", want: "v1.2.0",
			cfg: `{"tool":"anvil","tag_pattern":"cli-v*","strip_prefix":"cli-","target_instance":"ins_infra","notify_channel":"infrastructure"}`},
		{name: "pattern excludes plain v", tag: "v1.2.0",
			cfg: `{"tool":"anvil","tag_pattern":"cli-v*","strip_prefix":"cli-","target_instance":"ins_infra"}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newReleaseHookFixture(t, c.cfg)
			f.feed.add(readyRelease(c.tag))
			f.pollAndWait(t)
			items := f.queued(t)
			if c.want == "" {
				if len(items) != 0 {
					t.Fatalf("queued %d items, want none", len(items))
				}
				return
			}
			if len(items) != 1 {
				t.Fatalf("queued %d items, want 1", len(items))
			}
			var fields map[string]string
			_ = json.Unmarshal(items[0].Fields, &fields)
			if fields["tag"] != c.want || fields["source_tag"] != c.tag || items[0].Title != "Update anvil to "+c.want {
				t.Fatalf("item %q fields = %v", items[0].Title, fields)
			}
		})
	}
}

func TestReleaseHook_NothingQueued(t *testing.T) {
	cases := []struct {
		name string
		cfg  string
		prep func(t *testing.T, f *eventsFixture)
		ev   domain.UpstreamEvent
	}{
		{name: "backfill", ev: func() domain.UpstreamEvent { e := readyRelease("v1"); e.Backfill = true; return e }()},
		{name: "failed release", ev: domain.UpstreamEvent{Type: "release", Action: "failed", Tag: "v1", CommitSHA: mergeSHA}},
		{name: "no config", cfg: "-", ev: readyRelease("v1")},
		{name: "invalid json", cfg: `{"tool":`, ev: readyRelease("v1")},
		{name: "no target", cfg: `{"tool":"flow"}`, ev: readyRelease("v1")},
		{name: "no tool", cfg: `{"target_instance":"ins_infra"}`, ev: readyRelease("v1")},
		{name: "bad pattern", cfg: `{"tool":"flow","target_instance":"ins_infra","tag_pattern":"v["}`, ev: readyRelease("v1")},
		{name: "not primed", ev: readyRelease("v1"), prep: func(t *testing.T, f *eventsFixture) {
			cur, _ := f.store.GetGitHubEventCursor(context.Background(), "ins_wk", "pub")
			cur.Primed = false
			_ = f.store.PutGitHubEventCursor(context.Background(), cur)
		}},
		{name: "recorded before the baseline", ev: readyRelease("v1"), prep: func(t *testing.T, f *eventsFixture) {
			cur, _ := f.store.GetGitHubEventCursor(context.Background(), "ins_wk", "pub")
			cur.BaselineAt = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
			_ = f.store.PutGitHubEventCursor(context.Background(), cur)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newReleaseHookFixture(t, c.cfg)
			if c.prep != nil {
				c.prep(t, f)
			}
			f.feed.add(c.ev)
			f.pollAndWait(t)
			if n := len(f.queued(t)); n != 0 {
				t.Fatalf("queued items = %d, want none", n)
			}
			if _, err := f.store.GetRuleRun(context.Background(), "ins_wk", ReleaseHookAdapterType, "ev-1"); !errors.Is(err, domain.ErrNotFound) {
				t.Fatalf("delivery recorded: %v", err)
			}
			if n := len(f.noticesTo("infrastructure")); n != 0 {
				t.Fatalf("mentions = %d, want none", n)
			}
			if n := len(f.audits(t, domain.AuditEventGitHubEventHandled)); n != 1 {
				t.Fatalf("recorded %d events, want 1", n)
			}
		})
	}
}

func TestReleaseHook_CreateFailsCappedRetriesThenOneNotice(t *testing.T) {
	ctx := context.Background()
	f := newReleaseHookFixture(t, "")
	var calls atomic.Int32
	f.svc.rules.create = func(context.Context, *domain.WorkItem) error {
		calls.Add(1)
		return errors.New("database is locked")
	}
	f.feed.add(readyRelease("v2.0.0"))
	f.pollAndWait(t)

	if n := calls.Load(); n != ruleAttempts {
		t.Fatalf("create attempts = %d, want %d", n, ruleAttempts)
	}
	d, err := f.store.GetRuleRun(ctx, "ins_wk", ReleaseHookAdapterType, "ev-1")
	if err != nil || d.Status != domain.RuleRunFailed || d.Attempts != 3 || d.Error != "the work item could not be saved" {
		t.Fatalf("delivery = %+v, %v", d, err)
	}
	var failures []domain.ChatNotice
	for _, n := range f.chat.notices {
		if strings.Contains(n.Content, "Couldn't queue") {
			failures = append(failures, n)
		}
	}
	const want = "⚠️ Couldn't queue the `flow` `v2.0.0` update: the work item could not be saved."
	if len(failures) != 1 || !strings.Contains(failures[0].Content, want) || failures[0].Channel == "infrastructure" {
		t.Fatalf("failure notices = %+v, want one %q in the project channel", failures, want)
	}
	if strings.Contains(failures[0].Content, "database is locked") {
		t.Errorf("notice leaks the internal error: %q", failures[0].Content)
	}
	if n := len(f.noticesTo("infrastructure")); n != 0 {
		t.Errorf("mentions = %d, want none", n)
	}
	if len(f.audits(t, domain.AuditEventRuleRunFailed)) != 1 || len(f.audits(t, domain.AuditEventReleaseHookFailed)) != 1 {
		t.Error("failure not audited")
	}

	// Polling again (or a restart) never refires the failed delivery.
	f.pollAndWait(t)
	if n := calls.Load(); n != ruleAttempts {
		t.Fatalf("create attempts after another poll = %d", n)
	}
}

func TestReleaseHook_RetrySucceeds(t *testing.T) {
	f := newReleaseHookFixture(t, "")
	var calls atomic.Int32
	f.svc.rules.create = func(ctx context.Context, w *domain.WorkItem) error {
		if calls.Add(1) == 1 {
			return errors.New("transient")
		}
		return f.store.CreateWorkItem(ctx, w)
	}
	f.feed.add(readyRelease("v1"))
	f.pollAndWait(t)
	if n := calls.Load(); n != 2 {
		t.Fatalf("create attempts = %d, want 2", n)
	}
	if n := len(f.queued(t)); n != 1 {
		t.Fatalf("queued items = %d, want 1", n)
	}
	for _, n := range f.chat.all() {
		if strings.Contains(n, "Couldn't queue") {
			t.Fatalf("unexpected failure notice %q", n)
		}
	}
}

func TestReleaseHook_MissingTargetIsNotRetried(t *testing.T) {
	f := newReleaseHookFixture(t, `{"tool":"flow","target_instance":"ins_gone","notify_channel":"infrastructure"}`)
	f.feed.add(readyRelease("v1"))
	f.pollAndWait(t)
	d, _ := f.store.GetRuleRun(context.Background(), "ins_wk", ReleaseHookAdapterType, "ev-1")
	if d == nil || d.Status != domain.RuleRunFailed || d.Attempts != 1 {
		t.Fatalf("delivery = %+v", d)
	}
	var n int
	for _, m := range f.chat.all() {
		if strings.Contains(m, "Couldn't queue the `flow` `v1` update: target instance `ins_gone` not found.") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("notices = %q", f.chat.all())
	}
}

func TestReleaseHook_MentionFailureStillQueued(t *testing.T) {
	ctx := context.Background()
	f := newReleaseHookFixture(t, "")
	f.chat.postErr = func(n domain.ChatNotice) error {
		if n.Channel == "infrastructure" {
			return errors.New("chat down")
		}
		return nil
	}
	f.feed.add(readyRelease("v1"))
	f.pollAndWait(t)
	if n := len(f.queued(t)); n != 1 {
		t.Fatalf("queued items = %d, want 1", n)
	}
	d, err := f.store.GetRuleRun(ctx, "ins_wk", ReleaseHookAdapterType, "ev-1")
	if err != nil || d.Status != domain.RuleRunSucceeded {
		t.Fatalf("delivery = %+v, %v", d, err)
	}
	for _, m := range f.chat.all() {
		if strings.Contains(m, "Couldn't queue") {
			t.Fatalf("unexpected failure notice %q", m)
		}
	}
}

func TestReleaseHook_DuplicateEventQueuesOnce(t *testing.T) {
	ctx := context.Background()
	f := newReleaseHookFixture(t, "")
	f.feed.add(readyRelease("v1"))
	f.pollAndWait(t)
	// A replay of the same event (crash before the cursor moved, or a second
	// reader) does not queue again.
	cur, _ := f.store.GetGitHubEventCursor(ctx, "ins_wk", "pub")
	cur.After = 0
	_ = f.store.PutGitHubEventCursor(ctx, cur)
	f.pollAndWait(t)
	// The same event under a new sequence number, as after a feed reset.
	f.feed.add(readyRelease("v1"))
	f.feed.events[1].ID = "ev-1"
	f.pollAndWait(t)
	// Two readers handling the same event at once.
	inst, _ := f.store.GetInstance(ctx, "ins_wk")
	ev := readyRelease("v3")
	ev.ID = "ev-dup"
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if err := f.svc.handleGitHubEvent(ctx, inst, "pub", &ev, false); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	f.svc.rules.wg.Wait()

	ids := map[string]int{}
	for _, it := range f.queued(t) {
		var fields map[string]string
		_ = json.Unmarshal(it.Fields, &fields)
		ids[fields["event_id"]]++
	}
	if len(ids) != 2 || ids["ev-1"] != 1 || ids["ev-dup"] != 1 {
		t.Fatalf("items per event = %v, want one each", ids)
	}
	if n := len(f.noticesTo("infrastructure")); n != 2 {
		t.Fatalf("mentions = %d, want 2", n)
	}
}
