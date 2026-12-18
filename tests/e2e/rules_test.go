// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestRules_ItemCreatedQueuesInAcceptingInstance covers declared instance
// rules end to end: a rule that queues items in another instance is refused
// until that instance accepts items from it; then creating a matching item
// queues one item there, posts one message, and records one run.
func TestRules_ItemCreatedQueuesInAcceptingInstance(t *testing.T) {
	env := harness.NewEnv(t)
	t.Cleanup(func() { env.Cleanup(t) })
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))

	type instance struct {
		ID    string           `json:"id"`
		Rules []map[string]any `json:"rules"`
	}
	create := func(body map[string]any, want int) instance {
		t.Helper()
		body["template_id"], body["team_id"] = "tpl_builtin_dual_forge_sdlc", "team-eng"
		var inst instance
		if status, raw, err := c.PostJSON("/v1/instances", body, &inst); err != nil || status != want {
			t.Fatalf("create instance %v: status=%d body=%s err=%v", body["key"], status, raw, err)
		}
		return inst
	}
	rule := map[string]any{
		"key": "escalate", "on": "item.created", "when": `item.fields.kind == "infra"`,
		"do": []map[string]any{
			{"create_item": map[string]any{"instance": "infra-queue", "title": "Infra for {{item.title}}",
				"fields": map[string]any{"source": "{{item.id}}"}}},
			{"post": map[string]any{"channel": "ops", "mentions": []string{"ops"}, "text": "Queued {{created.id}} for {{source.id}}."}},
		},
	}
	infra := create(map[string]any{"key": "infra-queue", "name": "Infra"}, http.StatusCreated)
	create(map[string]any{"key": "app", "name": "App", "rules": []any{rule}}, http.StatusBadRequest)
	if status, raw, err := c.PatchJSON("/v1/instances/infra-queue", map[string]any{"accepts_items_from": []string{"app"}}, nil); err != nil || status != http.StatusOK {
		t.Fatalf("accept items from app: status=%d body=%s err=%v", status, raw, err)
	}
	app := create(map[string]any{"key": "app", "name": "App", "rules": []any{rule}}, http.StatusCreated)
	if len(app.Rules) != 1 || app.Rules[0]["key"] != "escalate" {
		t.Fatalf("rules = %+v", app.Rules)
	}

	type item struct {
		ID     string            `json:"id"`
		Title  string            `json:"title"`
		Fields map[string]string `json:"fields"`
	}
	var src item
	for _, kind := range []string{"app", "infra"} {
		if status, raw, err := c.PostJSON("/v1/instances/app/items", map[string]any{"title": "Need " + kind, "fields": map[string]any{"kind": kind}}, &src); err != nil || status != http.StatusCreated {
			t.Fatalf("create item: status=%d body=%s err=%v", status, raw, err)
		}
	}
	queued := func() []item {
		var out []item
		if status, raw, err := c.GetJSON("/v1/instances/"+infra.ID+"/items", &out); err != nil || status != http.StatusOK {
			t.Fatalf("list items: status=%d body=%s err=%v", status, raw, err)
		}
		return out
	}
	posts := func() []harness.SharkfinMessage {
		var out []harness.SharkfinMessage
		for _, m := range env.Sharkfin.Messages() {
			if m.Channel == "ops" {
				out = append(out, m)
			}
		}
		return out
	}
	type run struct {
		RuleKey string   `json:"rule_key"`
		Status  string   `json:"status"`
		ItemIDs []string `json:"item_ids"`
	}
	runs := func() []run {
		var out []run
		if status, raw, err := c.GetJSON("/v1/instances/app/rule-runs", &out); err != nil || status != http.StatusOK {
			t.Fatalf("rule runs: status=%d body=%s err=%v", status, raw, err)
		}
		return out
	}
	eventually(t, "rule run", func() bool { r := runs(); return len(r) == 1 && r[0].Status == "succeeded" && len(posts()) == 1 })

	got := queued()
	if len(got) != 1 || got[0].Title != "Infra for Need infra" || got[0].Fields["source"] != src.ID || runs()[0].ItemIDs[0] != got[0].ID {
		t.Fatalf("queued = %+v, runs = %+v", got, runs())
	}
	if p := posts()[0]; !strings.Contains(p.Body, "Queued "+got[0].ID+" for "+src.ID+".") || len(p.Mentions) != 1 || p.Mentions[0] != "ops" {
		t.Fatalf("post = %+v", p)
	}
}
