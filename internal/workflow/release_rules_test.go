// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/pkg/config"
)

const handoffOps = "ins_ops"

// newHandoffFixture is an events fixture whose instance (key example-sdlc)
// has the rules of docs/examples/deploy-handoff-rules.yaml, plus "echo-*"
// rules posting what rules see of the source item to #audit. Deploy items go
// to ins_ops (key example-ops). wi_wk has the given fields.
func newHandoffFixture(t *testing.T, fields string) *eventsFixture {
	t.Helper()
	ctx := context.Background()
	c, err := config.Load("../../docs/examples/deploy-handoff-rules.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var rules []domain.InstanceRule
	for _, in := range c.Instances {
		if in.Key == "example-sdlc" {
			rules = in.Rules
		}
	}
	if len(rules) != 2 {
		t.Fatalf("example rules = %+v", rules)
	}
	for i, on := range []string{domain.TriggerReleaseReady, "upstream.pull_request.*", "upstream.ci.*", "upstream.issue.opened"} {
		rules = append(rules, domain.InstanceRule{Key: "echo-" + string(rune('a'+i)), On: on, Do: []domain.RuleAction{{Post: &domain.RulePost{
			Channel: "audit", Mentions: []string{},
			Text: "{{trigger}} source={{source.id | default('none')}} title={{source.title}} sha={{commit_sha | truncate(8)}}",
		}}}})
	}

	f := newEventsFixture(t, eventsGitHubConfig, fields)
	f.svc.rules.delays = []time.Duration{0, 0}
	f.feed.refs = map[string]map[string]string{"v1.0.0": {}, "v1.2.3": {}, "v2.0.0": {}, "v2.0.1": {}, "v3.0.0": {}, "v4.0.0": {}}
	if err := f.store.CreateInstance(ctx, &domain.WorkflowInstance{
		ID: handoffOps, Key: "example-ops", TemplateID: BuiltinDualForgeSDLCTemplateID, TemplateVersion: 1, TeamID: "team_1", Name: "ops",
		AcceptsItemsFrom: []string{"example-sdlc"},
		IntegrationConfigs: []domain.IntegrationConfig{{ID: "ic_ops", InstanceID: handoffOps, AdapterType: RuntimeAdapterType,
			Config: json.RawMessage(`{"notify_channel":"infrastructure","notify_mentions":["infrastructure"]}`)}},
	}); err != nil {
		t.Fatal(err)
	}
	inst, err := f.store.GetInstance(ctx, "ins_wk")
	if err != nil {
		t.Fatal(err)
	}
	inst.Key, inst.Rules = "example-sdlc", rules
	if err := f.svc.CheckInstanceRules(ctx, inst); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpdateInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *eventsFixture) addItem(t *testing.T, id, fields string) {
	t.Helper()
	if err := f.store.CreateWorkItem(context.Background(), &domain.WorkItem{
		ID: id, InstanceID: "ins_wk", Title: "Item " + id, CurrentStepID: "stp_df_done", Fields: json.RawMessage(fields),
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *eventsFixture) deployItems(t *testing.T) []*domain.WorkItem {
	t.Helper()
	items, err := f.store.ListWorkItems(context.Background(), handoffOps, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	return items
}

func stringFields(t *testing.T, w *domain.WorkItem) map[string]string {
	t.Helper()
	m := map[string]string{}
	if err := json.Unmarshal(w.Fields, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func (f *eventsFixture) handledItems(t *testing.T) [][]string {
	t.Helper()
	var out [][]string
	for _, a := range f.audits(t, domain.AuditEventGitHubEventHandled) {
		var ids []string
		raw, _ := a["work_item_ids"].([]any)
		for _, id := range raw {
			ids = append(ids, id.(string))
		}
		out = append(out, ids)
	}
	return out
}

func TestReleaseRules_HandoffFromMergedItem(t *testing.T) {
	ctx := context.Background()
	f := newHandoffFixture(t, `{"github_pr_merge_sha":"`+strings.ToUpper(mergeSHA)+`","deploy_changes":"new flag --x","deploy_rollout":"rolling","notify_mentions":[]}`)
	// Lower tiers of the same commit lose to the merge commit.
	f.addItem(t, "wi_pub", `{"published_commit":"`+mergeSHA+`"}`)
	f.addItem(t, "wi_head", `{"github_pr_head_sha":"`+mergeSHA+`"}`)
	f.feed.add(readyRelease("v1.2.3"))
	f.pollAndWait(t)

	deploys := f.deployItems(t)
	if len(deploys) != 1 {
		t.Fatalf("deploy items = %d, want 1", len(deploys))
	}
	d := deploys[0]
	if d.Title != "Deploy example v1.2.3" {
		t.Errorf("title = %q", d.Title)
	}
	want := map[string]string{
		"service": "example", "repo": "org/pub", "tag": "v1.2.3", "commit": mergeSHA[:8],
		"release_url": "https://github.com/org/pub/releases/tag/v1.2.3", "image": "ghcr.io/example-org/example:v1.2.3",
		"deploy_changes": "new flag --x", "deploy_rollout": "rolling", "source_item": "wi_wk",
	}
	if got := stringFields(t, d); !mapsEqual(got, want) {
		t.Errorf("fields = %v, want %v", got, want)
	}
	links, _ := f.store.ListExternalLinks(ctx, "wi_wk")
	if len(links) != 1 || links[0].Adapter != domain.RuleLinkAdapter || links[0].ServiceType != "deploys" || links[0].ExternalID != d.ID {
		t.Errorf("source links = %+v", links)
	}
	posts := f.noticesTo("infrastructure")
	if len(posts) != 1 || !slices.Equal(posts[0].Mentions, []string{"infrastructure"}) {
		t.Fatalf("handoff posts = %+v", posts)
	}
	for _, s := range []string{"`example` `v1.2.3` is released", "commit `" + mergeSHA[:8] + "`", "Operational changes: new flag --x",
		"Rollout type: rolling", "Queued " + d.ID + " (from wi_wk)", "https://github.com/org/pub/releases/tag/v1.2.3"} {
		if !strings.Contains(posts[0].Content, s) {
			t.Errorf("handoff post lacks %q: %q", s, posts[0].Content)
		}
	}
	echo := f.noticesTo("audit")
	if len(echo) != 1 || echo[0].Content != "upstream.release.ready source=wi_wk title=X sha="+mergeSHA[:8] {
		t.Errorf("echo = %+v", echo)
	}
	if got := f.handledItems(t); len(got) != 1 || !slices.Equal(got[0], []string{"wi_wk"}) {
		t.Errorf("handled work_item_ids = %v", got)
	}
	// The release notice keeps its instance-wide routing, though the
	// matched item asks for no mentions.
	ready := f.noticesTo("pub")
	if len(ready) != 1 || !strings.Contains(ready[0].Content, "is ready") || !slices.Equal(ready[0].Mentions, []string{"pub-lead"}) {
		t.Errorf("release notice = %+v", ready)
	}
	if _, err := f.store.GetRuleRun(ctx, "ins_wk", "deploy-coordination", "ev-1"); err == nil {
		t.Error("the coordination rule ran for a rolling release")
	}
}

func TestReleaseRules_FallbackToPublishedCommit(t *testing.T) {
	f := newHandoffFixture(t, `{}`)
	f.addItem(t, "wi_head", `{"github_pr_head_sha":"`+mergeSHA+`"}`)
	f.addItem(t, "wi_pub1", `{"published_commit":"`+mergeSHA+`","deploy_changes":"one"}`)
	f.addItem(t, "wi_pub2", `{"published_commit":"`+mergeSHA+`","deploy_changes":"two"}`)
	f.feed.add(readyRelease("v2.0.0"))
	f.pollAndWait(t)
	deploys := f.deployItems(t)
	if len(deploys) != 1 {
		t.Fatalf("deploy items = %d", len(deploys))
	}
	// Equally new items: the greater ID wins.
	if got := stringFields(t, deploys[0]); got["source_item"] != "wi_pub2" || got["deploy_changes"] != "two" {
		t.Fatalf("fields = %v", got)
	}

	// A head commit counts when nothing else matches.
	f.feed.add(domain.UpstreamEvent{Type: "release", Action: "ready", Tag: "v2.0.1", CommitSHA: headSHA})
	f.addItem(t, "wi_ff", `{"github_pr_head_sha":"`+headSHA+`"}`)
	f.pollAndWait(t)
	if got := f.handledItems(t); len(got) != 2 || !slices.Equal(got[1], []string{"wi_ff"}) {
		t.Fatalf("handled work_item_ids = %v", got)
	}
}

func TestNewestItem(t *testing.T) {
	t0 := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	a := &domain.WorkItem{ID: "wi_a", UpdatedAt: t0.Add(time.Minute)}
	b := &domain.WorkItem{ID: "wi_b", UpdatedAt: t0}
	c := &domain.WorkItem{ID: "wi_c", UpdatedAt: t0.Add(time.Minute)}
	if got := newestItem([]*domain.WorkItem{a, b}); got != a {
		t.Errorf("newest = %v, want wi_a", got.ID)
	}
	if got := newestItem([]*domain.WorkItem{c, a, b}); got != c {
		t.Errorf("tie = %v, want wi_c", got.ID)
	}
	if got := newestItem([]*domain.WorkItem{nil}); got != nil {
		t.Errorf("nil = %v", got)
	}
}

func TestReleaseRules_NonRollingAsksForCoordination(t *testing.T) {
	ctx := context.Background()
	f := newHandoffFixture(t, `{"github_pr_merge_sha":"`+mergeSHA+`","deploy_changes":"migration 042","deploy_rollout":"downtime"}`)
	f.feed.add(readyRelease("v3.0.0"))
	f.pollAndWait(t)
	if n := len(f.deployItems(t)); n != 0 {
		t.Fatalf("deploy items = %d, want none", n)
	}
	if _, err := f.store.GetRuleRun(ctx, "ins_wk", "deploy-handoff", "ev-1"); err == nil {
		t.Error("the rolling handoff ran")
	}
	if run := f.run(t, "deploy-coordination"); run.Status != domain.RuleRunSucceeded {
		t.Fatalf("coordination run = %+v", run)
	}
	var coord []domain.ChatNotice
	for _, n := range f.noticesTo("pub") {
		if strings.Contains(n.Content, "Coordinate it") {
			coord = append(coord, n)
		}
	}
	if len(coord) != 1 || !strings.Contains(coord[0].Content, "wi_wk asks for a `downtime` rollout") ||
		!strings.Contains(coord[0].Content, "migration 042") || !slices.Equal(coord[0].Mentions, []string{"pub-lead"}) {
		t.Fatalf("coordination notices = %+v", coord)
	}
	if n := len(f.noticesTo("infrastructure")); n != 0 {
		t.Fatalf("handoff posts = %d", n)
	}
}

func TestReleaseRules_ManualTagUsesDefaults(t *testing.T) {
	f := newHandoffFixture(t, `{}`)
	f.feed.add(domain.UpstreamEvent{Type: "release", Action: "ready", Tag: "v4.0.0", CommitSHA: "cccccccccccccccccccccccccccccccccccccccc"})
	f.pollAndWait(t)
	deploys := f.deployItems(t)
	if len(deploys) != 1 {
		t.Fatalf("deploy items = %d", len(deploys))
	}
	got := stringFields(t, deploys[0])
	if got["deploy_changes"] != "none" || got["deploy_rollout"] != "rolling" || got["source_item"] != "none" || got["commit"] != "cccccccc" ||
		got["release_url"] != "" {
		t.Fatalf("fields = %v", got)
	}
	// The optional link has nothing to link: the run still succeeds, on the
	// first attempt, without a failure notice.
	run := f.run(t, "deploy-handoff")
	if run.Status != domain.RuleRunSucceeded || run.Attempts != 1 || run.Error != "" {
		t.Fatalf("run = %+v", run)
	}
	for _, n := range f.chat.notices {
		if strings.Contains(n.Content, "failed") || strings.Contains(n.Content, "Couldn't") {
			t.Errorf("failure notice %q", n.Content)
		}
	}
	posts := f.noticesTo("infrastructure")
	if len(posts) != 1 || !strings.Contains(posts[0].Content, "Operational changes: none") || !strings.Contains(posts[0].Content, "(from a manual tag)") {
		t.Fatalf("handoff posts = %+v", posts)
	}
	if got := f.handledItems(t); len(got) != 1 || len(got[0]) != 0 {
		t.Fatalf("handled work_item_ids = %v", got)
	}
	if len(f.audits(t, domain.AuditEventRuleRunFailed)) != 0 {
		t.Fatal("a run failed")
	}
}

func TestUpstreamRules_SourceItemOfRoutedEvents(t *testing.T) {
	ctx := context.Background()
	f := newHandoffFixture(t, `{"github_pr_number":7,"github_pr_state":"open","github_pr_head_sha":"`+headSHA+`","upstream_branch":"feat/x"}`)
	if err := f.store.UpsertExternalLink(ctx, &domain.ExternalLink{WorkItemID: "wi_wk", ServiceType: "pull_request", Adapter: "github", ExternalID: "org/pub#7"}); err != nil {
		t.Fatal(err)
	}
	f.feed.add(domain.UpstreamEvent{Type: "ci", Action: "completed", Result: "failure", CommitSHA: headSHA, Branch: "feat/x", RunAttempt: 1})
	f.feed.add(domain.UpstreamEvent{Type: "pull_request", Action: "merged", Number: 7, CommitSHA: mergeSHA, AuthorAssociation: "OWNER", Title: "Add"})
	f.feed.add(domain.UpstreamEvent{Type: "issue", Action: "opened", Number: 3, AuthorAssociation: "MEMBER", Title: "Broken"})
	f.feed.add(domain.UpstreamEvent{Type: "pull_request", Action: "opened", Number: 9, AuthorAssociation: "OWNER"})
	f.pollAndWait(t)
	issue, err := f.store.FindWorkItemByExternalLink(ctx, "github", "issue", "org/pub#3")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, n := range f.noticesTo("audit") {
		got = append(got, n.Content)
	}
	slices.Sort(got)
	want := []string{
		"upstream.ci.completed source=wi_wk title=X sha=" + headSHA[:8],
		"upstream.issue.opened source=" + issue.ID + " title=Broken sha=",
		"upstream.pull_request.merged source=wi_wk title=X sha=" + mergeSHA[:8],
		"upstream.pull_request.opened source=none title= sha=",
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("echo =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func (f *eventsFixture) run(t *testing.T, rule string) *domain.RuleRun {
	t.Helper()
	r, err := f.store.GetRuleRun(context.Background(), "ins_wk", rule, "ev-1")
	if err != nil {
		t.Fatalf("run %s: %v", rule, err)
	}
	return r
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}
