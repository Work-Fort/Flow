// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"syscall"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func (f *reviewFixture) run(t *testing.T) *domain.RuleRun {
	t.Helper()
	runs, err := f.store.ListRuleRuns(context.Background(), "ins_mr", 10)
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs = %+v, %v", runs, err)
	}
	return runs[0]
}

// Failed ready posts are warnings of a run that succeeds; a retry posts only
// what is missing and creates nothing.
func TestMemoryReview_FailedPostsAreWarningsAndRetried(t *testing.T) {
	ctx := context.Background()
	f := newReviewFixture(t)
	f.chat.refuse = func(n domain.ChatNotice) error {
		if strings.Contains(n.Content, "💤") && strings.HasPrefix(n.Content, "@beta-") {
			return fmt.Errorf("sharkfin post notice to dream: %w", &domain.ChatError{Status: 429, Text: "slow down"})
		}
		return nil
	}
	f.reset(napTime, "claude-work")
	run := f.run(t)
	if run.Status != domain.RuleRunSucceeded || run.Attempts != ruleAttempts || len(run.Warnings) != 2 || len(run.ItemIDs) != 8 {
		t.Fatalf("run = %+v", run)
	}
	for _, w := range run.Warnings {
		if !strings.Contains(w, "`HTTP 429: slow down`") {
			t.Errorf("warning = %q", w)
		}
	}
	items := f.items(t)
	missed, told := items["agent beta-dev beta-dev"], items["agent alpha-dev alpha-dev"]
	if reviewField(missed, reviewFieldReadyError) == "" || reviewField(missed, reviewFieldReadyAt) != "" {
		t.Errorf("fields of the missed item = %s", missed.Fields)
	}
	if reviewField(told, reviewFieldReadyError) != "" || reviewField(told, reviewFieldReadyAt) == "" {
		t.Errorf("fields of the posted item = %s", told.Fields)
	}
	evs, _ := f.store.ListAuditEventsFiltered(ctx, domain.AuditFilter{WorkflowID: "ins_mr", EventType: string(domain.AuditEventRuleRunSucceeded)})
	if len(evs) != 1 || !strings.Contains(string(evs[0].Payload), "HTTP 429: slow down") {
		t.Errorf("audit events = %+v", evs)
	}

	f.chat.refuse = nil
	calls := f.chat.calls
	if err := f.svc.RetryRuleRun(ctx, "ins_mr", run.ID, "kaz"); err != nil {
		t.Fatal(err)
	}
	f.svc.WaitRules()
	if n := f.chat.calls - calls; n != 2 {
		t.Errorf("the retry sent %d posts, want 2", n)
	}
	run = f.run(t)
	if run.Status != domain.RuleRunSucceeded || len(run.Warnings) != 0 || run.Retries != 1 || len(f.items(t)) != 8 {
		t.Fatalf("retried run = %+v", run)
	}
	missed = f.items(t)["agent beta-dev beta-dev"]
	if reviewField(missed, reviewFieldReadyError) != "" || reviewField(missed, reviewFieldReadyAt) == "" {
		t.Errorf("fields after the retry = %s", missed.Fields)
	}
	if err := f.svc.RetryRuleRun(ctx, "ins_mr", run.ID, "kaz"); !errors.Is(err, domain.ErrInvalidState) {
		t.Errorf("retry of a run without problems: %v", err)
	}
	if evs, _ = f.store.ListAuditEventsFiltered(ctx, domain.AuditFilter{WorkflowID: "ins_mr", EventType: string(domain.AuditEventRuleRunRetried)}); len(evs) != 1 || evs[0].AgentID != "kaz" {
		t.Errorf("retry audits = %+v", evs)
	}
}

// A run from before Flow saved events, such as one that failed on a post, can
// be retried when its event ID says everything.
func TestMemoryReview_RetryOfOldRun(t *testing.T) {
	ctx := context.Background()
	f := newReviewFixture(t)
	f.dir.err = errors.New("down")
	f.reset(napTime, "claude-work")
	run := f.run(t)
	if run.Status != domain.RuleRunFailed {
		t.Fatalf("run = %+v", run)
	}
	run.State = nil
	if err := f.store.FinishRuleRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	f.dir.err = nil
	if err := f.svc.RetryRuleRun(ctx, "ins_mr", run.ID, "kaz"); err != nil {
		t.Fatal(err)
	}
	f.svc.WaitRules()
	items := f.items(t)
	if run = f.run(t); run.Status != domain.RuleRunSucceeded || len(items) != 8 || f.posted("💤", "beta-dev") != 1 {
		t.Fatalf("run = %+v, %d items", run, len(items))
	}
	if a := reviewField(items["agent beta-dev beta-dev"], reviewFieldAccount); a != "claude-work" {
		t.Errorf("account = %q", a)
	}
	if st := legacyRuleRunState(&domain.RuleRun{Trigger: domain.TriggerItemCreated, EventID: "item.created:wi_1"}); st != nil {
		t.Errorf("item.created state = %+v", st)
	}
}

// A retry goes on after the actions that ran, with the rule as it is now.
func TestRules_RetryGoesOnWithTheRestOfTheRule(t *testing.T) {
	ctx := context.Background()
	f := newRulesFixture(t)
	move := domain.RuleAction{Transition: &domain.RuleTransition{Transition: "start"}}
	post := func(channel string) domain.RuleAction {
		return domain.RuleAction{Post: &domain.RulePost{Channel: channel, Text: "{{source.id}} made {{created.id}}", Mentions: []string{}}}
	}
	rule := func(do ...domain.RuleAction) domain.InstanceRule {
		return domain.InstanceRule{Key: "q", On: domain.TriggerItemCreated, When: `item.id == "wi_1"`, Do: do}
	}
	bad := domain.RuleAction{UpdateFields: &domain.RuleUpdateFields{Item: "nothing", Fields: map[string]string{"a": "b"}}}
	inst := f.addInstance(t, "app", nil)
	set := func(r domain.InstanceRule) {
		t.Helper()
		inst.Rules = []domain.InstanceRule{r}
		if err := f.store.UpdateInstance(ctx, inst); err != nil {
			t.Fatal(err)
		}
	}
	set(rule(move, createIn("", "made", nil), bad))
	f.newItem(t, "ins_app", "wi_1", "")
	run := f.run(t, "ins_app", "q", "item.created:wi_1")
	if run.Status != domain.RuleRunFailed || len(run.State.Done) != 2 || len(run.ItemIDs) != 1 {
		t.Fatalf("run = %+v", run)
	}
	retry := func() error {
		err := f.svc.RetryRuleRun(ctx, "ins_app", run.ID, "kaz")
		f.svc.WaitRules()
		return err
	}
	for name, r := range map[string]domain.InstanceRule{
		"a finished action changed": rule(createIn("", "made", nil), post("ops")),
		"disabled":                  {Key: "q", On: domain.TriggerItemCreated, Disabled: true, Do: []domain.RuleAction{move, createIn("", "made", nil), post("ops")}},
		"another key":               {Key: "z", On: domain.TriggerItemCreated, Do: []domain.RuleAction{post("ops")}},
	} {
		set(r)
		if err := retry(); !errors.Is(err, domain.ErrInvalidState) {
			t.Errorf("%s: %v", name, err)
		}
	}
	set(rule(move, createIn("", "made", nil), post("ops")))
	if err := retry(); err != nil {
		t.Fatal(err)
	}
	run = f.run(t, "ins_app", "q", "item.created:wi_1")
	last := f.chat.notices[len(f.chat.notices)-1]
	if run.Status != domain.RuleRunSucceeded || run.Error != "" || len(f.items(t, "ins_app")) != 2 ||
		last.Channel != "ops" || last.Content != "wi_1 made "+run.ItemIDs[0] {
		t.Fatalf("run = %+v, last notice %+v", run, last)
	}
}

func TestPostReason(t *testing.T) {
	dial := &url.Error{Op: "Post", URL: "https://chat.internal.example/x", Err: fmt.Errorf("dial tcp 10.1.2.3:443: %w", syscall.ECONNREFUSED)}
	for _, tc := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("%w: %w", domain.ErrNotFound, &domain.ChatError{Status: 404, Text: "no channel"}), "`HTTP 404: no channel`"},
		{fmt.Errorf("post: %w", dial), "the chat service could not be reached (connection refused)"},
		{&url.Error{Op: "Post", URL: "https://chat.internal.example/x", Err: context.DeadlineExceeded}, "the chat service did not answer in time"},
		{errors.New("bad key sfk_abcdef123456"), "`bad key [REDACTED:sharkfin_key]`"},
	} {
		if got := postReason(tc.err); got != tc.want {
			t.Errorf("postReason(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}
