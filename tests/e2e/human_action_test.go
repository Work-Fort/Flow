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

// TestHumanAction_InboxRoundTrip creates a human-action item assigned to a
// person and finds it through every inbox surface: GET /v1/items, the action
// summary, the MCP search_work_items tool and `flow items search`; then
// completes it and checks it left the inbox.
func TestHumanAction_InboxRoundTrip(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)
	tok := env.Daemon.SignJWT("usr-kaz", "kaz", "Kaz", "user")
	kaz := harness.NewClient(env.Daemon.BaseURL(), tok)
	agentTok := env.Daemon.SignJWT("svc-req", "requester-agent", "Requester", "service")
	agent := harness.NewClient(env.Daemon.BaseURL(), agentTok)

	var inst struct {
		ID string `json:"id"`
	}
	if status, body, err := agent.PostJSON("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_human_action", "team_id": "t", "name": "asks",
	}, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: %d %s %v", status, body, err)
	}
	var item struct {
		ID            string          `json:"id"`
		CurrentStepID string          `json:"current_step_id"`
		Fields        json.RawMessage `json:"fields"`
	}
	if status, body, err := agent.PostJSON("/v1/instances/"+inst.ID+"/items", map[string]any{
		"title": "Rotate the API key", "assigned_agent_id": "kaz",
		"fields": map[string]any{"instructions": "Rotate it in the console.", "action_urls": []map[string]string{{"label": "Console", "url": "https://example.test"}}},
	}, &item); err != nil || status != http.StatusCreated {
		t.Fatalf("create item: %d %s %v", status, body, err)
	}
	if item.CurrentStepID != "stp_ha_open" || !strings.Contains(string(item.Fields), `"requester":"requester-agent"`) {
		t.Fatalf("item = %+v fields=%s", item, item.Fields)
	}

	var res struct {
		Items []struct {
			ID              string `json:"id"`
			ActionKind      string `json:"action_kind"`
			TemplateKey     string `json:"template_key"`
			Requester       string `json:"requester"`
			ActionURLsCount int    `json:"action_urls_count"`
			Tone            string `json:"tone"`
		} `json:"items"`
		Total int `json:"total"`
	}
	if status, body, err := kaz.GetJSON("/v1/items?needs_my_action=true", &res); err != nil || status != http.StatusOK {
		t.Fatalf("inbox: %d %s %v", status, body, err)
	}
	if res.Total != 1 || len(res.Items) != 1 || res.Items[0].ID != item.ID || res.Items[0].ActionKind != "assigned" ||
		res.Items[0].TemplateKey != "human-action" || res.Items[0].Requester != "requester-agent" ||
		res.Items[0].ActionURLsCount != 1 || res.Items[0].Tone != "warning" {
		t.Fatalf("inbox = %+v", res)
	}
	// The requester's inbox stays empty.
	if status, _, _ := agent.GetJSON("/v1/items?needs_my_action=true", &res); status != http.StatusOK || res.Total != 0 {
		t.Fatalf("requester inbox = %+v", res)
	}

	var sum struct {
		AssignedCount int `json:"assigned_count"`
		ApprovalCount int `json:"approval_count"`
		TotalCount    int `json:"total_count"`
	}
	if status, body, err := kaz.GetJSON("/v1/me/action-summary", &sum); err != nil || status != http.StatusOK ||
		sum.AssignedCount != 1 || sum.ApprovalCount != 0 || sum.TotalCount != 1 {
		t.Fatalf("summary: %d %s %+v", status, body, sum)
	}

	// No Hive in the harness: the principal directory degrades gracefully.
	var principals struct {
		Principals []any `json:"principals"`
		Available  bool  `json:"available"`
	}
	if status, body, err := kaz.GetJSON("/v1/principals", &principals); err != nil || status != http.StatusOK ||
		principals.Available || principals.Principals == nil || len(principals.Principals) != 0 {
		t.Fatalf("principals: %d %s", status, body)
	}

	mcp := harness.NewMCPClient(env.Daemon.BaseURL()+"/mcp", tok)
	if err := mcp.Initialize(); err != nil {
		t.Fatalf("mcp initialize: %v", err)
	}
	text, err := mcp.Call("search_work_items", map[string]any{"needs_my_action": true, "template_id": "human-action"})
	var mcpRes struct {
		Items []struct {
			ID         string `json:"id"`
			ActionKind string `json:"action_kind"`
		} `json:"items"`
		Total int `json:"total"`
	}
	if err != nil || json.Unmarshal([]byte(text), &mcpRes) != nil || mcpRes.Total != 1 || len(mcpRes.Items) != 1 ||
		mcpRes.Items[0].ID != item.ID || mcpRes.Items[0].ActionKind != "assigned" {
		t.Fatalf("search_work_items = %s, %v", text, err)
	}

	dir := t.TempDir()
	tokFile := filepath.Join(dir, "tok")
	if err := os.WriteFile(tokFile, []byte(tok), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runFlowCLI(t, env.Daemon.Binary(), dir, filepath.Join(dir, "xdg"),
		[]string{"FLOW_URL=" + env.Daemon.BaseURL(), "FLOW_TOKEN_FILE=" + tokFile}, "items", "search", "--needs-my-action")
	if code != 0 || !strings.Contains(out, item.ID) || !strings.Contains(out, "1 of 1 items") {
		t.Fatalf("flow items search: %d %s %s", code, out, errOut)
	}
	code, out, errOut = runFlowCLI(t, env.Daemon.Binary(), dir, filepath.Join(dir, "xdg"),
		[]string{"FLOW_URL=" + env.Daemon.BaseURL(), "FLOW_TOKEN_FILE=" + tokFile}, "items", "inbox", "--json")
	if code != 0 || !strings.Contains(out, `"total"`) || !strings.Contains(out, item.ID) {
		t.Fatalf("flow items inbox --json: %d %s %s", code, out, errOut)
	}

	if status, body, err := kaz.PostJSON("/v1/items/"+item.ID+"/transition", map[string]any{
		"transition_id": "complete", "reason": "rotated",
	}, nil); err != nil || status != http.StatusOK {
		t.Fatalf("complete: %d %s %v", status, body, err)
	}
	if status, _, _ := kaz.GetJSON("/v1/items?needs_my_action=true", &res); status != http.StatusOK || res.Total != 0 {
		t.Fatalf("inbox after complete = %+v", res)
	}
	if status, _, _ := kaz.GetJSON("/v1/items?assignee=me&state=closed", &res); status != http.StatusOK || res.Total != 1 {
		t.Fatalf("closed = %+v", res)
	}
}
