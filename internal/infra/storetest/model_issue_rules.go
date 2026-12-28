// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// issueSource is a fake Hive: the issues it lists, or the error it fails with.
type issueSource struct {
	mu     sync.Mutex
	issues []domain.ModelIssue
	err    error
	reads  int
}

func (f *issueSource) ListModelIssues(context.Context) ([]domain.ModelIssue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	if f.err != nil {
		return nil, f.err
	}
	return append([]domain.ModelIssue(nil), f.issues...), nil
}

func (f *issueSource) set(issues []domain.ModelIssue, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.issues, f.err = issues, err
}

func (f *issueSource) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

// issueChat records every notice; unlike Sharkfin it doesn't deduplicate, so
// only Flow's own claims keep a message from being posted twice.
type issueChat struct {
	mu   sync.Mutex
	msgs []domain.ChatNotice
}

func (c *issueChat) PostNotice(_ context.Context, n domain.ChatNotice) (*domain.ChatNoticeResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.msgs = append(c.msgs, n)
	return &domain.ChatNoticeResult{}, nil
}
func (c *issueChat) PostMessage(context.Context, string, string, json.RawMessage) (int64, error) {
	return 0, nil
}
func (c *issueChat) CreateChannel(context.Context, string, bool) error { return nil }
func (c *issueChat) JoinChannel(context.Context, string) error         { return nil }

func (c *issueChat) all() []domain.ChatNotice {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]domain.ChatNotice(nil), c.msgs...)
}

// RunModelIssueRules runs the hive.model_issue rule scenarios against a store:
// an issue posts once, also after a Flow restart and after it left Hive's list
// and returned; a new ID posts again; a Hive that fails posts nothing and
// recovers; without a rule Hive isn't read.
func RunModelIssueRules(t *testing.T, open func(t *testing.T) domain.Store) {
	ctx := context.Background()
	store := open(t)
	tmpl := &domain.WorkflowTemplate{ID: "tpl_mi", Name: "mi", Version: 1,
		Steps: []domain.Step{{ID: "stp_mi", TemplateID: "tpl_mi", Key: "todo", Name: "Todo", Type: domain.StepTypeTask}}}
	if err := store.CreateTemplate(ctx, tmpl); err != nil {
		t.Fatal(err)
	}
	src, chat := &issueSource{}, &issueChat{}
	newSvc := func() *workflow.Service {
		return workflow.New(store, nil, evaluators.New()).WithChat(chat).WithModelIssues(src)
	}
	svc := newSvc()
	poll := func(s *workflow.Service) {
		t.Helper()
		s.PollModelIssues(ctx)
		s.WaitRules()
	}
	issue := func(id string) domain.ModelIssue {
		return domain.ModelIssue{ID: id, Account: "claude-work", Model: "claude-opus-4-5", DisplayName: "Claude Opus 4.5",
			Reason: domain.ModelIssueUnavailable, Since: time.Date(2027, 1, 22, 12, 0, 0, 0, time.UTC),
			Teams:  []domain.ModelIssueTeam{{ID: "tm_1", Name: "WorkFort", InheritingAgents: 12}},
			Agents: []domain.ModelIssueAgent{{ID: "a1", Name: "hive-dev", TeamID: "tm_1"}}}
	}
	posted := func() int { return len(chat.all()) }

	// No rule: no polling.
	inst := &domain.WorkflowInstance{ID: "ins_mi", Key: "mi", TemplateID: "tpl_mi", TemplateVersion: 1, TeamID: "team", Name: "mi",
		Status: domain.InstanceStatusActive}
	if err := store.CreateInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}
	src.set([]domain.ModelIssue{issue("mi_1")}, nil)
	poll(svc)
	if src.count() != 0 || posted() != 0 {
		t.Fatalf("without a rule: reads=%d posts=%d, want 0 and 0", src.count(), posted())
	}

	// A rule turns on: the issue that already exists posts once.
	inst.Rules = []domain.InstanceRule{{Key: "gone", On: domain.TriggerHiveModelIssue,
		Do: []domain.RuleAction{{Post: &domain.RulePost{Channel: "hive", Mentions: []string{"kaz"},
			Text: "{{model | code}} {{reason}} on {{account | code}}: {{affected}} ({{agent_count}}/{{team_count}}) {{since}}"}}}}}
	if err := svc.CheckInstanceRules(ctx, inst); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}
	poll(svc)
	if posted() != 1 {
		t.Fatalf("posts after the rule was turned on = %d, want 1", posted())
	}
	m := chat.all()[0]
	for _, want := range []string{"`claude-opus-4-5` unavailable on `claude-work`", "agent `hive-dev`", "team `WorkFort` (12 agents)", "(13/1)", "2027-01-22T12:00:00Z"} {
		if !strings.Contains(m.Content, want) {
			t.Errorf("post %q lacks %q", m.Content, want)
		}
	}
	if m.Channel != "hive" || len(m.Mentions) != 1 || m.Mentions[0] != "kaz" {
		t.Errorf("post goes to %q mentioning %v", m.Channel, m.Mentions)
	}

	// Unchanged, and a restart (a new service on the same store): nothing.
	poll(svc)
	poll(newSvc())
	if posted() != 1 {
		t.Fatalf("posts after an unchanged read and a restart = %d, want 1", posted())
	}

	// The entry is gone, then back with the same ID: nothing.
	src.set(nil, nil)
	poll(svc)
	src.set([]domain.ModelIssue{issue("mi_1")}, nil)
	poll(svc)
	if posted() != 1 {
		t.Fatalf("posts after the issue left and returned = %d, want 1", posted())
	}

	// Someone else is affected by the same issue: nothing.
	more := issue("mi_1")
	more.Agents = append(more.Agents, domain.ModelIssueAgent{ID: "a2", Name: "other", TeamID: "tm_1"})
	src.set([]domain.ModelIssue{more}, nil)
	poll(svc)
	if posted() != 1 {
		t.Fatalf("posts after another agent was affected = %d, want 1", posted())
	}

	// The same model with a new ID posts again.
	src.set([]domain.ModelIssue{more, issue("mi_2")}, nil)
	poll(svc)
	if posted() != 2 {
		t.Fatalf("posts for a new ID = %d, want 2", posted())
	}

	// Hive down, 403, 404: nothing, then it recovers with the next new issue.
	for name, failure := range map[string]error{
		"down":      fmt.Errorf("%w: hive GET: connection refused", domain.ErrRuntimeUnavailable),
		"forbidden": fmt.Errorf("%w: hive: 403", domain.ErrPermissionDenied),
		"too old":   fmt.Errorf("%w: hive: 404", domain.ErrNotFound),
		"garbled":   errors.New("decode hive model issues: EOF"),
	} {
		src.set(nil, failure)
		before := src.count()
		poll(svc)
		if src.count() != before+1 || posted() != 2 {
			t.Fatalf("%s: reads +%d, posts = %d, want a read and still 2 posts", name, src.count()-before, posted())
		}
	}
	src.set([]domain.ModelIssue{more, issue("mi_2"), issue("mi_3")}, nil)
	poll(svc)
	if posted() != 3 {
		t.Fatalf("posts after Hive recovered = %d, want 3", posted())
	}
}
