// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

type patchedItem struct {
	ID          string         `json:"id"`
	Title       string         `json:"title"`
	Description string         `json:"description"`
	Priority    string         `json:"priority"`
	Fields      map[string]any `json:"fields"`
	UpdatedAt   string         `json:"updated_at"`
}

func createPatchItem(t *testing.T, c *harness.Client) patchedItem {
	t.Helper()
	instID := seedActiveInstance(t, c, seedThreeStepTemplate(t, c), "team-P")
	var wi patchedItem
	status, body, err := c.PostJSON("/v1/instances/"+instID+"/items", map[string]any{
		"title": "Item", "description": "Body", "priority": "normal",
		"fields": map[string]any{"combine_branch": "feat/x", "a": 1, "b": "two"},
	}, &wi)
	if err != nil || status != http.StatusCreated {
		t.Fatalf("create item: status=%d err=%v body=%s", status, err, body)
	}
	return wi
}

func patchItem(t *testing.T, c *harness.Client, id string, body map[string]any, wantStatus int) patchedItem {
	t.Helper()
	var out patchedItem
	status, raw, err := c.PatchJSON("/v1/items/"+id, body, &out)
	if err != nil && wantStatus < 400 {
		t.Fatalf("patch %v: err=%v body=%s", body, err, raw)
	}
	if status != wantStatus {
		t.Fatalf("patch %v: status=%d want %d body=%s", body, status, wantStatus, raw)
	}
	return out
}

func getItem(t *testing.T, c *harness.Client, id string) patchedItem {
	t.Helper()
	var out patchedItem
	if status, body, err := c.GetJSON("/v1/items/"+id, &out); err != nil || status != http.StatusOK {
		t.Fatalf("get item: status=%d err=%v body=%s", status, err, body)
	}
	return out
}

func TestWorkItemPatch_PriorityTitleDescription(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)
	c := authedClient(t, env)
	wi := createPatchItem(t, c)

	got := patchItem(t, c, wi.ID, map[string]any{"priority": "critical"}, http.StatusOK)
	if got.Priority != "critical" || got.Description != "Body" || got.Title != "Item" {
		t.Fatalf("after priority patch: %+v", got)
	}
	patchItem(t, c, wi.ID, map[string]any{"priority": "urgent"}, http.StatusUnprocessableEntity)

	// Omitting description leaves it; "" clears it.
	got = patchItem(t, c, wi.ID, map[string]any{"title": "Renamed"}, http.StatusOK)
	if got.Title != "Renamed" || got.Description != "Body" {
		t.Fatalf("after title patch: %+v", got)
	}
	got = patchItem(t, c, wi.ID, map[string]any{"description": ""}, http.StatusOK)
	if got.Description != "" || got.Title != "Renamed" {
		t.Fatalf("after clearing description: %+v", got)
	}

	for _, bad := range []string{"", "   "} {
		patchItem(t, c, wi.ID, map[string]any{"title": bad}, http.StatusUnprocessableEntity)
	}
	if after := getItem(t, c, wi.ID); after.Title != "Renamed" || after.Priority != "critical" {
		t.Fatalf("rejected patches mutated item: %+v", after)
	}
}

func TestWorkItemPatch_FieldsPatch(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)
	c := authedClient(t, env)
	wi := createPatchItem(t, c)

	got := patchItem(t, c, wi.ID, map[string]any{
		"fields_patch": map[string]any{"a": nil, "c": map[string]any{"nested": true}},
	}, http.StatusOK)
	// Unrelated keys (including server-stamped ones like requester) survive.
	want := map[string]any{}
	for k, v := range wi.Fields {
		want[k] = v
	}
	delete(want, "a")
	want["c"] = map[string]any{"nested": true}
	if want["combine_branch"] != "feat/x" {
		t.Fatalf("seed fields = %v", wi.Fields)
	}
	if !reflect.DeepEqual(got.Fields, want) {
		t.Fatalf("fields after fields_patch = %v, want %v", got.Fields, want)
	}

	// Both at once is rejected without mutation.
	patchItem(t, c, wi.ID, map[string]any{
		"fields": map[string]any{}, "fields_patch": map[string]any{"x": 1},
	}, http.StatusUnprocessableEntity)
	// fields_patch must be an object.
	patchItem(t, c, wi.ID, map[string]any{"fields_patch": []any{1}}, http.StatusUnprocessableEntity)
	if after := getItem(t, c, wi.ID); !reflect.DeepEqual(after.Fields, want) {
		t.Fatalf("rejected patches mutated fields: %v", after.Fields)
	}

	// Full replace stays backwards compatible.
	got = patchItem(t, c, wi.ID, map[string]any{"fields": map[string]any{"only": "this"}}, http.StatusOK)
	if !reflect.DeepEqual(got.Fields, map[string]any{"only": "this"}) {
		t.Fatalf("fields after full replace = %v", got.Fields)
	}
}

func TestWorkItemPatch_ExpectedUpdatedAt(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)
	c := authedClient(t, env)
	wi := createPatchItem(t, c)

	// Matching expected_updated_at succeeds and returns a newer updated_at.
	first := patchItem(t, c, wi.ID, map[string]any{
		"title": "UI save", "expected_updated_at": wi.UpdatedAt,
	}, http.StatusOK)
	if first.UpdatedAt == wi.UpdatedAt {
		t.Fatalf("updated_at unchanged after save: %s", first.UpdatedAt)
	}

	// An agent/webhook writes concurrently (no guard).
	agent := patchItem(t, c, wi.ID, map[string]any{
		"fields_patch": map[string]any{"combine_branch": "feat/agent"},
	}, http.StatusOK)

	// A UI save based on the older snapshot is refused with 409 and
	// changes nothing.
	patchItem(t, c, wi.ID, map[string]any{
		"title": "stale", "fields": map[string]any{}, "expected_updated_at": first.UpdatedAt,
	}, http.StatusConflict)
	after := getItem(t, c, wi.ID)
	if after.Title != "UI save" || after.Fields["combine_branch"] != "feat/agent" || after.UpdatedAt != agent.UpdatedAt {
		t.Fatalf("stale save mutated item: %+v", after)
	}

	// Saving against the fresh snapshot works.
	patchItem(t, c, wi.ID, map[string]any{
		"title": "fresh", "expected_updated_at": after.UpdatedAt,
	}, http.StatusOK)
}

type uiConfigResource struct {
	ID       string          `json:"id"`
	UIConfig json.RawMessage `json:"ui_config"`
}

func assertUIConfig(t *testing.T, label string, got json.RawMessage, want any) {
	t.Helper()
	var g any
	if len(got) > 0 {
		if err := json.Unmarshal(got, &g); err != nil {
			t.Fatalf("%s: bad ui_config %q: %v", label, got, err)
		}
	}
	if !reflect.DeepEqual(g, want) {
		t.Fatalf("%s: ui_config = %s, want %v", label, got, want)
	}
}

func TestUIConfig_TemplatesAndInstances(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)
	c := authedClient(t, env)

	cfg := map[string]any{"views": []any{map[string]any{"id": "board", "columns": []any{"a"}}}}
	cfg2 := map[string]any{"anything": "goes"}

	for _, kind := range []struct {
		name, base string
		create     map[string]any
	}{
		{"template", "/v1/templates", map[string]any{"name": "UI tpl"}},
		{"instance", "/v1/instances", nil},
	} {
		t.Run(kind.name, func(t *testing.T) {
			create := kind.create
			if create == nil {
				create = map[string]any{"template_id": seedThreeStepTemplate(t, c), "team_id": "team-U", "name": "ui-inst"}
			}

			// Non-object values are rejected on create.
			for _, bad := range []any{[]any{1}, "str", 3, true} {
				body := map[string]any{"ui_config": bad}
				for k, v := range create {
					body[k] = v
				}
				if status, raw, _ := c.PostJSON(kind.base, body, nil); status != http.StatusUnprocessableEntity {
					t.Fatalf("create with ui_config=%v: status=%d body=%s", bad, status, raw)
				}
			}

			body := map[string]any{"ui_config": cfg}
			for k, v := range create {
				body[k] = v
			}
			var created uiConfigResource
			if status, raw, err := c.PostJSON(kind.base, body, &created); err != nil || status != http.StatusCreated {
				t.Fatalf("create: status=%d err=%v body=%s", status, err, raw)
			}
			assertUIConfig(t, "create", created.UIConfig, cfg)

			var got uiConfigResource
			if status, raw, err := c.GetJSON(kind.base+"/"+created.ID, &got); err != nil || status != http.StatusOK {
				t.Fatalf("get: status=%d err=%v body=%s", status, err, raw)
			}
			assertUIConfig(t, "get", got.UIConfig, cfg)

			var list []uiConfigResource
			if status, raw, err := c.GetJSON(kind.base, &list); err != nil || status != http.StatusOK {
				t.Fatalf("list: status=%d err=%v body=%s", status, err, raw)
			}
			found := false
			for _, r := range list {
				if r.ID == created.ID {
					found = true
					assertUIConfig(t, "list", r.UIConfig, cfg)
				}
			}
			if !found {
				t.Fatalf("list missing %s", created.ID)
			}

			// Patch without ui_config leaves it unchanged.
			if status, raw, err := c.PatchJSON(kind.base+"/"+created.ID, map[string]any{"name": "renamed"}, &got); err != nil || status != http.StatusOK {
				t.Fatalf("patch name: status=%d err=%v body=%s", status, err, raw)
			}
			assertUIConfig(t, "patch-omitted", got.UIConfig, cfg)

			// Non-object values are rejected on update without mutation.
			for _, bad := range []any{[]any{}, "x", 1.5, false} {
				if status, raw, _ := c.PatchJSON(kind.base+"/"+created.ID, map[string]any{"ui_config": bad}, nil); status != http.StatusUnprocessableEntity {
					t.Fatalf("patch ui_config=%v: status=%d body=%s", bad, status, raw)
				}
			}

			if status, raw, err := c.PatchJSON(kind.base+"/"+created.ID, map[string]any{"ui_config": cfg2}, &got); err != nil || status != http.StatusOK {
				t.Fatalf("patch replace: status=%d err=%v body=%s", status, err, raw)
			}
			assertUIConfig(t, "patch-replace", got.UIConfig, cfg2)

			if status, raw, err := c.PatchJSON(kind.base+"/"+created.ID, map[string]any{"ui_config": nil}, &got); err != nil || status != http.StatusOK {
				t.Fatalf("patch clear: status=%d err=%v body=%s", status, err, raw)
			}
			assertUIConfig(t, "patch-clear", got.UIConfig, nil)
			if status, raw, err := c.GetJSON(kind.base+"/"+created.ID, &got); err != nil || status != http.StatusOK {
				t.Fatalf("get after clear: status=%d err=%v body=%s", status, err, raw)
			}
			assertUIConfig(t, "get-after-clear", got.UIConfig, nil)
		})
	}
}
