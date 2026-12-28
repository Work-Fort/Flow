// SPDX-License-Identifier: Apache-2.0
package config

import (
	"context"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
)

const rulesYAML = `
instances:
  - key: app
    name: App
    template: access-request
    team_id: t
    rules:
      - key: queue-tool-update
        on: upstream.release.ready
        when: tag.glob("v*") && !event.backfill
        vars: {tool: flow}
        do:
          - create_item:
              instance: zeta
              title: "Update {{tool}} to {{tag}}"
              fields: {tool: flow, tag: "{{tag}}"}
          - post:
              channel: infrastructure
              mentions: []
              text: "{{tool}} {{tag}} is released. Queued {{created.id}}."
            optional: true
  - key: zeta
    name: Zeta
    template: access-request
    team_id: t
    accepts_items_from: [app]
    max_wip: 1
`

func TestLoad_Rules(t *testing.T) {
	c, err := Parse("rules.yaml", []byte(rulesYAML))
	if err != nil {
		t.Fatal(err)
	}
	app := c.Instances[0]
	if len(app.Rules) != 1 {
		t.Fatalf("rules = %+v", app.Rules)
	}
	r := app.Rules[0]
	if r.On != domain.TriggerReleaseReady || r.Vars["tool"] != "flow" || r.Do[0].CreateItem.Instance != "zeta" ||
		r.Do[1].Post == nil || r.Do[1].Post.Mentions == nil || !r.Do[1].Optional {
		t.Fatalf("rule = %+v", r)
	}
	if got := c.Instances[1].AcceptsItemsFrom; len(got) != 1 || got[0] != "app" {
		t.Fatalf("accepts_items_from = %v", got)
	}

	if got := c.Instances[1].MaxWIP; got != 1 {
		t.Fatalf("max_wip = %d", got)
	}

	for name, tc := range map[string]struct{ yaml, want string }{
		"negative max_wip": {strings.Replace(rulesYAML, "max_wip: 1", "max_wip: -1", 1), "max_wip must be 0"},
		"target does not accept": {strings.Replace(rulesYAML, "accepts_items_from: [app]", "accepts_items_from: [other]", 1),
			`rules create items in instance "zeta", which does not list "app" in accepts_items_from`},
		"bad trigger":   {strings.Replace(rulesYAML, "on: upstream.release.ready", "on: release", 1), `unknown trigger "release"`},
		"bad filter":    {strings.Replace(rulesYAML, `when: tag.glob("v*") && !event.backfill`, `when: tag ==`, 1), "when:"},
		"bad accepts":   {strings.Replace(rulesYAML, "accepts_items_from: [app]", "accepts_items_from: [App, app]", 1), `"App" is not a valid instance key`},
		"bad template":  {strings.Replace(rulesYAML, `title: "Update {{tool}} to {{tag}}"`, `title: "Update {{tool"`, 1), "create_item.title"},
		"two kinds":     {strings.Replace(rulesYAML, "            optional: true", "            create_item: {title: x}", 1), "exactly one of"},
		"duplicate key": {strings.Replace(rulesYAML, "    rules:\n", "    rules:\n      - {key: queue-tool-update, on: item.created, do: [{post: {text: x}}]}\n", 1), "used twice"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse("rules.yaml", []byte(tc.yaml))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestApply_RulesTargetsFirstAndRoundTrip(t *testing.T) {
	desired, err := Parse("rules.yaml", []byte(rulesYAML))
	if err != nil {
		t.Fatal(err)
	}
	for i := range desired.Instances {
		desired.Instances[i].Template = "feature" // a template the fake Flow has
	}
	f := newFakeFlow()
	live := mustExport(t, f, ExportOptions{Policy: PolicyInclude}).Config
	desired.Projects, desired.Vocabularies, desired.Templates = live.Projects, live.Vocabularies, live.Templates
	desired.Instances = append(desired.Instances, live.Instances...)
	plan, err := Plan(desired, live)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, a := range plan.Actions {
		order = append(order, string(a.Op)+" "+a.Key)
	}
	// zeta accepts items from app, so it goes first, although app sorts
	// before it.
	if strings.Join(order, "|") != "create zeta|create app" {
		t.Fatalf("plan = %v", order)
	}
	if _, err := Apply(context.Background(), f, plan, ApplyOptions{}); err != nil {
		t.Fatalf("apply: %v (calls %v)", err, f.calls)
	}
	again := planAgainst(t, f, desired)
	if !again.Empty() {
		var b strings.Builder
		_ = again.WriteText(&b, TextOptions{})
		t.Fatalf("plan after apply is not empty:\n%s", b.String())
	}

	// Changing a rule is an update naming the rule by key; dropping one is
	// destructive.
	changed := desired.Clone()
	for i := range changed.Instances {
		if changed.Instances[i].Key == "app" {
			changed.Instances[i].Rules[0].Vars["tool"] = "anvil"
		}
	}
	p := planAgainst(t, f, changed)
	if len(p.Actions) != 1 || p.Actions[0].Changes[0].Path != "rules.queue-tool-update.vars.tool" || p.Actions[0].Destructive {
		t.Fatalf("plan = %+v", p.Actions)
	}
	if _, err := Apply(context.Background(), f, p, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	led := changed.Clone()
	for _, lead := range []string{"app-lead", ""} {
		led.Instances[0].Lead = lead
		p := planAgainst(t, f, led)
		if len(p.Actions) != 1 || p.Actions[0].Changes[0].Path != "lead" {
			t.Fatalf("lead %q plan = %+v", lead, p.Actions)
		}
		if _, err := Apply(context.Background(), f, p, ApplyOptions{AllowDestructive: true}); err != nil {
			t.Fatal(err)
		}
		if again := planAgainst(t, f, led); !again.Empty() {
			t.Fatalf("lead %q is not kept: %+v", lead, again.Actions)
		}
	}
	dropped := changed.Clone()
	for i := range dropped.Instances {
		if dropped.Instances[i].Key == "app" {
			dropped.Instances[i].Rules = nil
		}
	}
	if p := planAgainst(t, f, dropped); len(p.Actions) != 1 || !p.Actions[0].Destructive {
		t.Fatalf("drop plan = %+v", p.Actions)
	}
}

// Callers of pkg/config build rules from its own types alone.
func TestRuleActionAliases(t *testing.T) {
	r := Rule{Key: "r", On: domain.TriggerItemCreated, Do: []RuleAction{
		{CreateItem: &RuleCreateItem{Title: "t"}},
		{Transition: &RuleTransition{Transition: "start"}},
		{UpdateFields: &RuleUpdateFields{Fields: map[string]string{"a": "b"}}},
		{Post: &RulePost{Text: "hi"}},
		{Link: &RuleLink{To: "{{created.id}}"}},
	}}
	if err := evaluators.New().ValidateRules([]domain.InstanceRule{r}); err != nil {
		t.Fatal(err)
	}
}

// The deploy handoff recipe in the docs stays a valid config.
func TestLoad_DeployHandoffExample(t *testing.T) {
	c, err := Load("../../docs/examples/deploy-handoff-rules.yaml")
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[string]Instance{}
	for _, in := range c.Instances {
		byKey[in.Key] = in
	}
	if len(byKey) != 2 {
		t.Fatalf("instances = %+v", c.Instances)
	}
	sdlc := byKey["example-sdlc"]
	if sdlc.Key != "example-sdlc" || len(sdlc.Rules) != 2 {
		t.Fatalf("sdlc = %+v", sdlc)
	}
	if err := evaluators.New().ValidateRules(sdlc.Rules); err != nil {
		t.Fatal(err)
	}
	rules := map[string]domain.InstanceRule{}
	for _, r := range sdlc.Rules {
		rules[r.Key] = r
	}
	if c := rules["deploy-coordination"]; c.On != domain.TriggerReleaseReady || len(c.Do) != 1 || c.Do[0].Post == nil {
		t.Fatalf("deploy-coordination = %+v", c)
	}
	handoff := rules["deploy-handoff"]
	if handoff.On != domain.TriggerReleaseReady || handoff.Do[0].CreateItem == nil || handoff.Do[0].CreateItem.Instance != "example-ops" ||
		handoff.Do[0].CreateItem.Fields["commit"] != "{{commit_sha | truncate(8)}}" ||
		handoff.Do[1].Link == nil || !handoff.Do[1].Optional || handoff.Do[2].Post == nil || !handoff.Do[2].Optional {
		t.Fatalf("deploy-handoff = %+v", handoff)
	}
	if got := byKey["example-ops"].AcceptsItemsFrom; len(got) != 1 || got[0] != "example-sdlc" {
		t.Fatalf("accepts_items_from = %v", got)
	}
}
