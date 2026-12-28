// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
)

const reviewCfg = `{"memory_review":{"channel":"#dream","skill_doc":"doc_1","summary_owner":"alpha-lead","timeouts":{"agent":"1h"}}}`

func agentPrincipal(name string, lead bool) domain.Principal {
	return domain.Principal{Kind: "agent", Principal: "agt_" + name, Username: name, IsLead: lead, Enabled: true}
}

func member(name string) domain.DirectoryMember {
	return domain.DirectoryMember{Kind: "agent", Principal: "agt_" + name, Username: name}
}

type fakeReviewDirectory struct {
	teams      []domain.DirectoryTeam
	principals []domain.Principal
	err        error
	// memory gives an agent's documents; without an entry it has one.
	memory map[string]fakeMemory
}

type fakeMemory struct {
	readable, unreadable int
	err                  error
}

func (f *fakeReviewDirectory) AgentMemory(_ context.Context, id string) (int, int, error) {
	m, ok := f.memory[strings.TrimPrefix(id, "agt_")]
	if !ok {
		return 1, 0, nil
	}
	return m.readable, m.unreadable, m.err
}

func (f *fakeReviewDirectory) ListTeams(context.Context) ([]domain.DirectoryTeam, error) {
	return f.teams, f.err
}
func (f *fakeReviewDirectory) ListPrincipals(context.Context) ([]domain.Principal, error) {
	return f.principals, nil
}

func twoTeams() *fakeReviewDirectory {
	return &fakeReviewDirectory{
		principals: []domain.Principal{
			agentPrincipal("alpha-lead", true), agentPrincipal("alpha-dev", false),
			agentPrincipal("beta-lead", true), agentPrincipal("beta-dev", false),
			{Kind: "user", Principal: "usr_kaz", Username: "kaz", Enabled: true},
		},
		teams: []domain.DirectoryTeam{
			{ID: "tm_a", Slug: "alpha", Members: []domain.DirectoryMember{member("alpha-lead"), member("alpha-dev"), {Kind: "user", Principal: "usr_kaz"}},
				Projects: []domain.DirectoryProject{{ID: "prj_a", Name: "alpha"}}},
			{ID: "tm_b", Slug: "beta", Members: []domain.DirectoryMember{member("beta-lead"), member("beta-dev")}},
		},
	}
}

// noticeChat records notices once per idempotency key, as Sharkfin does.
type noticeChat struct {
	domain.ChatProvider
	notices []domain.ChatNotice
	err     error
	// refuse returns the error for a notice, if any.
	refuse func(domain.ChatNotice) error
	calls  int
}

func (c *noticeChat) PostNotice(_ context.Context, n domain.ChatNotice) (*domain.ChatNoticeResult, error) {
	c.calls++
	if c.err != nil {
		return nil, c.err
	}
	if c.refuse != nil {
		if err := c.refuse(n); err != nil {
			return nil, err
		}
	}
	if !slices.ContainsFunc(c.notices, func(o domain.ChatNotice) bool { return o.IdempotencyKey == n.IdempotencyKey }) {
		c.notices = append(c.notices, n)
	}
	return &domain.ChatNoticeResult{}, nil
}

type reviewFixture struct {
	svc   *Service
	store domain.Store
	chat  *noticeChat
	dir   *fakeReviewDirectory
}

func newReviewFixture(t *testing.T) *reviewFixture {
	t.Helper()
	return newReviewFixtureOn(t, openHumanStore(t))
}

// newReviewFixtureOn uses a store that has the built-in templates.
func newReviewFixtureOn(t *testing.T, store domain.Store) *reviewFixture {
	t.Helper()
	f := &reviewFixture{store: store, chat: &noticeChat{}, dir: twoTeams()}
	f.svc = New(f.store, nil, evaluators.New()).WithChat(f.chat).WithPrincipals(f.dir).WithTeamDirectory(f.dir).WithAgentMemory(f.dir)
	f.svc.rules.delays = []time.Duration{0, 0}
	if err := f.store.CreateInstance(context.Background(), &domain.WorkflowInstance{
		ID: "ins_mr", Key: "naps", TemplateID: BuiltinMemoryReviewTemplateID, TemplateVersion: 1, TeamID: "tm_a", Name: "naps", Status: domain.InstanceStatusActive,
		IntegrationConfigs: []domain.IntegrationConfig{{ID: "ic_mr", InstanceID: "ins_mr", AdapterType: RuntimeAdapterType, Config: json.RawMessage(reviewCfg)}},
		Rules: []domain.InstanceRule{{Key: "nap", On: domain.TriggerPoolReset, When: `account == "claude-work"`,
			Do: []domain.RuleAction{{MemoryReview: &domain.RuleMemoryReview{}}}}},
	}); err != nil {
		t.Fatal(err)
	}
	return f
}

var napTime = time.Date(2026, 12, 24, 4, 0, 0, 0, time.UTC)

func (f *reviewFixture) reset(at time.Time, account string) {
	f.svc.FirePoolResets(context.Background(), []domain.PoolReset{{Provider: "claude", Account: account, ResetAt: at}})
	f.svc.WaitRules()
}

// items returns the review items by "level owner assignee".
func (f *reviewFixture) items(t *testing.T) map[string]*domain.WorkItem {
	t.Helper()
	list, err := f.store.ListWorkItems(context.Background(), "ins_mr", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*domain.WorkItem{}
	for _, w := range list {
		out[reviewField(w, reviewFieldLevel)+" "+reviewField(w, reviewFieldOwner)+" "+reviewField(w, reviewFieldAssignee)] = w
	}
	return out
}

func (f *reviewFixture) move(t *testing.T, id, transition, reason, report string) {
	t.Helper()
	if _, err := f.svc.TransitionItem(context.Background(), TransitionRequest{WorkItemID: id, TransitionID: transition, ActorAgentID: "x", Reason: reason, Report: report}); err != nil {
		t.Fatal(err)
	}
	f.svc.WaitRules()
}

// posted counts the notices with prefix that mention who.
func (f *reviewFixture) posted(prefix, who string) int {
	n := 0
	for _, m := range f.chat.notices {
		if m.Channel == "dream" && strings.Contains(m.Content, prefix) && slices.Contains(m.Mentions, who) {
			n++
		}
	}
	return n
}

func TestMemoryReview_TreeAndOncePerReset(t *testing.T) {
	f := newReviewFixture(t)
	f.reset(napTime, "claude-personal")
	if n := len(f.items(t)); n != 0 {
		t.Fatalf("another account made %d items", n)
	}
	f.reset(napTime, "claude-work")
	items := f.items(t)
	want := []string{
		"agent alpha-dev alpha-dev", "agent alpha-lead alpha-lead", "agent beta-dev beta-dev", "agent beta-lead beta-lead",
		"org the organization alpha-lead", "project alpha alpha-lead", "team alpha alpha-lead", "team beta beta-lead",
	}
	if got := slices.Sorted(maps.Keys(items)); !slices.Equal(got, want) {
		t.Fatalf("items = %q", got)
	}
	for name, blockers := range map[string][]string{
		"agent alpha-dev alpha-dev":       nil,
		"team alpha alpha-lead":           {"agent alpha-dev alpha-dev", "agent alpha-lead alpha-lead"},
		"team beta beta-lead":             {"agent beta-dev beta-dev", "agent beta-lead beta-lead"},
		"project alpha alpha-lead":        {"team alpha alpha-lead"},
		"org the organization alpha-lead": {"project alpha alpha-lead", "team beta beta-lead"},
	} {
		open, err := f.svc.OpenBlockers(context.Background(), items[name].ID)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, b := range blockers {
			ids = append(ids, items[b].ID)
		}
		slices.Sort(ids)
		if !slices.Equal(open, ids) {
			t.Errorf("%s is blocked by %v, want %v", name, open, ids)
		}
	}
	w := items["team beta beta-lead"]
	if w.AssignedAgentID != "agt_beta-lead" {
		t.Errorf("assignee = %q", w.AssignedAgentID)
	}
	for _, s := range []string{"hive memory review --level team --owner tm_b", "doc_1", "--given-by", "--from", "--add-from", "#dream", "flow items transition " + w.ID + " --transition done"} {
		if !strings.Contains(w.Description, s) {
			t.Errorf("the description lacks %q:\n%s", s, w.Description)
		}
	}
	if len(f.chat.notices) != 4 {
		t.Fatalf("notices = %d, want one per agent", len(f.chat.notices))
	}

	// The same reset again, also a moment apart, makes nothing; the next one does.
	f.reset(napTime, "claude-work")
	f.reset(napTime.Add(900*time.Millisecond), "claude-work")
	if n := len(f.chat.notices); n != 4 {
		t.Fatalf("notices after the same reset = %d", n)
	}
	f.reset(napTime.Add(7*24*time.Hour), "claude-work")
	if n := len(f.chat.notices); n != 8 {
		t.Fatalf("notices after the next reset = %d", n)
	}
}

func TestMemoryReview_WakesUpwardsAndSums(t *testing.T) {
	f := newReviewFixture(t)
	f.reset(napTime, "claude-work")
	items := f.items(t)
	id := func(n string) string { return items[n].ID }
	f.move(t, id("agent beta-dev beta-dev"), "done", "", "merged=1 promoted=2")
	if f.posted(id("team beta beta-lead"), "beta-lead") != 0 {
		t.Fatal("the team's item was posted before its last blocker was done")
	}
	if _, err := f.svc.TransitionItem(context.Background(), TransitionRequest{WorkItemID: id("agent beta-lead beta-lead"), TransitionID: "skip"}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("skip without a reason: %v", err)
	}
	f.move(t, id("agent beta-lead beta-lead"), "skip", "asleep", "deleted=99")
	if f.posted(id("team beta beta-lead"), "beta-lead") != 1 {
		t.Fatal("the team's item was not posted once")
	}
	f.move(t, id("agent alpha-dev alpha-dev"), "done", "", "")
	f.move(t, id("agent alpha-lead alpha-lead"), "done", "", "**Merged**: 3, deleted: 4")
	f.move(t, id("team alpha alpha-lead"), "done", "", "flagged=1")
	f.move(t, id("project alpha alpha-lead"), "done", "", "merged=0")
	if f.posted(id("org the organization alpha-lead"), "alpha-lead") != 0 {
		t.Fatal("the organization's item was posted while a team was open")
	}
	f.move(t, id("team beta beta-lead"), "done", "", "merged=0")
	if f.posted(id("org the organization alpha-lead"), "alpha-lead") != 1 {
		t.Fatal("the organization's item was not posted once")
	}
	f.move(t, id("org the organization alpha-lead"), "done", "", "promoted=1")
	text := f.chat.notices[len(f.chat.notices)-1].Content
	for _, s := range []string{"`claude-work`", "merged 4, promoted 3, corrected 0, deleted 4, flagged 1", "agent 3, team 2, project 1, org 1",
		"Skipped: agent `beta-lead`", "without counts in the report: agent `alpha-dev`"} {
		if !strings.Contains(text, s) {
			t.Errorf("the summary lacks %q:\n%s", s, text)
		}
	}
}

func TestMemoryReview_SweepPostsLateAndMissedItems(t *testing.T) {
	f := newReviewFixture(t)
	f.reset(napTime, "claude-work")
	items := f.items(t)
	ctx, now := context.Background(), time.Now()
	f.svc.SweepStaleItems(ctx, now.Add(59*time.Minute))
	if n := len(f.chat.notices); n != 4 {
		t.Fatalf("notices before the timeout = %d", n)
	}
	for range 2 {
		f.svc.SweepStaleItems(ctx, now.Add(61*time.Minute))
	}
	dev := items["agent beta-dev beta-dev"].ID
	if f.posted("⏰ `"+dev, "beta-lead") != 1 || len(f.chat.notices) != 8 {
		t.Fatalf("late notices: %+v", f.chat.notices)
	}

	// The chat is down when the team's item becomes ready.
	f.chat.err = errors.New("down")
	f.move(t, dev, "done", "", "")
	f.move(t, items["agent beta-lead beta-lead"].ID, "done", "", "")
	f.chat.err = nil
	team := items["team beta beta-lead"].ID
	f.svc.SweepStaleItems(ctx, now)
	if f.posted(team, "beta-lead") != 0 {
		t.Fatal("the sweep posted an item of a run that may still be starting")
	}
	f.svc.SweepStaleItems(ctx, now.Add(10*time.Minute))
	if f.posted("💤 Nap time: `"+team, "beta-lead") != 1 {
		t.Fatal("the sweep did not post the missed item")
	}
}

// Only agents that Hive still has, and that have memory, get a review, and the
// review of a one-shot worker goes to its Lead.
func TestMemoryReview_OnlyAgentsThatCanReview(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		ctx := context.Background()
		if err := SeedBuiltinTemplates(ctx, store); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateInstance(ctx, &domain.WorkflowInstance{
			ID: "ins_sdlc", TemplateID: BuiltinDualForgeSDLCTemplateID, TemplateVersion: 1, TeamID: "tm_a", Name: "sdlc", Status: domain.InstanceStatusActive,
			IntegrationConfigs: []domain.IntegrationConfig{{ID: "ic_sdlc", InstanceID: "ins_sdlc", AdapterType: RuntimeAdapterType,
				Config: json.RawMessage(`{"worker_identity":["Alpha-Dev","beta-dev"]}`)}},
		}); err != nil {
			t.Fatal(err)
		}
		f := newReviewFixtureOn(t, store)
		alpha, beta := &f.dir.teams[0], &f.dir.teams[1]
		// gone is in the team, but no longer in the principal directory.
		alpha.Members = append(alpha.Members, member("retired"), member("gone"), member("hidden"))
		f.dir.principals = append(f.dir.principals, agentPrincipal("retired", false), agentPrincipal("hidden", false))
		f.dir.memory = map[string]fakeMemory{"retired": {}, "beta-dev": {}, "beta-lead": {}, "hidden": {unreadable: 2}, "gone": {readable: 5}}

		f.reset(napTime, "claude-work")
		if run := f.run(t); run.Status != domain.RuleRunSucceeded || len(run.Warnings) != 0 {
			t.Fatalf("run = %+v", run)
		}
		items := f.items(t)
		want := []string{
			"agent alpha-dev alpha-lead", "agent alpha-lead alpha-lead", "agent hidden hidden",
			"org the organization alpha-lead", "project alpha alpha-lead", "team alpha alpha-lead", "team beta beta-lead",
		}
		if got := slices.Sorted(maps.Keys(items)); !slices.Equal(got, want) {
			t.Fatalf("items = %q, want %q", got, want)
		}
		w := items["agent alpha-dev alpha-lead"]
		if w.AssignedAgentID != "agt_alpha-lead" || !strings.Contains(w.Description, "--owner agt_alpha-dev") || strings.Contains(w.Description, "your own memory") {
			t.Errorf("the worker's item is assigned to %q:\n%s", w.AssignedAgentID, w.Description)
		}
		if f.posted(w.ID, "alpha-lead") != 1 {
			t.Error("the Lead was not told about the worker's review")
		}
		// Nobody in the team beta has memory, so its own review can start.
		if open, err := f.svc.OpenBlockers(ctx, items["team "+beta.Slug+" beta-lead"].ID); err != nil || len(open) != 0 {
			t.Errorf("the team beta is blocked by %v, %v", open, err)
		}
		if f.posted(items["team beta beta-lead"].ID, "beta-lead") != 1 {
			t.Error("the review of the team beta was not posted")
		}
	})
}

// An agent whose memory Hive doesn't show keeps its review, with one warning;
// an outage fails the run before it makes any item.
func TestMemoryReview_UnknownMemory(t *testing.T) {
	f := newReviewFixture(t)
	f.dir.memory = map[string]fakeMemory{"alpha-dev": {err: domain.ErrPermissionDenied}, "beta-dev": {err: domain.ErrNotFound}}
	f.reset(napTime, "claude-work")
	run := f.run(t)
	if run.Status != domain.RuleRunSucceeded || len(run.Warnings) != 1 || !strings.Contains(run.Warnings[0], "`alpha-dev`, `beta-dev`") ||
		!strings.Contains(run.Warnings[0], "memory:read") {
		t.Errorf("run = %+v", run)
	}
	if n := len(f.items(t)); n != 8 {
		t.Errorf("items = %d", n)
	}

	f = newReviewFixture(t)
	f.dir.memory = map[string]fakeMemory{"beta-dev": {err: domain.ErrRuntimeUnavailable}}
	f.reset(napTime, "claude-work")
	if run := f.run(t); run.Status != domain.RuleRunFailed || !strings.Contains(run.Error, "the agents' memory could not be read") {
		t.Errorf("run = %+v", run)
	}
	if n := len(f.items(t)); n != 0 {
		t.Errorf("items = %d", n)
	}
}

func TestMemoryReview_FailureIsPosted(t *testing.T) {
	f := newReviewFixture(t)
	f.dir.err = domain.ErrPermissionDenied
	f.reset(napTime, "claude-work")
	runs, err := f.store.ListRuleRuns(context.Background(), "ins_mr", 10)
	if err != nil || len(runs) != 1 || runs[0].Status != domain.RuleRunFailed || !strings.Contains(runs[0].Error, "Hive's teams could not be read") {
		t.Fatalf("runs = %+v, %v", runs, err)
	}
	if n := len(f.items(t)); n != 0 {
		t.Errorf("items = %d", n)
	}
}

func TestPlanMemoryReview(t *testing.T) {
	parse := func(scope string) memoryReviewConfig {
		c, err := parseMemoryReview(json.RawMessage(`{"channel":"d","skill_doc":"s","summary_owner":"boss","scope":` + scope + `}`))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	off := agentPrincipal("app-old", false)
	off.Enabled = false
	people := []domain.Principal{agentPrincipal("boss", true), agentPrincipal("app-lead", true), agentPrincipal("app-web-lead", true),
		agentPrincipal("app-web-dev", false), agentPrincipal("helper", false), off}
	teams := []domain.DirectoryTeam{
		{ID: "tm_1", Slug: "one", Projects: []domain.DirectoryProject{{ID: "p1", Name: "app"}, {ID: "p2", Name: "app-web"}, {ID: "p3", Name: "misc"}},
			Members: []domain.DirectoryMember{member("app-lead"), member("app-web-lead"), member("app-web-dev"), member("helper"), member("app-old")}},
		{ID: "tm_2", Slug: "two", Members: []domain.DirectoryMember{member("helper")}},
	}
	plan := func(scope string) (map[string]reviewItem, error) {
		items, _, err := planMemoryReview("run", parse(scope), teams, people, reviewFacts{})
		out := map[string]reviewItem{}
		for _, it := range items {
			out[it.level+" "+it.owner+" "+it.assignee.Username] = it
		}
		if len(out) != len(items) {
			t.Errorf("%s: %d items, %d different", scope, len(items), len(out))
		}
		return out, err
	}
	got, err := plan(`{}`)
	if err != nil {
		t.Fatal(err)
	}
	// Longest project name wins, unknown ones go to the summary owner, an agent
	// in two teams has one item, and a switched off agent has none.
	for _, name := range []string{"project app app-lead", "project app-web app-web-lead", "project misc boss", "team two boss", "agent helper helper"} {
		if _, ok := got[name]; !ok {
			t.Errorf("no item %q in %v", name, slices.Sorted(maps.Keys(got)))
		}
	}
	if len(got) != 4+2+3+1 {
		t.Errorf("items = %v", slices.Sorted(maps.Keys(got)))
	}
	if a := got["agent app-web-dev app-web-dev"].above; a != "app-web-lead" {
		t.Errorf("above app-web-dev = %q", a)
	}
	if a := got["agent app-lead app-lead"].above; a != "boss" {
		t.Errorf("above a Lead = %q", a)
	}
	if got, err = plan(`{"projects":["app"]}`); err != nil || len(got) != 4+1+1+1 {
		t.Errorf("one project: %v, %v", slices.Sorted(maps.Keys(got)), err)
	}
	if got, err = plan(`{"teams":["two"]}`); err != nil || len(got) != 3 {
		t.Errorf("one team: %v, %v", slices.Sorted(maps.Keys(got)), err)
	}
	for _, scope := range []string{`{"teams":["three"]}`, `{"projects":["nope"]}`, `{"teams":["two"],"projects":["app"]}`} {
		if _, err := plan(scope); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: %v", scope, err)
		}
	}
	if _, _, err := planMemoryReview("run", parse(`{}`), teams, people[1:], reviewFacts{}); !errors.Is(err, domain.ErrValidation) {
		t.Errorf("unknown summary owner: %v", err)
	}
}

// Each team has one item, for the owner the config and Hive's directory give.
func TestMemoryReview_TeamOwner(t *testing.T) {
	for _, tc := range []struct {
		name, owners string
		// members of the team beta, whose names ending in -lead are Leads.
		members  []string
		want     string
		warning  bool
		failWith string
	}{
		{name: "owner by slug", owners: `{"Beta":"@beta-dev"}`, members: []string{"beta-lead", "beta-dev"}, want: "beta-dev"},
		{name: "owner by ID, over the summary owner", owners: `{"tm_b":"agt_beta-lead"}`, members: []string{"alpha-lead", "beta-lead"}, want: "beta-lead"},
		{name: "summary owner is a member", members: []string{"beta-lead", "beta-web-lead", "alpha-lead"}, want: "alpha-lead"},
		{name: "summary owner is a member next to one Lead", members: []string{"beta-lead", "alpha-dev", "alpha-lead"}, want: "alpha-lead"},
		{name: "only Lead", members: []string{"beta-lead", "beta-dev"}, want: "beta-lead"},
		{name: "several Leads", members: []string{"beta-lead", "beta-web-lead", "beta-dev"}, want: "alpha-lead", warning: true},
		{name: "several Leads and an owner", owners: `{"beta":"beta-web-lead"}`, members: []string{"beta-lead", "beta-web-lead"}, want: "beta-web-lead"},
		{name: "no Lead", members: []string{"beta-dev"}, want: "alpha-lead"},
		{name: "unknown team", owners: `{"gamma":"beta-lead"}`, members: []string{"beta-lead"}, failWith: "gamma"},
		{name: "unknown owner", owners: `{"beta":"nobody"}`, members: []string{"beta-lead"}, failWith: "nobody"},
		{name: "disabled owner", owners: `{"beta":"beta-old"}`, members: []string{"beta-lead"}, failWith: "beta-old"},
		{name: "team named twice", owners: `{"beta":"beta-dev","tm_b":"beta-lead"}`, members: []string{"beta-lead"}, failWith: "twice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f := newReviewFixture(t)
			old := agentPrincipal("beta-old", false)
			old.Enabled = false
			f.dir.principals = append(f.dir.principals, agentPrincipal("beta-web-lead", true), old)
			beta := &f.dir.teams[1]
			beta.Members, beta.Projects = nil, []domain.DirectoryProject{{ID: "prj_b", Name: "beta"}}
			for _, m := range tc.members {
				beta.Members = append(beta.Members, member(m))
			}
			if tc.owners != "" {
				inst, err := f.store.GetInstance(ctx, "ins_mr")
				if err != nil {
					t.Fatal(err)
				}
				inst.IntegrationConfigs[0].Config = json.RawMessage(strings.Replace(reviewCfg, `"timeouts"`, `"team_owners":`+tc.owners+`,"timeouts"`, 1))
				if err := f.store.UpdateInstance(ctx, inst); err != nil {
					t.Fatal(err)
				}
			}
			f.reset(napTime, "claude-work")
			run := f.run(t)
			if tc.failWith != "" {
				if run.Status != domain.RuleRunFailed || !strings.Contains(run.Error, tc.failWith) || len(f.items(t)) != 0 {
					t.Fatalf("run = %+v", run)
				}
				return
			}
			if run.Status != domain.RuleRunSucceeded || (len(run.Warnings) == 1) != tc.warning || len(run.Warnings) > 1 {
				t.Fatalf("run = %+v", run)
			}
			if tc.warning && (!strings.Contains(run.Warnings[0], "`beta`") || !strings.Contains(run.Warnings[0], "team_owners")) {
				t.Errorf("warning = %q", run.Warnings[0])
			}
			list, err := f.store.ListWorkItems(ctx, "ins_mr", "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			byID := map[string]*domain.WorkItem{}
			var team, project *domain.WorkItem
			for _, w := range list {
				byID[w.ID] = w
				if reviewField(w, reviewFieldOwner) != "beta" {
					continue
				}
				switch reviewField(w, reviewFieldLevel) {
				case domain.MemoryReviewTeam:
					if team != nil {
						t.Fatal("the team has two items")
					}
					team = w
				case domain.MemoryReviewProject:
					project = w
				}
			}
			if team == nil || project == nil {
				t.Fatalf("no item of the team or its project in %d items", len(list))
			}
			if team.AssignedAgentID != "agt_"+tc.want || reviewField(team, reviewFieldAssignee) != tc.want {
				t.Errorf("assigned to %q (%q), want %s", team.AssignedAgentID, reviewField(team, reviewFieldAssignee), tc.want)
			}
			blockers, err := f.svc.OpenBlockers(ctx, team.ID)
			if err != nil {
				t.Fatal(err)
			}
			var agents []string
			for _, b := range blockers {
				agents = append(agents, reviewField(byID[b], reviewFieldAssignee))
			}
			if slices.Sort(agents); !slices.Equal(agents, slices.Sorted(slices.Values(tc.members))) {
				t.Errorf("the team is blocked by %v, want %v", agents, tc.members)
			}
			if blockers, err = f.svc.OpenBlockers(ctx, project.ID); err != nil || !slices.Equal(blockers, []string{team.ID}) {
				t.Errorf("the project is blocked by %v, %v", blockers, err)
			}
		})
	}
}

func TestCheckInstanceMemoryReview(t *testing.T) {
	check := func(cfg string) error {
		return (&Service{}).CheckInstanceMemoryReview([]domain.IntegrationConfig{{AdapterType: RuntimeAdapterType, Config: json.RawMessage(cfg)}})
	}
	for _, ok := range []string{`{}`, `{"memory_review":null}`, reviewCfg} {
		if err := check(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{
		`{"memory_review":{}}`, `{"memory_review":"x"}`,
		`{"memory_review":{"channel":"a b","skill_doc":"s","summary_owner":"o"}}`,
		`{"memory_review":{"channel":"c","skill_doc":"s"}}`,
		`{"memory_review":{"channel":"c","skill_doc":"s","summary_owner":"o","chanel":"x"}}`,
		`{"memory_review":{"channel":"c","skill_doc":"s","summary_owner":"o","scope":{"teams":[""]}}}`,
		`{"memory_review":{"channel":"c","skill_doc":"s","summary_owner":"o","timeouts":{"agents":"2h"}}}`,
		`{"memory_review":{"channel":"c","skill_doc":"s","summary_owner":"o","team_owners":{"a":""}}}`,
		`{"memory_review":{"channel":"c","skill_doc":"s","summary_owner":"o","team_owners":{" ":"o"}}}`,
		`{"memory_review":{"channel":"c","skill_doc":"s","summary_owner":"o","timeouts":{"agent":"-2h"}}}`,
	} {
		if err := check(bad); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: %v", bad, err)
		}
	}
}
