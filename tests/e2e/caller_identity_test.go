// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestCallerIdentity covers who guards, approver roles and the history take for
// the actor, over REST, MCP and the CLI: the signed-in caller, whatever actor or
// role the request names. Rules keep acting under their own name.
func TestCallerIdentity(t *testing.T) {
	env := harness.NewEnv(t)
	t.Cleanup(func() { env.Cleanup(t) })
	agent := func(id string, roles ...string) harness.HiveAgentWithRoles {
		a := harness.HiveAgentWithRoles{HiveAgent: harness.HiveAgent{ID: id, Name: id}}
		for _, r := range roles {
			a.Roles = append(a.Roles, harness.HiveRoleAssignment{AgentID: id, RoleID: r})
		}
		return a
	}
	env.Hive.AddAgent(agent("lead", "publisher"))
	env.Hive.AddAgent(agent("dev", "developer"))

	dir := t.TempDir()
	type user struct {
		rest *harness.Client
		mcp  *harness.MCPClient
		cli  func(args ...string) (int, string, string)
	}
	signIn := func(name string) user {
		t.Helper()
		token := env.Daemon.SignJWT("usr-"+name, name, name, "user")
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, []byte(token), 0o600); err != nil {
			t.Fatal(err)
		}
		u := user{rest: harness.NewClient(env.Daemon.BaseURL(), token), mcp: harness.NewMCPClient(env.Daemon.BaseURL()+"/mcp", token)}
		if err := u.mcp.Initialize(); err != nil {
			t.Fatal(err)
		}
		u.cli = func(args ...string) (int, string, string) {
			return runFlowCLI(t, env.Daemon.Binary(), dir, filepath.Join(dir, "xdg"),
				[]string{"FLOW_URL=" + env.Daemon.BaseURL(), "FLOW_TOKEN_FILE=" + file}, args...)
		}
		return u
	}
	lead, dev := signIn("lead"), signIn("dev")

	ok := func(what string, want int) func(int, []byte, error) {
		return func(status int, body []byte, err error) {
			t.Helper()
			if err != nil || status != want {
				t.Fatalf("%s: status=%d body=%s err=%v", what, status, body, err)
			}
		}
	}
	var tpl, inst struct {
		ID string `json:"id"`
	}
	ok("create template", http.StatusCreated)(lead.rest.PostJSON("/v1/templates", map[string]any{"name": "Guarded"}, &tpl))
	ok("patch template", http.StatusOK)(lead.rest.PatchJSON("/v1/templates/"+tpl.ID, map[string]any{
		"steps": []map[string]any{
			{"id": "stp_ci_todo", "key": "todo", "name": "Todo", "type": "task", "position": 0},
			{"id": "stp_ci_named", "key": "named", "name": "Named", "type": "task", "position": 1},
			{"id": "stp_ci_gate", "key": "gate", "name": "Gate", "type": "gate", "position": 2,
				"approval": map[string]any{"mode": "any", "required_approvers": 1, "approver_role_id": ""}},
			{"id": "stp_ci_done", "key": "done", "name": "Done", "type": "task", "position": 3},
		},
		"transitions": []map[string]any{
			{"id": "trn_ci_name", "key": "by_name", "name": "By name", "from_step_id": "stp_ci_todo", "to_step_id": "stp_ci_named",
				"guard": `actor.agent_id in ["lead"]`},
			{"id": "trn_ci_role", "key": "by_role", "name": "By role", "from_step_id": "stp_ci_named", "to_step_id": "stp_ci_gate",
				"guard": `actor.role_id == "publisher"`},
			{"id": "trn_ci_approve", "key": "approve", "name": "Approve", "from_step_id": "stp_ci_gate", "to_step_id": "stp_ci_done"},
			{"id": "trn_ci_rule", "key": "by_rule", "name": "By rule", "from_step_id": "stp_ci_todo", "to_step_id": "stp_ci_done",
				"guard": `actor.agent_id == "system:instance:caller"`},
		},
	}, nil))
	ok("create instance", http.StatusCreated)(lead.rest.PostJSON("/v1/instances", map[string]any{
		"template_id": tpl.ID, "team_id": "t", "key": "caller", "name": "Caller",
		"rules": []map[string]any{{"key": "auto", "on": "item.created", "when": `item.title == "auto"`,
			"do": []map[string]any{{"transition": map[string]any{"item": "source", "transition": "by_rule"}}}}},
	}, &inst))
	newItem := func(title string) string {
		t.Helper()
		var item struct {
			ID string `json:"id"`
		}
		ok("create item", http.StatusCreated)(lead.rest.PostJSON("/v1/instances/"+inst.ID+"/items", map[string]any{"title": title}, &item))
		return item.ID
	}
	type record struct {
		TransitionID string `json:"transition_id"`
		TriggeredBy  string `json:"triggered_by"`
		AgentID      string `json:"agent_id"`
		OnBehalfOf   string `json:"on_behalf_of"`
	}
	list := func(id, what string) []record {
		t.Helper()
		var out []record
		ok(what, http.StatusOK)(lead.rest.GetJSON("/v1/items/"+id+"/"+what, &out))
		return out
	}
	// refused tries a transition as dev over all three interfaces.
	refused := func(id, transition, actor, role string) {
		t.Helper()
		before := len(list(id, "history"))
		args := map[string]any{"transition_id": transition, "actor_agent_id": actor, "actor_role_id": role}
		if status, body, _ := dev.rest.PostJSON("/v1/items/"+id+"/transition", args, nil); status != http.StatusUnprocessableEntity {
			t.Errorf("REST %s naming %q %q: %d %s, want 422", transition, actor, role, status, body)
		}
		args["id"] = id
		if _, err := dev.mcp.Call("transition_work_item", args); err == nil || !strings.Contains(err.Error(), "guard") {
			t.Errorf("MCP %s naming %q %q: %v, want a guard refusal", transition, actor, role, err)
		}
		if code, _, errOut := dev.cli("items", "transition", id, "--transition", transition, "--agent-id", actor, "--role-id", role); code == 0 || !strings.Contains(errOut, "guard") {
			t.Errorf("CLI %s naming %q %q: code=%d %s, want a guard refusal", transition, actor, role, code, errOut)
		}
		if n := len(list(id, "history")); n != before {
			t.Fatalf("a refused %s moved the item", transition)
		}
	}

	// Each interface moves one item all the way as the lead.
	for _, via := range []string{"REST", "MCP", "CLI"} {
		move := func(id, transition, actor, role string) {
			t.Helper()
			args := map[string]any{"transition_id": transition, "actor_agent_id": actor, "actor_role_id": role}
			switch via {
			case "REST":
				ok(via+" "+transition, http.StatusOK)(lead.rest.PostJSON("/v1/items/"+id+"/transition", args, nil))
			case "MCP":
				args["id"] = id
				if _, err := lead.mcp.Call("transition_work_item", args); err != nil {
					t.Fatalf("MCP %s: %v", transition, err)
				}
			case "CLI":
				if code, _, errOut := lead.cli("items", "transition", id, "--transition", transition, "--agent-id", actor, "--role-id", role); code != 0 {
					t.Fatalf("CLI %s: %s", transition, errOut)
				}
			}
		}
		id := newItem(via)
		if via == "REST" {
			refused(id, "by_name", "lead", "")
		}
		move(id, "by_name", "lead", "")
		if via == "REST" {
			refused(id, "by_role", "dev", "publisher")
			refused(id, "by_role", "lead", "publisher")
		}
		move(id, "by_role", "dev", "publisher")
		switch via {
		case "REST":
			ok("approve", http.StatusOK)(lead.rest.PostJSON("/v1/items/"+id+"/approve", map[string]any{"agent_id": "kaz"}, nil))
		case "MCP":
			if _, err := lead.mcp.Call("approve_work_item", map[string]any{"id": id, "agent_id": "kaz"}); err != nil {
				t.Fatal(err)
			}
		case "CLI":
			if code, _, errOut := lead.cli("approve", id, "--agent-id", "kaz"); code != 0 {
				t.Fatalf("approve: %s", errOut)
			}
		}
		hist := list(id, "history")
		want := []record{
			{TransitionID: "trn_ci_name", TriggeredBy: "lead"},
			{TransitionID: "trn_ci_role", TriggeredBy: "lead", OnBehalfOf: "dev"},
			{TransitionID: "trn_ci_approve", TriggeredBy: "lead", OnBehalfOf: "kaz"},
		}
		if len(hist) != len(want) {
			t.Fatalf("%s history = %+v", via, hist)
		}
		for i := range want {
			if hist[i] != want[i] {
				t.Errorf("%s history[%d] = %+v, want %+v", via, i, hist[i], want[i])
			}
		}
		if a := list(id, "approvals"); len(a) != 1 || a[0].AgentID != "lead" || a[0].OnBehalfOf != "kaz" {
			t.Errorf("%s approvals = %+v", via, a)
		}
		if via == "CLI" {
			if _, out, _ := lead.cli("items", "history", id); !strings.Contains(out, "lead (on behalf of dev)") {
				t.Errorf("CLI history = %s", out)
			}
		}
	}

	// The caller's other name, their subject, is not someone else.
	id := newItem("subject")
	ok("by subject", http.StatusOK)(lead.rest.PostJSON("/v1/items/"+id+"/transition", map[string]any{"transition_id": "by_name", "actor_agent_id": "usr-lead"}, nil))
	if h := list(id, "history"); len(h) != 1 || h[0].TriggeredBy != "lead" || h[0].OnBehalfOf != "" {
		t.Errorf("history = %+v", h)
	}

	// Nobody can name the rule's actor, and the rule itself still passes.
	refused(newItem("manual"), "by_rule", "system:instance:caller", "")
	auto := newItem("auto")
	eventually(t, "the rule's transition", func() bool {
		h := list(auto, "history")
		return len(h) == 1 && h[0].TriggeredBy == "system:instance:caller"
	})
}

// TestCallerIdentity_Requester covers items whose requester may not approve
// them: the requester is the caller who created the item, and stays it.
func TestCallerIdentity_Requester(t *testing.T) {
	env := harness.NewEnv(t)
	t.Cleanup(func() { env.Cleanup(t) })
	signIn := func(name string) *harness.Client {
		return harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-"+name, name, name, "user"))
	}
	dev, lead := signIn("dev"), signIn("lead")
	check := func(what string, want int) func(int, []byte, error) {
		return func(status int, body []byte, err error) {
			t.Helper()
			if status != want {
				t.Fatalf("%s: status=%d body=%s err=%v, want %d", what, status, body, err, want)
			}
		}
	}
	var tpl, inst struct {
		ID string `json:"id"`
	}
	var item struct {
		ID     string         `json:"id"`
		Fields map[string]any `json:"fields"`
	}
	check("create template", http.StatusCreated)(lead.PostJSON("/v1/templates", map[string]any{"name": "Four eyes"}, &tpl))
	check("patch template", http.StatusOK)(lead.PatchJSON("/v1/templates/"+tpl.ID, map[string]any{
		"steps": []map[string]any{
			{"id": "stp_rq_gate", "key": "gate", "name": "Gate", "type": "gate", "position": 0,
				"approval": map[string]any{"mode": "any", "required_approvers": 1, "approver_role_id": "", "no_self_approval": true}},
			{"id": "stp_rq_done", "key": "done", "name": "Done", "type": "task", "position": 1},
		},
		"transitions": []map[string]any{
			{"id": "trn_rq_approve", "key": "approve", "name": "Approve", "from_step_id": "stp_rq_gate", "to_step_id": "stp_rq_done"},
		},
	}, nil))
	check("create instance", http.StatusCreated)(lead.PostJSON("/v1/instances", map[string]any{"template_id": tpl.ID, "team_id": "t", "name": "Four eyes"}, &inst))
	check("create item", http.StatusCreated)(dev.PostJSON("/v1/instances/"+inst.ID+"/items", map[string]any{
		"title": "x", "fields": map[string]any{"requester": "lead"}}, &item))
	if item.Fields["requester"] != "dev" || item.Fields["on_behalf_of"] != "lead" {
		t.Fatalf("fields = %v", item.Fields)
	}
	path := "/v1/items/" + item.ID
	check("change requester", http.StatusForbidden)(dev.PatchJSON(path, map[string]any{"fields_patch": map[string]any{"requester": "lead"}}, nil))
	check("remove requester", http.StatusForbidden)(dev.PatchJSON(path, map[string]any{"fields_patch": map[string]any{"requester": nil}}, nil))
	check("replace fields", http.StatusForbidden)(dev.PatchJSON(path, map[string]any{"fields": map[string]any{"a": 1}}, nil))
	check("other field", http.StatusOK)(dev.PatchJSON(path, map[string]any{"fields_patch": map[string]any{"a": 1}}, nil))
	check("same requester", http.StatusOK)(dev.PatchJSON(path, map[string]any{"fields": map[string]any{"requester": "dev"}}, nil))
	check("own approval", http.StatusForbidden)(dev.PostJSON(path+"/approve", map[string]any{"agent_id": "lead"}, nil))
	check("approval", http.StatusOK)(lead.PostJSON(path+"/approve", map[string]any{}, nil))
}
