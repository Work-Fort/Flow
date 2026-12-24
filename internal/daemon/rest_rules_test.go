// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestInstanceRulesREST(t *testing.T) {
	f := newConfigDeployFixture(t, true)
	f.want(f.do("writer", http.MethodPost, "/v1/templates", map[string]any{"name": "T", "key": "t"}, false), http.StatusCreated, "template")
	f.want(f.do("writer", http.MethodPatch, "/v1/templates/t", map[string]any{
		"steps": []map[string]any{{"id": "stp_r1", "key": "a", "name": "A", "type": "task", "position": 0}},
	}, false), http.StatusOK, "template steps")
	rule := map[string]any{"key": "queue", "on": "item.created", "when": `item.fields.kind == "infra"`,
		"do": []map[string]any{{"create_item": map[string]any{"instance": "infra", "title": "From {{item.id}}"}}, {"post": map[string]any{"text": "hi", "mentions": []string{}}, "optional": true}}}

	// The target must exist and accept items from the source.
	f.want(f.do("writer", http.MethodPost, "/v1/instances", map[string]any{"name": "App", "key": "app", "template_id": "t", "team_id": "t1",
		"rules": []any{rule}}, false), http.StatusBadRequest, "target missing")
	f.want(f.do("writer", http.MethodPost, "/v1/instances", map[string]any{"name": "Infra", "key": "infra", "template_id": "t", "team_id": "t1"}, false),
		http.StatusCreated, "target")
	rr := f.do("writer", http.MethodPost, "/v1/instances", map[string]any{"name": "App", "key": "app", "template_id": "t", "team_id": "t1",
		"rules": []any{rule}}, false)
	f.want(rr, http.StatusBadRequest, "target does not accept")
	if !strings.Contains(rr.Body.String(), "accepts_items_from") {
		t.Errorf("refusal = %s", rr.Body)
	}
	f.want(f.do("writer", http.MethodPatch, "/v1/instances/infra", map[string]any{"accepts_items_from": []string{"app"}}, false), http.StatusOK, "accept app")
	// Created without an explicit key: the key derived from the name counts.
	f.want(f.do("writer", http.MethodPost, "/v1/instances", map[string]any{"name": "App", "template_id": "t", "team_id": "t1",
		"rules": []any{rule}}, false), http.StatusCreated, "source")

	// Malformed rules are refused.
	for name, bad := range map[string]map[string]any{
		"unknown trigger": {"key": "x", "on": "item.deleted", "do": []map[string]any{{"post": map[string]any{"text": "x"}}}},
		"bad filter":      {"key": "x", "on": "item.created", "when": "(", "do": []map[string]any{{"post": map[string]any{"text": "x"}}}},
		"no actions":      {"key": "x", "on": "item.created", "do": []map[string]any{}},
	} {
		f.want(f.do("writer", http.MethodPatch, "/v1/instances/app", map[string]any{"rules": []any{bad}}, false), http.StatusBadRequest, name)
	}

	// Omitted rules are left as they are; a rename keeps them.
	rr = f.do("writer", http.MethodPatch, "/v1/instances/app", map[string]any{"name": "App 2"}, false)
	f.want(rr, http.StatusOK, "rename")
	var got instanceResponse
	_ = json.Unmarshal(rr.Body.Bytes(), &got)
	if len(got.Rules) != 1 || got.Rules[0].Key != "queue" || got.Rules[0].Do[1].Post.Mentions == nil {
		t.Fatalf("rules after rename = %+v", got.Rules)
	}

	// The rule runs: creating an item queues one in infra.
	f.want(f.do("writer", http.MethodPost, "/v1/instances/app/items", map[string]any{"title": "x", "fields": map[string]any{"kind": "infra"}}, false),
		http.StatusCreated, "item")
	waitRules(t, f)
	rr = f.do("writer", http.MethodGet, "/v1/instances/app/rule-runs", nil, false)
	f.want(rr, http.StatusOK, "rule runs")
	var runs []ruleRunResponse
	_ = json.Unmarshal(rr.Body.Bytes(), &runs)
	if len(runs) != 1 || runs[0].RuleKey != "queue" || runs[0].Status != domain.RuleRunSucceeded || len(runs[0].ItemIDs) != 1 {
		t.Fatalf("runs = %+v", runs)
	}
	items, _ := f.store.ListWorkItems(context.Background(), instanceID(t, f, "infra"), "", "", "")
	if len(items) != 1 || items[0].ID != runs[0].ItemIDs[0] {
		t.Fatalf("infra items = %+v", items)
	}

	// Only a failed run, or one with warnings, can be retried.
	f.want(f.do("writer", http.MethodPost, "/v1/instances/app/rule-runs/"+runs[0].ID+"/retry", nil, false), http.StatusConflict, "retry a good run")
	f.want(f.do("writer", http.MethodPost, "/v1/instances/app/rule-runs/run_none/retry", nil, false), http.StatusNotFound, "retry an unknown run")
	stored, err := f.store.GetRuleRunByID(context.Background(), instanceID(t, f, "app"), runs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	stored.Status, stored.Error = domain.RuleRunFailed, "x"
	if err := f.store.FinishRuleRun(context.Background(), stored); err != nil {
		t.Fatal(err)
	}
	rr = f.do("writer", http.MethodPost, "/v1/instances/app/rule-runs/"+runs[0].ID+"/retry", nil, false)
	f.want(rr, http.StatusAccepted, "retry")
	waitRules(t, f)
	if again, err := f.store.GetRuleRunByID(context.Background(), stored.InstanceID, stored.ID); err != nil || again.Status != domain.RuleRunSucceeded || again.Retries != 1 {
		t.Fatalf("retried run = %+v, %v", again, err)
	}

	// An empty list removes the rules.
	rr = f.do("writer", http.MethodPatch, "/v1/instances/app", map[string]any{"rules": []any{}}, false)
	f.want(rr, http.StatusOK, "clear rules")
	got = instanceResponse{}
	_ = json.Unmarshal(rr.Body.Bytes(), &got)
	if len(got.Rules) != 0 {
		t.Fatalf("rules after clear = %+v", got.Rules)
	}
}

func instanceID(t *testing.T, f *configDeployFixture, key string) string {
	t.Helper()
	inst, err := f.store.GetInstanceByKey(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	return inst.ID
}

// waitRules waits (at most 5s) until the runs of app's rules finished; they
// run in the background.
func waitRules(t *testing.T, f *configDeployFixture) {
	t.Helper()
	id := instanceID(t, f, "app")
	for range 500 {
		runs, err := f.store.ListRuleRuns(context.Background(), id, 10)
		if err != nil {
			t.Fatal(err)
		}
		done := len(runs) > 0
		for _, r := range runs {
			done = done && r.Status != domain.RuleRunPending
		}
		if done {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("rule runs did not finish")
}
