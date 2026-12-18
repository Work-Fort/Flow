// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"errors"
	"strings"
	"testing"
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
	if err := ValidateRuleFilter(r); err != nil {
		t.Fatal(err)
	}
	scope := func(tag string) map[string]any {
		return map[string]any{"tag": tag, "event": map[string]any{"backfill": false}, "vars": map[string]any{"tag_pattern": "v*"},
			"tag_pattern": "v*", "item": map[string]any{"fields": map[string]any{"kind": "x"}}}
	}
	if ok, err := EvaluateRuleFilter(r, scope("v1.0.0")); err != nil || !ok {
		t.Errorf("v1.0.0 = %v, %v", ok, err)
	}
	if ok, err := EvaluateRuleFilter(r, scope("client/v1")); err != nil || ok {
		t.Errorf("client/v1 = %v, %v", ok, err)
	}
	// Event fields missing from the scope are empty strings.
	if ok, err := EvaluateRuleFilter(&InstanceRule{When: `branch == ""`}, nil); err != nil || !ok {
		t.Errorf("missing field = %v, %v", ok, err)
	}
	for _, bad := range []string{`tag ==`, `"text"`, `unknown_var == 1`} {
		if err := ValidateRuleFilter(&InstanceRule{When: bad}); !errors.Is(err, ErrValidation) {
			t.Errorf("when %q = %v", bad, err)
		}
	}
}

func TestValidateRules(t *testing.T) {
	create := RuleAction{CreateItem: &RuleCreateItem{Title: "x"}}
	ok := InstanceRule{Key: "ok", On: TriggerItemCreated, Do: []RuleAction{create, {Link: &RuleLink{}}, {Transition: &RuleTransition{Item: "created", Transition: "start"}}}}
	if err := ValidateRules([]InstanceRule{ok, {Key: "cron", On: TriggerSchedule, Schedule: "*/5 * * * *", Do: []RuleAction{create}}}); err != nil {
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
		if err := ValidateRules([]InstanceRule{r}); !errors.Is(err, ErrValidation) {
			t.Errorf("%s: %v, want a validation error", name, err)
		}
	}
	if err := ValidateRules([]InstanceRule{ok, ok}); err == nil || !strings.Contains(err.Error(), "twice") {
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
