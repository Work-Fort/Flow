// SPDX-License-Identifier: Apache-2.0
package domain_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	. "github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
)

func TestRuleTemplate(t *testing.T) {
	scope := map[string]any{
		"tag": "cli-v1.2.3", "strip_prefix": "cli-", "tool": "anvil", "number": int64(7),
		"item":  map[string]any{"id": "wi_1", "fields": map[string]any{"kind": "Infra", "n": float64(2)}},
		"event": map[string]any{"backfill": false},
	}
	for in, want := range map[string]string{
		"Update {{tool}} to {{tag | trimPrefix(strip_prefix)}}":      "Update anvil to v1.2.3",
		"{{ item.id }}/{{item.fields.kind|lower}}/{{item.fields.n}}": "wi_1/infra/2",
		"#{{number}} {{missing}}{{missing.deep}}|":                   "#7 |",
		`{{missing | default("none")}} {{'x' | upper}}`:              "none X",
		"{{tag | trimSuffix('.3') | code}}":                          "`cli-v1.2`",
		"{{event.backfill}} {{item}}":                                "false ",
		"plain text":                                                 "plain text",
		"{{tool | code}} {{\"a`b\" | code}}":                         "`anvil` `a'b`",
	} {
		tmpl, err := ParseRuleTemplate(in)
		if err != nil {
			t.Errorf("parse %q: %v", in, err)
			continue
		}
		if got := tmpl.Render(scope); got != want {
			t.Errorf("render %q = %q, want %q", in, got, want)
		}
	}
	for _, bad := range []string{"{{tool", "tool}}", "{{tool | nope}}", "{{tool | trimPrefix}}", "{{tool | lower(x)}}", "{{}}", "{{a b}}", `{{"open}}`} {
		if _, err := ParseRuleTemplate(bad); !errors.Is(err, ErrValidation) {
			t.Errorf("parse %q = %v, want a validation error", bad, err)
		}
	}
}

func TestRuleFilter(t *testing.T) {
	r := &InstanceRule{Key: "r", On: TriggerReleaseReady, Vars: map[string]string{"tag_pattern": "v*"},
		When: `tag.glob(tag_pattern) && !event.backfill && vars.tag_pattern == "v*" && item.fields.kind == "x"`}
	if err := evaluators.New().ValidateRuleFilter(r); err != nil {
		t.Fatal(err)
	}
	scope := func(tag string) map[string]any {
		return map[string]any{"tag": tag, "event": map[string]any{"backfill": false}, "vars": map[string]any{"tag_pattern": "v*"},
			"tag_pattern": "v*", "item": map[string]any{"fields": map[string]any{"kind": "x"}}}
	}
	if ok, err := evaluators.New().EvaluateRuleFilter(r, scope("v1.0.0")); err != nil || !ok {
		t.Errorf("v1.0.0 = %v, %v", ok, err)
	}
	if ok, err := evaluators.New().EvaluateRuleFilter(r, scope("client/v1")); err != nil || ok {
		t.Errorf("client/v1 = %v, %v", ok, err)
	}
	// Event fields missing from the scope are empty strings.
	if ok, err := evaluators.New().EvaluateRuleFilter(&InstanceRule{When: `branch == ""`}, nil); err != nil || !ok {
		t.Errorf("missing field = %v, %v", ok, err)
	}
	for _, bad := range []string{`tag ==`, `"text"`, `unknown_var == 1`} {
		if err := evaluators.New().ValidateRuleFilter(&InstanceRule{When: bad}); !errors.Is(err, ErrValidation) {
			t.Errorf("when %q = %v", bad, err)
		}
	}
}

func TestValidateRules(t *testing.T) {
	create := RuleAction{CreateItem: &RuleCreateItem{Title: "x"}}
	ok := InstanceRule{Key: "ok", On: TriggerItemCreated, Do: []RuleAction{create, {Link: &RuleLink{}}, {Transition: &RuleTransition{Item: "created", Transition: "start"}}}}
	if err := evaluators.New().ValidateRules([]InstanceRule{ok, {Key: "cron", On: TriggerSchedule, Schedule: "*/5 * * * *", Do: []RuleAction{create}}}); err != nil {
		t.Fatal(err)
	}
	cases := map[string]InstanceRule{
		"bad key":           {Key: "Bad Key", On: TriggerItemCreated, Do: []RuleAction{create}},
		"unknown trigger":   {Key: "r", On: "item.deleted", Do: []RuleAction{create}},
		"no actions":        {Key: "r", On: TriggerItemCreated},
		"two kinds":         {Key: "r", On: TriggerItemCreated, Do: []RuleAction{{CreateItem: &RuleCreateItem{Title: "x"}, Post: &RulePost{Text: "y"}}}},
		"no kind":           {Key: "r", On: TriggerItemCreated, Do: []RuleAction{{}}},
		"schedule no cron":  {Key: "r", On: TriggerSchedule, Do: []RuleAction{create}},
		"cron not schedule": {Key: "r", On: TriggerItemCreated, Schedule: "* * * * *", Do: []RuleAction{create}},
		"bad filter":        {Key: "r", On: TriggerItemCreated, When: "(", Do: []RuleAction{create}},
		"bad template":      {Key: "r", On: TriggerItemCreated, Do: []RuleAction{{Post: &RulePost{Text: "{{x"}}}},
		"created too early": {Key: "r", On: TriggerItemCreated, Do: []RuleAction{{Transition: &RuleTransition{Item: "created", Transition: "t"}}}},
		"link no created":   {Key: "r", On: TriggerItemCreated, Do: []RuleAction{{Link: &RuleLink{}}}},
		"reserved var":      {Key: "r", On: TriggerItemCreated, Vars: map[string]string{"tag": "x"}, Do: []RuleAction{create}},
		"bad priority":      {Key: "r", On: TriggerItemCreated, Do: []RuleAction{{CreateItem: &RuleCreateItem{Title: "x", Priority: "urgent"}}}},
		"bad instance key":  {Key: "r", On: TriggerItemCreated, Do: []RuleAction{{CreateItem: &RuleCreateItem{Title: "x", Instance: "No Way"}}}},
	}
	for name, r := range cases {
		if err := evaluators.New().ValidateRules([]InstanceRule{r}); !errors.Is(err, ErrValidation) {
			t.Errorf("%s: %v, want a validation error", name, err)
		}
	}
	if err := evaluators.New().ValidateRules([]InstanceRule{ok, ok}); err == nil || !strings.Contains(err.Error(), "twice") {
		t.Errorf("duplicate keys: %v", err)
	}
}

func TestRuleMatchesTriggerAndTargets(t *testing.T) {
	r := InstanceRule{On: "upstream.pull_request.*"}
	if !r.MatchesTrigger("upstream.pull_request.opened") || r.MatchesTrigger("upstream.ci.failed") || r.MatchesTrigger("upstream.pull_request.") {
		t.Error("wildcard matching")
	}
	rules := []InstanceRule{{Do: []RuleAction{{CreateItem: &RuleCreateItem{Instance: "b"}}, {CreateItem: &RuleCreateItem{}}}}, {Do: []RuleAction{{CreateItem: &RuleCreateItem{Instance: "a"}}, {CreateItem: &RuleCreateItem{Instance: "b"}}}}}
	if got := CreateTargets(rules); strings.Join(got, ",") != "a,b" {
		t.Errorf("targets = %v", got)
	}
	src := &WorkflowInstance{ID: "ins_s", Key: "src"}
	if (&WorkflowInstance{ID: "ins_t", AcceptsItemsFrom: []string{"other"}}).AcceptsItemsFromInstance(src) ||
		!(&WorkflowInstance{ID: "ins_t", AcceptsItemsFrom: []string{"src"}}).AcceptsItemsFromInstance(src) ||
		!src.AcceptsItemsFromInstance(src) {
		t.Error("AcceptsItemsFromInstance")
	}
}

func TestValidateWakeRules(t *testing.T) {
	post := []RuleAction{{Post: &RulePost{Text: "x"}}}
	good := []InstanceRule{
		{Key: "idle", On: TriggerInstanceIdle, When: `size(ready) > 0 && wip < 2 && ready[0].priority == "high"`, Floor: 2, Cooldown: "6h", Do: post},
		{Key: "unblocked", On: TriggerItemUnblocked, When: `blocker != ""`, Do: post},
		{Key: "stale", On: TriggerItemStale, After: "24h", When: `reason == "step" && ci == "passed"`, Do: post},
		{Key: "revive", On: TriggerItemStale, After: "15m", Do: []RuleAction{{RestartWorker: &RuleRestartWorker{}}}},
		{Key: "off", Disabled: true},
		{Key: "off_full", Disabled: true, On: TriggerItemCreated, Do: post},
	}
	if err := evaluators.New().ValidateRules(good); err != nil {
		t.Fatal(err)
	}
	cases := map[string]InstanceRule{
		"stale without after":   {Key: "r", On: TriggerItemStale, Do: post},
		"after not stale":       {Key: "r", On: TriggerItemCreated, After: "1h", Do: post},
		"after too short":       {Key: "r", On: TriggerItemStale, After: "10s", Do: post},
		"bad cooldown":          {Key: "r", On: TriggerItemCreated, Cooldown: "soon", Do: post},
		"cooldown too long":     {Key: "r", On: TriggerItemCreated, Cooldown: "9000h", Do: post},
		"floor not idle":        {Key: "r", On: TriggerItemCreated, Floor: 2, Do: post},
		"negative floor":        {Key: "r", On: TriggerInstanceIdle, Floor: -1, Do: post},
		"reserved var wip":      {Key: "r", On: TriggerItemCreated, Vars: map[string]string{"wip": "1"}, Do: post},
		"disabled but invalid":  {Key: "r", Disabled: true, On: "nope", Do: post},
		"disabled bad key":      {Key: "Bad Key", Disabled: true},
		"restart and post both": {Key: "r", On: TriggerItemStale, After: "1h", Do: []RuleAction{{RestartWorker: &RuleRestartWorker{}, Post: &RulePost{Text: "x"}}}},
	}
	for name, r := range cases {
		if err := evaluators.New().ValidateRules([]InstanceRule{r}); !errors.Is(err, ErrValidation) {
			t.Errorf("%s: %v, want a validation error", name, err)
		}
	}
	r := InstanceRule{Cooldown: "6h", After: "30m"}
	if r.CooldownDuration() != 6*time.Hour || r.AfterDuration() != 30*time.Minute || r.IdleFloor() != DefaultIdleFloor {
		t.Errorf("durations = %s %s floor %d", r.CooldownDuration(), r.AfterDuration(), r.IdleFloor())
	}
	for typ, inv := range map[string]string{LinkTypeBlocks: LinkTypeBlockedBy, LinkTypeBlockedBy: LinkTypeBlocks, "related": "related"} {
		if got := InverseLinkType(typ); got != inv {
			t.Errorf("InverseLinkType(%s) = %s", typ, got)
		}
	}
}

func TestChangedWakeRules(t *testing.T) {
	wake := func(edit func(*InstanceRule)) []InstanceRule {
		r := InstanceRule{Key: "tell", On: TriggerItemEnteredStep, When: `to_step == "done"`, Cooldown: "1h", Do: []RuleAction{
			{CreateItem: &RuleCreateItem{Title: "Follow up", Priority: "normal"}},
			{Wake: &RuleWake{AgentID: "a", Prompt: "p"}},
		}}
		if edit != nil {
			edit(&r)
		}
		return []InstanceRule{r}
	}
	off := func(r *InstanceRule) { r.Disabled = true }
	post := InstanceRule{Key: "post", On: TriggerItemCreated, Do: []RuleAction{{Post: &RulePost{Text: "x"}}}}
	for _, tc := range []struct {
		name       string
		prev, next []InstanceRule
		changed    bool
	}{
		{"new", nil, wake(nil), true},
		{"new but off", nil, wake(off), true},
		{"unchanged", wake(nil), wake(nil), false},
		{"other rules changed and reordered", wake(nil), append([]InstanceRule{post}, wake(nil)...), false},
		{"empty vars", wake(nil), wake(func(r *InstanceRule) { r.Vars = map[string]string{} }), false},
		{"default priority left out", wake(nil), wake(func(r *InstanceRule) { r.Do[0].CreateItem.Priority = "" }), false},
		{"removed", wake(nil), []InstanceRule{post}, false},
		{"wake action removed", wake(nil), wake(func(r *InstanceRule) { r.Do = r.Do[:1] }), false},
		{"turned off", wake(nil), wake(off), false},
		{"still off", wake(off), wake(off), false},
		{"turned on", wake(off), wake(nil), true},
		{"turned off and changed", wake(nil), wake(func(r *InstanceRule) { off(r); r.When = "" }), true},
		{"wake action added", wake(func(r *InstanceRule) { r.Do = r.Do[:1] }), wake(nil), true},
		{"key", wake(nil), wake(func(r *InstanceRule) { r.Key = "tell2" }), true},
		{"agent_id", wake(nil), wake(func(r *InstanceRule) { r.Do[1].Wake.AgentID = "b" }), true},
		{"prompt", wake(nil), wake(func(r *InstanceRule) { r.Do[1].Wake.Prompt = "q" }), true},
		{"on", wake(nil), wake(func(r *InstanceRule) { r.On = TriggerItemLeftStep }), true},
		{"schedule", wake(nil), wake(func(r *InstanceRule) { r.Schedule = "0 * * * *" }), true},
		{"when", wake(nil), wake(func(r *InstanceRule) { r.When = "" }), true},
		{"after", wake(nil), wake(func(r *InstanceRule) { r.After = "2h" }), true},
		{"cooldown", wake(nil), wake(func(r *InstanceRule) { r.Cooldown = "" }), true},
		{"vars", wake(nil), wake(func(r *InstanceRule) { r.Vars = map[string]string{"a": "b"} }), true},
		{"other action", wake(nil), wake(func(r *InstanceRule) { r.Do[0].CreateItem.Title = "x" }), true},
	} {
		if got := ChangedWakeRules(tc.prev, tc.next); (len(got) > 0) != tc.changed {
			t.Errorf("%s: changed = %v, want %v", tc.name, got, tc.changed)
		}
	}
}
