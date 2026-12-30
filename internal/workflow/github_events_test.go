// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

const (
	headSHA  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	mergeSHA = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// fakeFeed is an in-memory Combine feed.
type fakeFeed struct {
	domain.GitForge
	events []domain.UpstreamEvent
	oldest int64
	latest *int64
	id     string
	err    error
	calls  int
	// trunk holds the commits of every branch, oldest first; empty means that
	// branches cannot be read.
	trunk []string
	fakeRefs
}

func (f *fakeFeed) CompareBranch(context.Context, string, string, string) (*domain.BranchComparison, error) {
	return nil, errors.New("not supported")
}

func (f *fakeFeed) BranchTip(context.Context, string, string) (string, error) {
	if len(f.trunk) == 0 {
		return "", errors.New("combine down")
	}
	return f.trunk[len(f.trunk)-1], nil
}

func (f *fakeFeed) BranchContains(_ context.Context, _, _, commit string) (bool, error) {
	return slices.Contains(f.trunk, commit), nil
}

func (f *fakeFeed) ListAddedFiles(_ context.Context, _, base, head string) ([]string, error) {
	var added []string
	for p := range f.refs[head] {
		if _, ok := f.refs[base][p]; !ok {
			added = append(added, p)
		}
	}
	return added, nil
}

func (f *fakeFeed) Name() string { return "combine" }

func (f *fakeFeed) ListUpstreamEvents(_ context.Context, repo string, after int64, limit int) (*domain.UpstreamEventPage, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	if repo != "pub" {
		return nil, fmt.Errorf("unexpected repo %q", repo)
	}
	p := &domain.UpstreamEventPage{NextAfter: after, OldestSeq: f.oldest, LatestSeq: f.latest, FeedID: f.id}
	for _, e := range f.events {
		if e.Seq <= after {
			continue
		}
		if len(p.Events) == limit {
			p.HasMore = true
			break
		}
		p.Events = append(p.Events, e)
		p.NextAfter = e.Seq
	}
	return p, nil
}

// add appends an event with defaults filled in.
func (f *fakeFeed) add(e domain.UpstreamEvent) {
	e.Seq = int64(len(f.events)) + 1
	if n := len(f.events); n > 0 {
		e.Seq = f.events[n-1].Seq + 1
	}
	if e.ID == "" {
		e.ID = fmt.Sprintf("ev-%d", e.Seq)
	}
	e.UpstreamRepo = "Org/Pub"
	e.RecordedAt = time.Date(2026, 12, 15, 12, 0, int(e.Seq), 0, time.UTC)
	f.events = append(f.events, e)
}

type fakeGitHub struct {
	domain.GitForge
	body     string
	issueErr error
	closeErr map[int64]error
	closed   []int64
	pr       *domain.ForgePullRequest // nil: GetPullRequest fails

	checks    []domain.CommitCheck
	checksErr error
	checkRead int

	fakeRefs
}

func (g *fakeGitHub) ListFiles(_ context.Context, _, ref, dir string) ([]string, error) {
	files, ok := g.refs[ref]
	var names []string
	for p := range files {
		if d, name := path.Split(p); strings.TrimSuffix(d, "/") == dir {
			names = append(names, name)
		}
	}
	if !ok || (dir != "" && names == nil) {
		return nil, domain.ErrNotFound
	}
	return names, nil
}

// fakeRefs are the tags of a repository.
type fakeRefs struct {
	// refs are the files of each tag, by path. Tests that read a tag not in
	// it get ErrNotFound.
	refs    map[string]map[string]string
	refsErr error
	refRead int
	// refRepo is the repository of the last read.
	refRepo string
}

func (r *fakeRefs) ListTags(_ context.Context, repo string) ([]string, error) {
	r.refRead++
	r.refRepo = repo
	return slices.Collect(maps.Keys(r.refs)), r.refsErr
}

func (r *fakeRefs) ReadFile(_ context.Context, _, ref, p string) ([]byte, error) {
	text, ok := r.refs[ref][p]
	if !ok {
		return nil, domain.ErrNotFound
	}
	return []byte(text), nil
}

func (g *fakeGitHub) ListCommitChecks(context.Context, string, string) ([]domain.CommitCheck, error) {
	g.checkRead++
	return g.checks, g.checksErr
}

func (g *fakeGitHub) Name() string { return "github" }
func (g *fakeGitHub) GetPullRequest(context.Context, string, int64) (*domain.ForgePullRequest, error) {
	if g.pr == nil {
		return nil, errors.New("github down")
	}
	pr := *g.pr
	return &pr, nil
}
func (g *fakeGitHub) GetIssue(context.Context, string, int64) (*domain.ForgeIssue, error) {
	return &domain.ForgeIssue{Body: g.body}, g.issueErr
}
func (g *fakeGitHub) UpdateIssue(_ context.Context, in domain.UpdateIssueInput) (*domain.ForgeIssue, error) {
	if err := g.closeErr[in.Number]; err != nil {
		return nil, err
	}
	g.closed = append(g.closed, in.Number)
	return &domain.ForgeIssue{}, nil
}

type eventsFixture struct {
	*workerFixture
	feed *fakeFeed
	gh   *fakeGitHub
	chat *recordingChat
}

const eventsGitHubConfig = `{"repo":"org/pub","default_base":"master","auto_close_on_pr_merge":true,"events":true}`

// newEventsFixture returns an opted-in instance that has finished its first
// sync. Its work item wi_wk has the given fields.
func newEventsFixture(t *testing.T, githubCfg, fields string) *eventsFixture {
	t.Helper()
	ctx := context.Background()
	f := &eventsFixture{
		workerFixture: newWorkerFixture(t, "", fields, false),
		feed:          &fakeFeed{}, gh: &fakeGitHub{}, chat: &recordingChat{},
	}
	inst, err := f.store.GetInstance(ctx, "ins_wk")
	if err != nil {
		t.Fatal(err)
	}
	inst.IntegrationConfigs = []domain.IntegrationConfig{
		{ID: "ic_c", InstanceID: "ins_wk", AdapterType: "combine", Config: json.RawMessage(`{"repo":"pub"}`)},
		{ID: "ic_g", InstanceID: "ins_wk", AdapterType: "github", Config: json.RawMessage(githubCfg)},
		{ID: "ic_r", InstanceID: "ins_wk", AdapterType: RuntimeAdapterType, Config: json.RawMessage(`{"notify_mentions":["@pub-lead"]}`)},
	}
	if err := f.store.UpdateInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}
	reg := domain.NewForgeRegistry()
	reg.Register(f.feed)
	reg.Register(f.gh)
	f.svc.WithChat(f.chat).WithForges(reg)
	if err := f.svc.PollGitHubEvents(ctx)["ins_wk"]; err != nil {
		t.Fatalf("first sync: %v", err)
	}
	return f
}

func (f *eventsFixture) poll(t *testing.T) {
	t.Helper()
	if err := f.svc.PollGitHubEvents(context.Background())["ins_wk"]; err != nil {
		t.Fatalf("poll: %v", err)
	}
}

func (f *eventsFixture) setFields(t *testing.T, fields string) {
	t.Helper()
	it := f.item(t, "wi_wk")
	it.Fields = json.RawMessage(fields)
	if err := f.store.UpdateWorkItem(context.Background(), it); err != nil {
		t.Fatal(err)
	}
}

func (f *eventsFixture) item(t *testing.T, id string) *domain.WorkItem {
	t.Helper()
	it, err := f.store.GetWorkItem(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return it
}

func (f *eventsFixture) audits(t *testing.T, typ domain.AuditEventType) []map[string]any {
	t.Helper()
	evs, err := f.store.ListAuditEventsFiltered(context.Background(), domain.AuditFilter{WorkflowID: "ins_wk", EventType: string(typ)})
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, e := range evs {
		var m map[string]any
		_ = json.Unmarshal(e.Payload, &m)
		out = append(out, m)
	}
	return out
}

func TestGitHubEvents_Routing(t *testing.T) {
	const prOpen = `{"github_pr_number":7,"github_pr_state":"open","github_pr_head_sha":"` + headSHA + `","upstream_branch":"feat/x"}`
	const prMerged = `{"github_pr_number":7,"github_pr_state":"closed","github_pr_merged":true,"github_pr_head_sha":"` + headSHA + `","github_pr_merge_sha":"` + mergeSHA + `","upstream_branch":"feat/x"}`
	ci := func(result, sha, branch string) domain.UpstreamEvent {
		return domain.UpstreamEvent{Type: "ci", Action: "completed", Result: result, CommitSHA: sha, Branch: branch, RunAttempt: 1}
	}
	fork := func(e domain.UpstreamEvent) domain.UpstreamEvent { e.HeadRepo = "eve/pub"; return e }
	cases := []struct {
		name   string
		fields string
		ev     domain.UpstreamEvent
		want   string // substring of the one message; empty = record only
		wake   bool
	}{
		{"ci failed on trunk", `{}`, ci("failure", "c1", "master"), "CI failed", true},
		{"ci timed out on trunk", `{}`, ci("timed_out", "c1", "master"), "CI failed", true},
		{"ci failed on tracked pr", prOpen, ci("failure", headSHA, "feat/x"), "wi_wk", true},
		{"ci failed on newer commit of tracked branch", prOpen, ci("failure", "c2", "feat/x"), "wi_wk", true},
		{"ci failed on merge commit", prMerged, ci("failure", mergeSHA, "master"), "wi_wk", true},
		{"ci failed on a fork's master", `{}`, fork(ci("failure", "c1", "master")), "", false},
		{"ci failed on a fork's branch named like ours", prOpen, fork(ci("failure", "c2", "feat/x")), "", false},
		{"ci failed on tracked fork pr", prOpen, fork(ci("failure", headSHA, "master")), "`eve/pub:master`", true},
		{"ci failed elsewhere", prOpen, ci("failure", "c3", "other"), "", false},
		{"ci failed on branch of merged pr", prMerged, ci("failure", "c4", "feat/x"), "", false},
		{"ci passed on awaited pr", prOpen, ci("success", headSHA, "feat/x"), "CI passed", true},
		{"ci passed on awaited trunk", prMerged, ci("success", mergeSHA, "master"), "CI passed", true},
		{"ci passed on head of merged pr", prMerged, ci("success", headSHA, "feat/x"), "", false},
		{"ci passed on trunk, nobody waiting", `{}`, ci("success", "c5", "master"), "", false},
		{"ci started", `{}`, domain.UpstreamEvent{Type: "workflow_run", Action: "started", CommitSHA: "c", Branch: "master"}, "", false},
		{"single workflow failed", `{}`, domain.UpstreamEvent{Type: "workflow_run", Action: "completed", Result: "failure", CommitSHA: "c", Branch: "master"}, "", false},
		{"team issue", `{}`, domain.UpstreamEvent{Type: "issue", Action: "opened", Number: 3, AuthorAssociation: "MEMBER", Actor: "kaz", Title: "Broken"}, "`Broken`", true},
		{"outside issue", `{}`, domain.UpstreamEvent{Type: "issue", Action: "opened", Number: 3, AuthorAssociation: "NONE", Actor: "eve", Title: "SECRET"}, "`eve`", true},
		{"issue without association", `{}`, domain.UpstreamEvent{Type: "issue", Action: "opened", Number: 3, Actor: "eve", Title: "SECRET"}, "outside the team", true},
		{"issue closed", `{}`, domain.UpstreamEvent{Type: "issue", Action: "closed", Number: 3, AuthorAssociation: "MEMBER"}, "", false},
		{"outside pr", `{}`, domain.UpstreamEvent{Type: "pull_request", Action: "opened", Number: 8, AuthorAssociation: "CONTRIBUTOR", Actor: "eve", Title: "SECRET wi_wk"}, "outside the team", true},
		{"outside pr adopt hint", `{}`, domain.UpstreamEvent{Type: "pull_request", Action: "opened", Number: 8, AuthorAssociation: "NONE", Actor: "dependabot[bot]"}, "Adopt: `flow items adopt-pr ins_wk 8`", true},
		{"team pr", `{}`, domain.UpstreamEvent{Type: "pull_request", Action: "opened", Number: 8, AuthorAssociation: "OWNER"}, "", false},
		{"pr updated", `{}`, domain.UpstreamEvent{Type: "pull_request", Action: "updated", Number: 8, AuthorAssociation: "NONE"}, "", false},
		{"pr merged", `{}`, domain.UpstreamEvent{Type: "pull_request", Action: "merged", Number: 8, AuthorAssociation: "OWNER", Title: "Add"}, "merged: `Add`", false},
		{"pr closed", `{}`, domain.UpstreamEvent{Type: "pull_request", Action: "closed", Number: 8, AuthorAssociation: "NONE", Title: "SECRET"}, "closed.", false},
		{"changes requested", `{}`, domain.UpstreamEvent{Type: "review", Action: "submitted", Result: "changes_requested", Number: 8, AuthorAssociation: "COLLABORATOR", Actor: "kaz"}, "Changes requested", true},
		{"changes requested by outsider", `{}`, domain.UpstreamEvent{Type: "review", Action: "submitted", Result: "changes_requested", Number: 8, AuthorAssociation: "NONE"}, "", false},
		{"approved", `{}`, domain.UpstreamEvent{Type: "review", Action: "submitted", Result: "approved", Number: 8, AuthorAssociation: "MEMBER"}, "", false},
		{"release failed", `{}`, domain.UpstreamEvent{Type: "release", Action: "failed", Tag: "v1.2.0", Title: "Release", CommitSHA: headSHA}, "❌ Release `v1.2.0` of [org/pub](https://github.com/org/pub/releases) failed.", true},
		{"release failed without a tag", `{}`, domain.UpstreamEvent{Type: "release", Action: "failed", Title: "Release", CommitSHA: "c565dfd0123456789", URL: "https://github.com/org/pub/actions/runs/1"}, "❌ `Release` failed on `c565dfd` in [org/pub](https://github.com/org/pub/actions/runs/1), before it created a tag.", true},
		{"release failed without a tag or commit", `{}`, domain.UpstreamEvent{Type: "release", Action: "failed", Title: "Release"}, "❌ `Release` failed in [org/pub](https://github.com/org/pub/releases), before it created a tag.", true},
		{"release failed without a tag or workflow name", `{}`, domain.UpstreamEvent{Type: "release", Action: "failed", CommitSHA: "c565dfd0123456789"}, "❌ A release workflow failed on `c565dfd` in [org/pub](https://github.com/org/pub/releases), before it created a tag.", true},
		{"release failed without any details", `{}`, domain.UpstreamEvent{Type: "release", Action: "failed"}, "❌ A release workflow failed in [org/pub](https://github.com/org/pub/releases), before it created a tag.", true},
		{"release ready", `{}`, domain.UpstreamEvent{Type: "release", Action: "ready", Tag: "v1.2.0"}, "`v1.2.0` of [org/pub](https://github.com/org/pub/releases) is ready: its release workflow finished.", true},
		{"release published", `{}`, domain.UpstreamEvent{Type: "release", Action: "published", Tag: "v1.2.0"}, "", false},
		{"unknown type", `{}`, domain.UpstreamEvent{Type: "push", Action: "pushed"}, "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newEventsFixture(t, eventsGitHubConfig, c.fields)
			f.feed.add(c.ev)
			f.poll(t)
			if got := f.audits(t, domain.AuditEventGitHubEventHandled); len(got) != 1 {
				t.Fatalf("recorded %d events, want 1", len(got))
			}
			if c.want == "" {
				if len(f.chat.notices) != 0 {
					t.Fatalf("posted %+v, want record only", f.chat.notices)
				}
				return
			}
			if len(f.chat.notices) != 1 {
				t.Fatalf("posted %d messages, want 1", len(f.chat.notices))
			}
			n := f.chat.notices[0]
			if n.Channel != "pub" || !strings.Contains(n.Content, c.want) || strings.Contains(n.Content, "SECRET") || strings.Contains(n.Content, "\n") {
				t.Fatalf("notice = %+v, want %q", n, c.want)
			}
			wantMentions := []string{}
			if c.wake {
				wantMentions = []string{"pub-lead"}
			}
			if n.Mentions == nil || !slices.Equal(n.Mentions, wantMentions) || strings.HasPrefix(n.Content, "@pub-lead ") != c.wake {
				t.Fatalf("mentions = %#v in %q, want %v", n.Mentions, n.Content, wantMentions)
			}
		})
	}
}

func TestGitHubEvents_OffByDefault(t *testing.T) {
	f := newEventsFixture(t, `{"repo":"org/pub"}`, `{}`)
	if f.feed.calls != 0 {
		t.Fatalf("feed read %d times without opt-in", f.feed.calls)
	}
}

func TestGitHubEvents_FirstSyncAndBackfillAreSilent(t *testing.T) {
	ctx := context.Background()
	f := newEventsFixture(t, `{"repo":"org/pub"}`, `{}`)
	issue := domain.UpstreamEvent{Type: "issue", Action: "opened", AuthorAssociation: "OWNER", Title: "old"}
	for i := range 250 { // several pages
		issue.Number = int64(i + 1)
		f.feed.add(issue)
	}
	inst, _ := f.store.GetInstance(ctx, "ins_wk")
	inst.IntegrationConfigs[1].Config = json.RawMessage(eventsGitHubConfig)
	if err := f.store.UpdateInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}
	f.poll(t)
	issue.Number, issue.Backfill = 900, true
	f.feed.add(issue)
	f.poll(t)

	items, _ := f.store.ListWorkItems(ctx, "ins_wk", "", "", "")
	if len(f.chat.notices) != 0 || len(items) != 1 {
		t.Fatalf("notices=%d items=%d, want nothing posted or created", len(f.chat.notices), len(items))
	}
	if got := len(f.audits(t, domain.AuditEventGitHubEventHandled)); got != 251 {
		t.Fatalf("recorded %d, want 251", got)
	}

	// A feed reset replays everything; history stays silent, new events post.
	issue.Number, issue.Backfill, issue.Title = 901, false, "new"
	f.feed.add(issue)
	cur, _ := f.store.GetGitHubEventCursor(ctx, "ins_wk", "pub")
	cur.After = 5000
	_ = f.store.PutGitHubEventCursor(ctx, cur)
	latest := int64(252)
	f.feed.latest = &latest
	f.poll(t)
	if len(f.chat.notices) != 1 || !strings.Contains(f.chat.notices[0].Content, "new") {
		t.Fatalf("after reset: %+v", f.chat.notices)
	}
	if len(f.audits(t, domain.AuditEventGitHubFeedReset)) != 1 {
		t.Fatal("feed reset not audited")
	}
}

func TestGitHubEvents_NewFeedIDRestartsFromZero(t *testing.T) {
	f := newEventsFixture(t, eventsGitHubConfig, `{}`)
	f.feed.id = "feed-1"
	f.poll(t) // stored although there are no events
	f.feed.id = "feed-2"
	for _, tag := range []string{"v1", "v2", "v3"} {
		f.feed.add(domain.UpstreamEvent{Type: "release", Action: "ready", Tag: tag})
	}
	cur, _ := f.store.GetGitHubEventCursor(context.Background(), "ins_wk", "pub")
	if cur.FeedID != "feed-1" {
		t.Fatalf("cursor = %+v", cur)
	}
	// The new feed has already passed the saved position.
	cur.After = 2
	_ = f.store.PutGitHubEventCursor(context.Background(), cur)
	f.poll(t)
	f.poll(t)
	if len(f.chat.notices) != 3 || len(f.audits(t, domain.AuditEventGitHubFeedReset)) != 1 {
		t.Fatalf("notices = %v", f.chat.all())
	}
}

func TestGitHubEvents_RetryWithoutLossOrDuplicates(t *testing.T) {
	ctx := context.Background()
	f := newEventsFixture(t, eventsGitHubConfig, `{}`)
	for i := range 3 {
		f.feed.add(domain.UpstreamEvent{Type: "issue", Action: "opened", Number: int64(i + 1), AuthorAssociation: "MEMBER", Title: fmt.Sprint("issue ", i+1)})
	}
	// The chat service goes down at the second event.
	f.chat.postErr = func(n domain.ChatNotice) error {
		if strings.Contains(n.Content, "issue 2") {
			return errors.New("503")
		}
		return nil
	}
	if err := f.svc.PollGitHubEvents(ctx)["ins_wk"]; err == nil {
		t.Fatal("poll should report the failure")
	}
	if cur, _ := f.store.GetGitHubEventCursor(ctx, "ins_wk", "pub"); cur.After != 1 {
		t.Fatalf("cursor = %d, want 1", cur.After)
	}
	f.chat.postErr = nil
	// Simulate a crash after event 1 was posted but before the cursor moved.
	cur, _ := f.store.GetGitHubEventCursor(ctx, "ins_wk", "pub")
	cur.After = 0
	_ = f.store.PutGitHubEventCursor(ctx, cur)
	f.poll(t)
	f.poll(t)
	if len(f.chat.notices) != 3 {
		t.Fatalf("posted %v, want each issue once", f.chat.all())
	}
	if items, _ := f.store.ListWorkItems(ctx, "ins_wk", "", "", ""); len(items) != 4 {
		t.Fatalf("items = %d, want wi_wk and one per issue", len(items))
	}
}

func TestGitHubEvents_RejectedNoticeDoesNotBlockFeed(t *testing.T) {
	f := newEventsFixture(t, eventsGitHubConfig, `{}`)
	f.chat.postErr = func(n domain.ChatNotice) error {
		if strings.Contains(n.Content, "v1") {
			return fmt.Errorf("%w: no such channel", domain.ErrNotFound)
		}
		return nil
	}
	f.feed.add(domain.UpstreamEvent{Type: "release", Action: "ready", Tag: "v1"})
	f.feed.add(domain.UpstreamEvent{Type: "release", Action: "ready", Tag: "v2"})
	f.poll(t)
	if len(f.chat.notices) != 1 || !strings.Contains(f.chat.notices[0].Content, "v2") {
		t.Fatalf("notices = %v", f.chat.all())
	}
	if d := fmt.Sprint(f.audits(t, domain.AuditEventGitHubEventHandled)[0]["deliveries"]); !strings.Contains(d, "no such channel") {
		t.Fatalf("rejection not audited: %s", d)
	}
}

func TestGitHubEvents_LostEventsAreReported(t *testing.T) {
	f := newEventsFixture(t, eventsGitHubConfig, `{}`)
	f.feed.add(domain.UpstreamEvent{Type: "release", Action: "ready", Tag: "v1"})
	f.poll(t)
	f.feed.events[0].Seq = 9
	f.feed.add(domain.UpstreamEvent{Type: "release", Action: "ready", Tag: "v10"})
	f.feed.events, f.feed.oldest = f.feed.events[1:], 10
	f.poll(t)
	f.poll(t)
	lost := f.audits(t, domain.AuditEventGitHubEventsLost)
	if len(lost) != 1 || lost[0]["from_seq"] != float64(2) || lost[0]["to_seq"] != float64(9) {
		t.Fatalf("lost = %v", lost)
	}
	if len(f.chat.notices) != 2 {
		t.Fatalf("notices = %v", f.chat.all())
	}
}

func TestGitHubEvents_CIOncePerCommitUnlessResultChanges(t *testing.T) {
	f := newEventsFixture(t, eventsGitHubConfig, `{}`)
	run := func(name, result string, id, attempt int64) {
		f.feed.add(domain.UpstreamEvent{Type: "workflow_run", Action: "completed", Title: name, Result: result, CommitSHA: "c1", Branch: "master", RunID: id, RunAttempt: attempt})
	}
	ci := func(result string, attempt int64) {
		f.feed.add(domain.UpstreamEvent{Type: "ci", Action: "completed", Result: result, CommitSHA: "c1", Branch: "master", RunAttempt: attempt})
	}
	run("Lint", "success", 1, 1)
	run("Build", "failure", 2, 1)
	run("E2E", "timed_out", 3, 1)
	ci("failure", 1)
	ci("failure", 1) // a repeat of the same result
	f.poll(t)
	if len(f.chat.notices) != 1 || !strings.Contains(f.chat.notices[0].Content, "Failed: `Build`, `E2E`.") {
		t.Fatalf("notices = %v", f.chat.all())
	}
	run("Build", "success", 2, 2)
	ci("failure", 2)
	f.poll(t)
	if len(f.chat.notices) != 2 || !strings.Contains(f.chat.notices[1].Content, "Failed: `E2E`.") {
		t.Fatalf("notices = %v", f.chat.all())
	}
	if want := "github:ci:org/pub::master:c1:1:failure:pub"; f.chat.notices[0].IdempotencyKey != want {
		t.Fatalf("key = %q, want %q", f.chat.notices[0].IdempotencyKey, want)
	}
	// Results without an attempt number stay distinguishable.
	ci("failure", 0)
	ci("failure", 0)
	f.poll(t)
	if len(f.chat.notices) != 4 {
		t.Fatalf("notices = %v", f.chat.all())
	}
}

// Combine can record a run long after it ended without marking it as backfill.
func TestGitHubEvents_StaleRunsAreSilent(t *testing.T) {
	recorded := time.Date(2026, 12, 15, 12, 0, 1, 0, time.UTC) // of the first event; see fakeFeed.add
	old := recorded.Add(-75 * 24 * time.Hour)
	ci := domain.UpstreamEvent{Type: "ci", Action: "completed", Result: "failure", CommitSHA: "c1", Branch: "master"}
	release := domain.UpstreamEvent{Type: "release", Action: "failed", Tag: "v1", CommitSHA: "c1"}
	issue := domain.UpstreamEvent{Type: "issue", Action: "opened", Number: 3, AuthorAssociation: "MEMBER", Title: "Broken"}
	cases := []struct {
		name     string
		ev       domain.UpstreamEvent
		occurred time.Time
		baseline time.Time
		silent   bool
	}{
		{"months-old ci", ci, old, time.Time{}, true},
		{"months-old release", release, old, time.Time{}, true},
		{"ci from before the baseline", ci, recorded.Add(-2 * time.Hour), recorded.Add(-time.Hour), true},
		{"ci recorded late, after the baseline", ci, recorded.Add(-2 * time.Hour), recorded.Add(-3 * time.Hour), false},
		{"live ci", ci, recorded.Add(-time.Second), recorded.Add(-time.Hour), false},
		{"ci without a time", ci, time.Time{}, recorded.Add(-time.Hour), false},
		{"months-old issue", issue, old, recorded.Add(-time.Hour), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			f := newEventsFixture(t, eventsGitHubConfig, `{}`)
			cur, err := f.store.GetGitHubEventCursor(ctx, "ins_wk", "pub")
			if err != nil {
				t.Fatal(err)
			}
			cur.BaselineAt = c.baseline
			if err := f.store.PutGitHubEventCursor(ctx, cur); err != nil {
				t.Fatal(err)
			}
			c.ev.OccurredAt = c.occurred
			f.feed.add(c.ev)
			f.poll(t)
			want := 1
			if c.silent {
				want = 0
			}
			if got := f.chat.all(); len(got) != want {
				t.Fatalf("posted %q, want %d notices", got, want)
			}
			a := f.audits(t, domain.AuditEventGitHubEventHandled)
			if len(a) != 1 || (a[0]["silent"] == true) != c.silent {
				t.Fatalf("audit = %v, want one record with silent=%v", a, c.silent)
			}
		})
	}
}

// A failure on the trunk is news only while its commit is the newest.
func TestGitHubEvents_SupersededTrunkFailureIsNotPosted(t *testing.T) {
	const onMerge = `{"github_pr_merged":true,"github_pr_merge_sha":"c1"}`
	run := func(sha, branch string, id int64) domain.UpstreamEvent {
		return domain.UpstreamEvent{Type: "workflow_run", Action: "completed", Result: "failure", CommitSHA: sha, Branch: branch, RunID: id, RunAttempt: 1}
	}
	cases := []struct {
		name   string
		fields string
		runs   []domain.UpstreamEvent
		trunk  []string // in Combine
		posted bool
	}{
		{"newer commit has a run", `{}`, []domain.UpstreamEvent{run("c1", "master", 1), run("c2", "master", 2)}, nil, false},
		{"trunk moved on", `{}`, nil, []string{"c1", "c2"}, false},
		{"trunk moved on, item merged as the old commit", onMerge, nil, []string{"c1", "c2"}, false},
		{"current head", `{}`, []domain.UpstreamEvent{run("c0", "master", 1), run("c1", "master", 2)}, []string{"c0", "c1"}, true},
		{"newer run on another branch", `{}`, []domain.UpstreamEvent{run("c1", "master", 1), run("c2", "feat/x", 2)}, []string{"c1"}, true},
		{"Combine has not synced the commit yet", `{}`, nil, []string{"c0"}, true},
		{"Combine cannot be read", `{}`, nil, nil, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newEventsFixture(t, eventsGitHubConfig, c.fields)
			f.feed.trunk = c.trunk
			for _, e := range c.runs {
				f.feed.add(e)
			}
			f.feed.add(domain.UpstreamEvent{Type: "ci", Action: "completed", Result: "failure", CommitSHA: "c1", Branch: "master", RunAttempt: 1})
			f.poll(t)
			if got := f.chat.all(); (len(got) == 1) != c.posted || len(got) > 1 {
				t.Fatalf("posted %q, want posted=%v", got, c.posted)
			}
			if n := len(f.audits(t, domain.AuditEventGitHubEventHandled)); n != len(c.runs)+1 {
				t.Fatalf("recorded %d events, want %d", n, len(c.runs)+1)
			}
		})
	}
}

// A failed release run on the trunk produces release/failed and a failed ci
// event for the same commit, in either order.
func TestGitHubEvents_FailedReleaseIsPostedOnce(t *testing.T) {
	run := func(name string, id, attempt int64) domain.UpstreamEvent {
		return domain.UpstreamEvent{Type: "workflow_run", Action: "completed", Title: name, Result: "failure", CommitSHA: "c1", Branch: "master", RunID: id, RunAttempt: attempt}
	}
	release := func(attempt int64) domain.UpstreamEvent {
		return domain.UpstreamEvent{Type: "release", Action: "failed", Title: "Release", CommitSHA: "c1", RunID: 1, RunAttempt: attempt}
	}
	ci := func(title string) domain.UpstreamEvent {
		return domain.UpstreamEvent{Type: "ci", Action: "completed", Result: "failure", Title: title, CommitSHA: "c1", Branch: "master"}
	}
	with := func(e domain.UpstreamEvent, f func(*domain.UpstreamEvent)) domain.UpstreamEvent { f(&e); return e }
	const releaseMsg, ciMsg = "before it created a tag", "CI failed"
	cases := []struct {
		name   string
		events []domain.UpstreamEvent
		want   []string
	}{
		{"release first", []domain.UpstreamEvent{run("Release", 1, 1), release(1), ci("Release")}, []string{releaseMsg}},
		{"ci first", []domain.UpstreamEvent{run("Release", 1, 1), ci("Release"), release(1)}, []string{ciMsg}},
		{"release first, tagged", []domain.UpstreamEvent{with(release(1), func(e *domain.UpstreamEvent) { e.Tag = "v1" }), ci("Release")}, []string{"Release `v1` of"}},
		{"release first, ci without names", []domain.UpstreamEvent{run("Release", 1, 1), release(1), ci("")}, []string{releaseMsg}},
		{"ci without names first", []domain.UpstreamEvent{run("Release", 1, 1), ci(""), release(1)}, []string{ciMsg}},
		{"release first, another workflow failed", []domain.UpstreamEvent{run("Release", 1, 1), release(1), run("Build", 2, 1), ci("Release, Build")}, []string{releaseMsg, "Failed: `Build`, `Release`."}},
		{"ci first, another workflow failed", []domain.UpstreamEvent{run("Release", 1, 1), run("Build", 2, 1), ci("Release, Build"), release(1)}, []string{"Failed: `Build`, `Release`.", releaseMsg}},
		{"another workflow only in the records", []domain.UpstreamEvent{run("Release", 1, 1), release(1), run("Build", 2, 1), ci("")}, []string{releaseMsg, ciMsg}},
		{"another workflow only in the title", []domain.UpstreamEvent{release(1), ci("Release, Build")}, []string{releaseMsg, ciMsg}},
		{"another commit", []domain.UpstreamEvent{with(release(1), func(e *domain.UpstreamEvent) { e.CommitSHA = "c0" }), ci("Release")}, []string{releaseMsg, ciMsg}},
		{"no commit", []domain.UpstreamEvent{ci("Release"), with(release(1), func(e *domain.UpstreamEvent) { e.CommitSHA = "" })}, []string{ciMsg, releaseMsg}},
		{"first was never posted", []domain.UpstreamEvent{with(release(1), func(e *domain.UpstreamEvent) { e.Backfill = true }), ci("Release")}, []string{ciMsg}},
		{"failed re-run after ci", []domain.UpstreamEvent{run("Release", 1, 1), ci("Release"), release(1), run("Release", 1, 2), release(2)}, []string{ciMsg, releaseMsg}},
		{"failed re-run after release", []domain.UpstreamEvent{run("Release", 1, 1), release(1), ci("Release"), run("Release", 1, 2), release(2)}, []string{releaseMsg, releaseMsg}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newEventsFixture(t, eventsGitHubConfig, `{}`)
			for _, e := range c.events {
				f.feed.add(e)
			}
			f.poll(t)
			got := f.chat.all()
			if len(got) != len(c.want) {
				t.Fatalf("posted %q, want %q", got, c.want)
			}
			for i, w := range c.want {
				if !strings.Contains(got[i], w) {
					t.Errorf("message %d = %q, want %q", i, got[i], w)
				}
			}
			if n := len(f.audits(t, domain.AuditEventGitHubEventHandled)); n != len(c.events) {
				t.Errorf("recorded %d events, want %d", n, len(c.events))
			}
		})
	}
}

// Only channels that got the first notice skip the second one.
func TestGitHubEvents_FailedReleaseReachesEveryChannel(t *testing.T) {
	release := domain.UpstreamEvent{Type: "release", Action: "failed", Title: "Release", CommitSHA: mergeSHA, RunID: 1, RunAttempt: 1}
	ci := domain.UpstreamEvent{Type: "ci", Action: "completed", Result: "failure", Title: "Release", CommitSHA: mergeSHA, Branch: "master"}

	f := newEventsFixture(t, eventsGitHubConfig, `{"github_pr_merged":true,"github_pr_merge_sha":"`+mergeSHA+`","notify_channel":"mine"}`)
	f.feed.add(release)
	f.feed.add(ci)
	f.poll(t)
	if n := f.chat.notices; len(n) != 2 || n[0].Channel != "pub" || n[1].Channel != "mine" {
		t.Fatalf("notices = %+v, want the release in pub and ci only in mine", n)
	}

	f = newEventsFixture(t, eventsGitHubConfig, `{}`)
	f.chat.postErr = func(n domain.ChatNotice) error {
		if strings.Contains(n.Content, "before it created a tag") {
			return fmt.Errorf("%w: rejected", domain.ErrValidation)
		}
		return nil
	}
	f.feed.add(release)
	f.feed.add(ci)
	f.poll(t)
	if len(f.chat.notices) != 1 || !strings.Contains(f.chat.notices[0].Content, "CI failed") {
		t.Fatalf("notices = %v, want ci because the release notice was rejected", f.chat.all())
	}
}

// A commit published straight to the trunk can fail on its PR branch and again
// on the trunk: the second notice must not look like a repeat of the first.
func TestGitHubEvents_CIKeyDiffersPerBranch(t *testing.T) {
	f := newEventsFixture(t, eventsGitHubConfig, `{"github_pr_head_sha":"c1","github_pr_number":7}`)
	for _, branch := range []string{"feat/x", "master"} {
		f.feed.add(domain.UpstreamEvent{Type: "ci", Action: "completed", Result: "failure", CommitSHA: "c1", Branch: branch, HeadRepo: "Org/Pub", RunAttempt: 1})
	}
	f.poll(t)
	if len(f.chat.notices) != 2 {
		t.Fatalf("got %d notices, want 2", len(f.chat.notices))
	}
	if a, b := f.chat.notices[0].IdempotencyKey, f.chat.notices[1].IdempotencyKey; a == b {
		t.Fatalf("both branches share the idempotency key %q", a)
	}
}

func TestGitHubEvents_PullRequestState(t *testing.T) {
	ctx := context.Background()
	f := newEventsFixture(t, eventsGitHubConfig, `{}`)
	it := f.item(t, "wi_wk")
	it.CurrentStepID = "stp_df_github_pr_open"
	if err := f.store.UpdateWorkItem(ctx, it); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpsertExternalLink(ctx, &domain.ExternalLink{WorkItemID: "wi_wk", ServiceType: "pull_request", Adapter: "github", ExternalID: "org/pub#7"}); err != nil {
		t.Fatal(err)
	}
	pr := func(action, sha string) {
		f.feed.add(domain.UpstreamEvent{Type: "pull_request", Action: action, Number: 7, CommitSHA: sha, AuthorAssociation: "OWNER"})
	}
	pr("updated", headSHA)
	f.poll(t)
	if got := stringField(f.item(t, "wi_wk").Fields, "github_pr_head_sha"); got != headSHA {
		t.Fatalf("head sha = %q", got)
	}
	pr("merged", mergeSHA)
	pr("updated", "late")
	f.poll(t)
	it = f.item(t, "wi_wk")
	if it.CurrentStepID != "stp_df_done" || !boolField(it.Fields, "github_pr_merged") {
		t.Fatalf("item = %s %s", it.CurrentStepID, it.Fields)
	}
	if h, m := stringField(it.Fields, "github_pr_head_sha"), stringField(it.Fields, "github_pr_merge_sha"); h != headSHA || m != mergeSHA {
		t.Fatalf("head = %q, merge = %q", h, m)
	}
	if len(f.chat.notices) != 1 || len(f.chat.notices[0].Mentions) != 0 {
		t.Fatalf("notices = %+v", f.chat.notices)
	}

	// An outsider cannot bind a PR to a work item by naming it.
	if err := f.store.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi_abcd1234", InstanceID: "ins_wk", Title: "t", CurrentStepID: "stp_df_triage"}); err != nil {
		t.Fatal(err)
	}
	ev := domain.UpstreamEvent{Type: "pull_request", Action: "opened", Number: 8, Title: "fix wi_abcd1234", AuthorAssociation: "NONE"}
	f.feed.add(ev)
	f.poll(t)
	if n := int64Field(f.item(t, "wi_abcd1234").Fields, "github_pr_number"); n != 0 {
		t.Fatalf("outsider PR bound to the item: %d", n)
	}
	ev.Number, ev.AuthorAssociation = 9, "MEMBER"
	f.feed.add(ev)
	f.poll(t)
	if n := int64Field(f.item(t, "wi_abcd1234").Fields, "github_pr_number"); n != 9 {
		t.Fatalf("team PR not bound: %d", n)
	}
}

// TestUnapprovedMergeWarnsOnce reports one merge through the event feed, a sync
// and a webhook snapshot, in both orders.
func TestUnapprovedMergeWarnsOnce(t *testing.T) {
	ctx := context.Background()
	cases := map[string]struct {
		approved, live, seen string // live "" means GitHub cannot be read
		fields               string
		warn                 bool
	}{
		"unapproved head":                  {approved: sha1Approved, live: sha2Pushed, seen: sha1Approved, warn: true},
		"approved head":                    {approved: sha1Approved, live: sha1Approved, seen: sha2Pushed},
		"github down, last head differs":   {approved: sha1Approved, seen: sha2Pushed, warn: true},
		"github down, last head approved":  {approved: sha1Approved, seen: sha1Approved},
		"nothing approved":                 {live: sha2Pushed, seen: sha2Pushed},
		"merge already recorded (by Flow)": {approved: sha1Approved, live: sha2Pushed, seen: sha1Approved, fields: `,"github_pr_merged":true`},
	}
	for name, tc := range cases {
		for _, feedFirst := range []bool{true, false} {
			if !feedFirst && tc.live == "" {
				continue // a sync cannot succeed
			}
			t.Run(fmt.Sprintf("%s/feed first %v", name, feedFirst), func(t *testing.T) {
				f := newEventsFixture(t, eventsGitHubConfig, `{}`)
				f.setFields(t, fmt.Sprintf(`{"github_pr_number":7,"github_pr_head_sha":%q%s}`, tc.seen, tc.fields))
				it := f.item(t, "wi_wk")
				it.CurrentStepID = "stp_df_github_pr_open"
				if err := f.store.UpdateWorkItem(ctx, it); err != nil {
					t.Fatal(err)
				}
				if _, err := f.store.PatchWorkItem(ctx, "wi_wk", &domain.WorkItemPatch{ApprovedCommit: &tc.approved}); err != nil {
					t.Fatal(err)
				}
				if err := f.store.UpsertExternalLink(ctx, &domain.ExternalLink{WorkItemID: "wi_wk", ServiceType: "pull_request", Adapter: "github", ExternalID: "org/pub#7"}); err != nil {
					t.Fatal(err)
				}
				if tc.live != "" {
					f.gh.pr = &domain.ForgePullRequest{Number: 7, State: "closed", Merged: true, HeadSHA: tc.live, MergeSHA: mergeSHA}
				}
				feed := func() {
					f.feed.add(domain.UpstreamEvent{Type: "pull_request", Action: "merged", Number: 7, CommitSHA: mergeSHA, AuthorAssociation: "OWNER"})
					f.poll(t)
				}
				if feedFirst {
					feed()
				}
				if f.gh.pr != nil {
					if _, _, err := f.svc.SyncGitHubPullRequest(ctx, "wi_wk", "system:github-sync"); err != nil {
						t.Fatal(err)
					}
					if _, _, err := f.svc.HandleGitHubPRState(ctx, "wi_wk", f.gh.pr, "system:github-webhook"); err != nil {
						t.Fatal(err)
					}
				}
				if !feedFirst {
					feed()
				}

				if got := f.item(t, "wi_wk").CurrentStepID; got != "stp_df_done" {
					t.Errorf("step = %s, want done", got)
				}
				var warnings []domain.ChatNotice
				for _, n := range f.chat.notices {
					if strings.Contains(n.Content, "merged outside Flow") {
						warnings = append(warnings, n)
					}
				}
				audits := f.audits(t, domain.AuditEventForgeUnapprovedMerge)
				if !tc.warn {
					if len(warnings) != 0 || len(audits) != 0 {
						t.Fatalf("unexpected warning: %+v audits=%v", warnings, audits)
					}
					return
				}
				if len(warnings) != 1 || len(audits) != 1 {
					t.Fatalf("warnings = %+v, audits = %v, want one of each", warnings, audits)
				}
				n := warnings[0]
				if len(n.Mentions) != 1 || n.Mentions[0] != "pub-lead" || n.IdempotencyKey == "" ||
					!strings.Contains(n.Content, "`aaaaaaa`") || !strings.Contains(n.Content, "`bbbbbbb`") || !strings.Contains(n.Content, "wi_wk") {
					t.Errorf("warning = %+v", n)
				}
				if audits[0]["approved_commit"] != sha1Approved || audits[0]["merged_commit"] != sha2Pushed {
					t.Errorf("audit = %v", audits[0])
				}
			})
		}
	}
}

func TestGitHubEvents_IssueItem(t *testing.T) {
	ctx := context.Background()
	f := newEventsFixture(t, eventsGitHubConfig, `{}`)
	f.gh.body = "Steps:\n1. run"
	f.feed.add(domain.UpstreamEvent{Type: "issue", Action: "opened", Number: 3, AuthorAssociation: "MEMBER", Actor: "kaz", Title: "Broken", URL: "https://github.com/Org/Pub/issues/3"})
	f.poll(t)
	it, err := f.store.FindWorkItemByExternalLink(ctx, "github", "issue", "org/pub#3")
	if err != nil {
		t.Fatal(err)
	}
	if it.Title != "Broken" || it.CurrentStepID != "stp_df_triage" || !strings.HasSuffix(it.Description, "Steps:\n1. run") || int64Field(it.Fields, "github_issue_number") != 3 {
		t.Fatalf("item = %+v", it)
	}
	if len(f.launcher.spawns) != 0 {
		t.Fatal("an issue must never start a worker")
	}
	if !strings.Contains(f.chat.notices[0].Content, it.ID) {
		t.Fatalf("notice = %q", f.chat.notices[0].Content)
	}

	// Without the body the item is still created.
	f.gh.issueErr = errors.New("403")
	f.feed.add(domain.UpstreamEvent{Type: "issue", Action: "opened", Number: 4, AuthorAssociation: "OWNER", Title: "No body"})
	// Outsiders never get an item.
	f.feed.add(domain.UpstreamEvent{Type: "issue", Action: "opened", Number: 5, AuthorAssociation: "FIRST_TIME_CONTRIBUTOR", Title: "Spam"})
	f.poll(t)
	it, err = f.store.FindWorkItemByExternalLink(ctx, "github", "issue", "org/pub#4")
	if err != nil || it.Description != "GitHub issue: https://github.com/org/pub/issues/4" {
		t.Fatalf("item = %+v, %v", it, err)
	}
	if _, err := f.store.FindWorkItemByExternalLink(ctx, "github", "issue", "org/pub#5"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("outsider issue: err = %v", err)
	}
}

func TestGitHubEvents_UntrustedTextIsInert(t *testing.T) {
	f := newEventsFixture(t, eventsGitHubConfig, `{}`)
	f.feed.add(domain.UpstreamEvent{
		Type: "issue", Action: "opened", Number: 3, AuthorAssociation: "MEMBER", Actor: "kaz`@all",
		Title: "x` @all\n[a](https://evil.example)‮", URL: "https://evil.example/a)[b](c",
	})
	f.poll(t)
	n := f.chat.notices[0]
	if !slices.Equal(n.Mentions, []string{"pub-lead"}) || !strings.Contains(n.Content, "(https://github.com/org/pub/issues/3)") ||
		!strings.Contains(n.Content, "`x' @all [a](https://evil.example)`") || !strings.Contains(n.Content, "`kaz'@all`") {
		t.Fatalf("notice = %+v", n)
	}
}

func TestGitHubEvents_ItemOverridesAndUnresolvedMentions(t *testing.T) {
	f := newEventsFixture(t, eventsGitHubConfig, `{}`)
	f.setFields(t, `{"github_pr_head_sha":"`+headSHA+`","notify_channel":"#mine","notify_mentions":"@ghost"}`)
	f.chat.unknown = []string{"ghost"}
	f.feed.add(domain.UpstreamEvent{Type: "ci", Result: "failure", CommitSHA: headSHA, Branch: "master", RunAttempt: 1})
	f.poll(t)
	// A trunk failure reaches the instance channel and the item's channel.
	if len(f.chat.notices) != 2 || f.chat.notices[0].Channel != "pub" || f.chat.notices[1].Channel != "mine" || !slices.Equal(f.chat.notices[1].Mentions, []string{"ghost"}) {
		t.Fatalf("notices = %+v", f.chat.notices)
	}
	got := f.audits(t, domain.AuditEventChatMentionUnresolved)
	if len(got) != 1 || got[0]["event_id"] != "ev-1" || fmt.Sprint(got[0]["unresolved_mentions"]) != "[ghost]" {
		t.Fatalf("unresolved audit = %v", got)
	}
}

func TestCloseIssue_ClosesEveryLinkedIssue(t *testing.T) {
	ctx := context.Background()
	f := newEventsFixture(t, eventsGitHubConfig, `{"github_issue_number":2,"github_issues":[3,"#4","org/pub#5","Org/Pub#1"]}`)
	if err := f.store.UpsertExternalLink(ctx, &domain.ExternalLink{WorkItemID: "wi_wk", ServiceType: "issue", Adapter: "github", ExternalID: "org/pub#1"}); err != nil {
		t.Fatal(err)
	}
	f.gh.closeErr = map[int64]error{3: errors.New("403 Resource not accessible")}
	inst, _ := f.store.GetInstance(ctx, "ins_wk")
	err := f.svc.fireForgeHook(ctx, inst, domain.IntegrationHook{AdapterType: "github", Action: "close_issue"}, f.item(t, "wi_wk"), hookOverrides{})
	if err == nil || !strings.Contains(err.Error(), "#3") {
		t.Fatalf("err = %v", err)
	}
	if !slices.Equal(f.gh.closed, []int64{1, 2, 4, 5}) {
		t.Fatalf("closed = %v", f.gh.closed)
	}
	if len(f.chat.notices) != 1 || !strings.Contains(f.chat.notices[0].Content, "org/pub#3") || !slices.Equal(f.chat.notices[0].Mentions, []string{"pub-lead"}) {
		t.Fatalf("notices = %+v", f.chat.notices)
	}
}

func TestNotifyMentions(t *testing.T) {
	inst := func(cfg string) *domain.WorkflowInstance {
		return &domain.WorkflowInstance{IntegrationConfigs: []domain.IntegrationConfig{{AdapterType: RuntimeAdapterType, Config: json.RawMessage(cfg)}}}
	}
	cases := []struct {
		name, cfg, item string
		want            []string
	}{
		{"default empty", `{}`, `{}`, nil},
		{"normalized", `{"notify_mentions":[" @a ","a","A","","@","b","@all"]}`, `{}`, []string{"a", "b"}},
		{"single string config", `{"notify_mentions":"@a"}`, `{}`, []string{"a"}},
		{"item array", `{"notify_mentions":["a"]}`, `{"notify_mentions":["@x","y"]}`, []string{"x", "y"}},
		{"item string", `{"notify_mentions":["a"]}`, `{"notify_mentions":"@x"}`, []string{"x"}},
		{"item suppresses", `{"notify_mentions":["a"]}`, `{"notify_mentions":[]}`, nil},
		{"item null", `{"notify_mentions":["a"]}`, `{"notify_mentions":null}`, []string{"a"}},
	}
	for _, c := range cases {
		if got := notifyMentions(inst(c.cfg), &domain.WorkItem{Fields: json.RawMessage(c.item)}); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	// A mistyped value must not disable the rest of the runtime config.
	if cfg, ok := runtimeConfig(inst(`{"notify_mentions":5,"repo":"r"}`)); !ok || cfg.Repo != "r" {
		t.Fatalf("cfg = %+v, %v", cfg, ok)
	}
}

func TestWorkerNotice_PingsConfiguredMentionsOnly(t *testing.T) {
	f := newLivenessFixture(t, `{"notify_channel":"ops","notify_mentions":["@flow-lead"]}`, `{}`)
	it, _ := f.store.GetWorkItem(context.Background(), "wi_wk")
	it.Title = "hi @all"
	inst, _ := f.store.GetInstance(context.Background(), "ins_wk")
	f.svc.postWorkerNotice(context.Background(), inst, "ops", it, "exited", workerLogsHint(it.ID))
	if len(f.chat.notices) != 1 || !slices.Equal(f.chat.notices[0].Mentions, []string{"flow-lead"}) || !strings.HasPrefix(f.chat.notices[0].Content, "@flow-lead ⚠️") {
		t.Fatalf("notices = %+v", f.chat.notices)
	}
}

// The checks behind a CI notice come from Combine, which holds the upstream
// credentials; GitHub is asked only when Combine cannot tell.
func TestGitHubEvents_CIChecksThroughCombine(t *testing.T) {
	denied := fmt.Errorf("%w: Checks: read", domain.ErrPermissionDenied)
	upstream := fmt.Errorf("%w: combine", domain.ErrUpstreamPermission)
	down := errors.New("combine HTTP 502")
	pass := []domain.CICheck{{Name: "build", State: "success"}}
	fail := []domain.CICheck{{Name: "build", State: "failure"}}
	cases := []struct {
		name      string
		result    string
		combine   []domain.CICheck
		combErr   error
		github    []domain.CommitCheck
		githubErr error
		noGitHub  bool
		want      []string
		ghReads   int
	}{
		{name: "github refuses", result: "success", combine: pass, githubErr: upstream, want: []string{"✅ CI passed"}},
		{name: "github refuses, failed check", result: "failure", combine: fail, githubErr: denied, want: []string{"❌ CI did not pass", "`build` (failure)"}},
		{name: "no github adapter", result: "success", combine: pass, noGitHub: true, want: []string{"✅ CI passed"}},
		{name: "combine fails", result: "failure", combErr: down, github: checks("lint", "failure"), want: []string{"❌ CI did not pass", "`lint` (failure)"}, ghReads: 1},
		{name: "both fail", result: "success", combErr: upstream, githubErr: denied, want: []string{"⚠️ CI finished", "Checks: read", "upstream token lacks a permission"}, ghReads: 1},
		{name: "both fail on a failed run", result: "failure", combErr: upstream, githubErr: denied, want: []string{"❌ CI failed", "could not be read"}, ghReads: 1},
		{name: "combine fails without github", result: "success", combErr: upstream, noGitHub: true, want: []string{"⚠️ CI finished", "upstream token lacks a permission"}},
		{name: "no checks on a cancelled run", result: "cancelled", want: []string{"⚠️ CI finished", "no checks are listed"}},
		{name: "no checks on a failed run", result: "failure", noGitHub: true, want: []string{"❌ CI failed", "could not be read"}},
		// Combine lists no commit statuses and no workflow that never ran a job.
		{name: "only github knows what failed", result: "failure", combine: pass, github: checks("build", "success", "Deploy", "startup_failure"), want: []string{"❌ CI did not pass", "`Deploy` (startup failure)"}, ghReads: 1},
		{name: "nobody knows what failed", result: "failure", combine: pass, githubErr: denied, want: []string{"❌ CI failed", "could not be read"}, ghReads: 1},
		{name: "re-run passed since", result: "failure", combine: pass, github: checks("build", "success"), want: []string{"✅ CI passed"}, ghReads: 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newEventsFixture(t, eventsGitHubConfig, awaitedPR)
			logs := &fakeCILogs{fakeFeed: f.feed, checks: c.combine, checksErr: c.combErr}
			reg := domain.NewForgeRegistry()
			reg.Register(logs)
			if !c.noGitHub {
				reg.Register(f.gh)
			}
			f.svc.WithForges(reg)
			f.gh.checks, f.gh.checksErr = c.github, c.githubErr
			f.feed.add(ciEvent(c.result))
			// Within the retry window, so a final error must be seen as one.
			f.feed.events[0].RecordedAt = time.Now()
			f.poll(t)
			got := f.chat.all()
			if len(got) != 1 {
				t.Fatalf("posted %q, want one notice", got)
			}
			for _, w := range c.want {
				if !strings.Contains(got[0], w) {
					t.Errorf("notice = %q, want %q", got[0], w)
				}
			}
			if logs.repo != "pub" || logs.sha != headSHA {
				t.Errorf("combine checks read for %q@%q", logs.repo, logs.sha)
			}
			if f.gh.checkRead != c.ghReads {
				t.Errorf("read github's checks %d times, want %d", f.gh.checkRead, c.ghReads)
			}
		})
	}
}

// While Combine is only down, the event is retried even if GitHub refuses.
func TestGitHubEvents_CIChecksRetriedWhileCombineIsDown(t *testing.T) {
	f := newEventsFixture(t, eventsGitHubConfig, awaitedPR)
	logs := &fakeCILogs{fakeFeed: f.feed, checksErr: errors.New("combine HTTP 502")}
	reg := domain.NewForgeRegistry()
	reg.Register(logs)
	reg.Register(f.gh)
	f.svc.WithForges(reg)
	f.gh.checksErr = domain.ErrPermissionDenied
	f.feed.add(ciEvent("success"))
	f.feed.events[0].RecordedAt = time.Now()
	if err := f.svc.PollGitHubEvents(context.Background())["ins_wk"]; err == nil || len(f.chat.notices) != 0 {
		t.Fatalf("err = %v, posted %q", err, f.chat.all())
	}
	logs.checks, logs.checksErr = []domain.CICheck{{Name: "build", State: "success"}}, nil
	f.poll(t)
	if got := f.chat.all(); len(got) != 1 || !strings.Contains(got[0], "CI passed") {
		t.Fatalf("posted %q", got)
	}
}
