// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

type keyedObject struct {
	ID  string `json:"id"`
	Key string `json:"key"`
}

// TestObjectKeys_REST checks that projects, vocabularies, templates and
// instances carry a key, derived from the name unless given, and that every
// route naming one of them takes its key as well as its ID.
func TestObjectKeys_REST(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("svc-keys", "flow-keys", "Flow Keys", "service"))

	// Vocabularies seeded by Flow have keys and are found by them.
	var vocs []keyedObject
	if status, _, err := c.GetJSON("/v1/vocabularies", &vocs); err != nil || status != http.StatusOK {
		t.Fatalf("list vocabularies: status=%d err=%v", status, err)
	}
	if len(vocs) == 0 {
		t.Fatal("no vocabularies")
	}
	for _, v := range vocs {
		if v.Key == "" {
			t.Fatalf("vocabulary %s has no key", v.ID)
		}
		var got keyedObject
		if status, _, err := c.GetJSON("/v1/vocabularies/"+v.Key, &got); err != nil || status != http.StatusOK || got.ID != v.ID {
			t.Fatalf("get vocabulary by key %q: status=%d err=%v got=%+v", v.Key, status, err, got)
		}
	}

	// Templates: derived key, then a same-named one gets a suffix.
	var tplA, tplB keyedObject
	if status, body, err := c.PostJSON("/v1/templates", map[string]any{"name": "Keys Flow"}, &tplA); err != nil || status != http.StatusCreated {
		t.Fatalf("create template: status=%d err=%v body=%s", status, err, body)
	}
	if tplA.Key != "keys-flow" {
		t.Errorf("derived template key = %q, want keys-flow", tplA.Key)
	}
	if status, _, err := c.PostJSON("/v1/templates", map[string]any{"name": "keys flow"}, &tplB); err != nil || status != http.StatusCreated {
		t.Fatalf("create template: status=%d err=%v", status, err)
	}
	if tplB.Key != "keys-flow-2" {
		t.Errorf("second template key = %q, want keys-flow-2", tplB.Key)
	}
	// Given keys are checked: taken → 409, malformed → 400.
	if status, _, _ := c.PostJSON("/v1/templates", map[string]any{"name": "x", "key": "keys-flow"}, nil); status != http.StatusConflict {
		t.Errorf("duplicate template key: status=%d, want 409", status)
	}
	if status, _, _ := c.PostJSON("/v1/templates", map[string]any{"name": "x", "key": "Not A Key"}, nil); status != http.StatusBadRequest {
		t.Errorf("invalid template key: status=%d, want 400", status)
	}

	// PATCH by key: rename the key and add steps and a keyed transition.
	var patched keyedObject
	if status, body, err := c.PatchJSON("/v1/templates/keys-flow", map[string]any{
		"key": "keys-sdlc",
		"steps": []map[string]any{
			{"id": "stp_keys_todo", "key": "todo", "name": "To Do", "type": "task", "position": 0},
			{"id": "stp_keys_done", "key": "done", "name": "Done", "type": "task", "position": 1},
		},
		"transitions": []map[string]any{
			{"id": "trn_keys_finish", "key": "finish", "name": "Finish", "from_step_id": "stp_keys_todo", "to_step_id": "stp_keys_done"},
		},
	}, &patched); err != nil || status != http.StatusOK {
		t.Fatalf("patch template by key: status=%d err=%v body=%s", status, err, body)
	}
	if patched.ID != tplA.ID || patched.Key != "keys-sdlc" {
		t.Errorf("patched template = %+v, want id %s key keys-sdlc", patched, tplA.ID)
	}
	if status, _, _ := c.GetJSON("/v1/templates/keys-flow", nil); status != http.StatusNotFound {
		t.Errorf("old template key still found: status=%d", status)
	}
	var byID keyedObject
	if status, _, err := c.GetJSON("/v1/templates/"+tplA.ID, &byID); err != nil || status != http.StatusOK || byID.Key != "keys-sdlc" {
		t.Errorf("get template by ID: status=%d err=%v got=%+v", status, err, byID)
	}

	// Projects: given key; template and vocabulary named by key.
	var prj keyedObject
	if status, body, err := c.PostJSON("/v1/projects", map[string]any{
		"name": "keys-project", "key": "kp", "channel_name": "#keys-project",
		"template_id": "keys-sdlc", "vocabulary_id": vocs[0].Key,
	}, &prj); err != nil || status != http.StatusCreated {
		t.Fatalf("create project: status=%d err=%v body=%s", status, err, body)
	}
	var prjFull struct {
		keyedObject
		TemplateID   string `json:"template_id"`
		VocabularyID string `json:"vocabulary_id"`
	}
	if status, _, err := c.GetJSON("/v1/projects/kp", &prjFull); err != nil || status != http.StatusOK {
		t.Fatalf("get project by key: status=%d err=%v", status, err)
	}
	if prjFull.ID != prj.ID || prjFull.TemplateID != tplA.ID || prjFull.VocabularyID != vocs[0].ID {
		t.Errorf("project = %+v, want id %s, template %s, vocabulary %s", prjFull, prj.ID, tplA.ID, vocs[0].ID)
	}

	// Instances: template and project named by key; key derived.
	var inst struct {
		keyedObject
		TemplateID string `json:"template_id"`
		ProjectID  string `json:"project_id"`
	}
	if status, body, err := c.PostJSON("/v1/instances", map[string]any{
		"template_id": "keys-sdlc", "project_id": "kp", "team_id": "team-keys", "name": "Infra Queue",
	}, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: status=%d err=%v body=%s", status, err, body)
	}
	if inst.Key != "infra-queue" || inst.TemplateID != tplA.ID || inst.ProjectID != prj.ID {
		t.Errorf("instance = %+v, want key infra-queue, template %s, project %s", inst, tplA.ID, prj.ID)
	}
	var projInstances []keyedObject
	if status, _, err := c.GetJSON("/v1/projects/kp/instances", &projInstances); err != nil || status != http.StatusOK ||
		len(projInstances) != 1 || projInstances[0].Key != "infra-queue" {
		t.Errorf("project instances by key: status=%d err=%v got=%+v", status, err, projInstances)
	}

	// Work items in an instance named by key; transition named by key.
	var wi struct {
		ID            string `json:"id"`
		InstanceID    string `json:"instance_id"`
		CurrentStepID string `json:"current_step_id"`
	}
	if status, body, err := c.PostJSON("/v1/instances/infra-queue/items", map[string]any{"title": "keyed"}, &wi); err != nil || status != http.StatusCreated {
		t.Fatalf("create item by instance key: status=%d err=%v body=%s", status, err, body)
	}
	if wi.InstanceID != inst.ID {
		t.Errorf("item instance = %q, want %q", wi.InstanceID, inst.ID)
	}
	var items []struct {
		ID string `json:"id"`
	}
	if status, _, err := c.GetJSON("/v1/instances/infra-queue/items", &items); err != nil || status != http.StatusOK || len(items) != 1 {
		t.Errorf("list items by instance key: status=%d err=%v items=%+v", status, err, items)
	}
	if status, body, err := c.PostJSON("/v1/items/"+wi.ID+"/transition", map[string]any{"transition_id": "finish"}, &wi); err != nil || status != http.StatusOK {
		t.Fatalf("transition by key: status=%d err=%v body=%s", status, err, body)
	}
	if wi.CurrentStepID != "stp_keys_done" {
		t.Errorf("item step after transition by key = %q", wi.CurrentStepID)
	}

	// Rename the instance's key; the old one is gone.
	var renamed keyedObject
	if status, _, err := c.PatchJSON("/v1/instances/infra-queue", map[string]any{"key": "infra"}, &renamed); err != nil || status != http.StatusOK || renamed.Key != "infra" {
		t.Fatalf("patch instance key: status=%d err=%v got=%+v", status, err, renamed)
	}
	if status, _, _ := c.GetJSON("/v1/instances/infra-queue", nil); status != http.StatusNotFound {
		t.Errorf("old instance key still found: status=%d", status)
	}
	if status, _, _ := c.PatchJSON("/v1/instances/infra", map[string]any{"key": "Bad Key"}, nil); status != http.StatusBadRequest {
		t.Errorf("invalid instance key: status=%d, want 400", status)
	}
	if status, _, _ := c.GetJSON("/v1/instances/nope-not-here", nil); status != http.StatusNotFound {
		t.Errorf("unknown key: status=%d, want 404", status)
	}

	// Delete a template by key.
	if status, _, err := c.DeleteJSON("/v1/templates/keys-flow-2"); err != nil || status != http.StatusNoContent {
		t.Errorf("delete template by key: status=%d err=%v", status, err)
	}
}

// TestObjectKeys_MCPAndCLI checks key lookups through MCP tools and the flow CLI.
func TestObjectKeys_MCPAndCLI(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)
	tok := env.Daemon.SignJWT("svc-keys2", "flow-keys2", "Flow Keys 2", "service")
	c := harness.NewClient(env.Daemon.BaseURL(), tok)

	var tpl keyedObject
	if status, _, err := c.PostJSON("/v1/templates", map[string]any{"name": "MCP Keys", "key": "mcp-keys"}, &tpl); err != nil || status != http.StatusCreated {
		t.Fatalf("create template: status=%d err=%v", status, err)
	}
	if status, _, err := c.PatchJSON("/v1/templates/mcp-keys", map[string]any{
		"steps": []map[string]any{
			{"id": "stp_mk_a", "key": "a", "name": "A", "type": "task", "position": 0},
			{"id": "stp_mk_b", "key": "b", "name": "B", "type": "task", "position": 1},
		},
		"transitions": []map[string]any{
			{"id": "trn_mk_ab", "key": "a-to-b", "name": "A to B", "from_step_id": "stp_mk_a", "to_step_id": "stp_mk_b"},
		},
	}, nil); err != nil || status != http.StatusOK {
		t.Fatalf("patch template: status=%d err=%v", status, err)
	}

	mcp := harness.NewMCPClient(env.Daemon.BaseURL()+"/mcp", tok)
	if err := mcp.Initialize(); err != nil {
		t.Fatalf("mcp initialize: %v", err)
	}
	call := func(tool string, args map[string]any, out any) {
		t.Helper()
		text, err := mcp.Call(tool, args)
		if err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
		if err := json.Unmarshal([]byte(text), out); err != nil {
			t.Fatalf("%s: decode %q: %v", tool, text, err)
		}
	}
	var gotTpl keyedObject
	call("get_template", map[string]any{"id": "mcp-keys"}, &gotTpl)
	if gotTpl.ID != tpl.ID || gotTpl.Key != "mcp-keys" {
		t.Errorf("get_template by key = %+v", gotTpl)
	}
	var inst keyedObject
	call("create_instance", map[string]any{"template_id": "mcp-keys", "team_id": "t", "name": "MCP Queue", "key": "mcp-queue"}, &inst)
	if inst.Key != "mcp-queue" {
		t.Errorf("create_instance key = %q", inst.Key)
	}
	var wi struct {
		ID         string `json:"id"`
		InstanceID string `json:"instance_id"`
	}
	call("create_work_item", map[string]any{"instance_id": "mcp-queue", "title": "via mcp"}, &wi)
	if wi.InstanceID != inst.ID {
		t.Errorf("create_work_item instance = %q, want %q", wi.InstanceID, inst.ID)
	}
	var status struct {
		Instance keyedObject `json:"instance"`
	}
	call("get_instance_status", map[string]any{"id": "mcp-queue"}, &status)
	if status.Instance.ID != inst.ID {
		t.Errorf("get_instance_status by key = %+v", status.Instance)
	}

	// CLI: get by key, and transition by key.
	tmp := t.TempDir()
	tokFile := filepath.Join(tmp, "tok")
	if err := os.WriteFile(tokFile, []byte(tok), 0o600); err != nil {
		t.Fatal(err)
	}
	envVars := []string{"FLOW_URL=" + env.Daemon.BaseURL(), "FLOW_TOKEN_FILE=" + tokFile}
	code, out, errOut := runFlowCLI(t, env.Daemon.Binary(), tmp, tmp, envVars, "instances", "get", "mcp-queue", "--json")
	if code != 0 || !strings.Contains(out, inst.ID) {
		t.Fatalf("flow instances get <key>: code=%d stdout=%s stderr=%s", code, out, errOut)
	}
	code, out, errOut = runFlowCLI(t, env.Daemon.Binary(), tmp, tmp, envVars, "templates", "list")
	if code != 0 || !strings.Contains(out, "KEY") || !strings.Contains(out, "mcp-keys") {
		t.Fatalf("flow templates list: code=%d stdout=%s stderr=%s", code, out, errOut)
	}
	code, out, errOut = runFlowCLI(t, env.Daemon.Binary(), tmp, tmp, envVars, "items", "transition", wi.ID, "--transition", "a-to-b", "--json")
	if code != 0 || !strings.Contains(out, "stp_mk_b") {
		t.Fatalf("flow items transition --transition <key>: code=%d stdout=%s stderr=%s", code, out, errOut)
	}
	code, out, errOut = runFlowCLI(t, env.Daemon.Binary(), tmp, tmp, envVars, "instances", "create", "--template", "mcp-keys", "--team", "t", "--name", "CLI Queue", "--key", "cli-queue", "--json")
	if code != 0 || !strings.Contains(out, `"cli-queue"`) {
		t.Fatalf("flow instances create --key: code=%d stdout=%s stderr=%s", code, out, errOut)
	}
}
