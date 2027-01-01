// SPDX-License-Identifier: Apache-2.0
package hive

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

// Hive's answers as it writes them today and as Proto's wire package does.
var hiveForms = map[string]map[string]string{
	"today": {
		"/v1/agents/a1": `{"ID":"a1","Name":"dev","TeamID":"t1","NexusVMID":"vm1","LeaseExpiresAt":"0001-01-01T00:00:00Z","CreatedAt":"2026-12-01T00:00:00+01:00",
			"UpdatedAt":"2026-12-01T00:00:00Z","Switch":{"enabled":false,"step":"off"},"roles":[{"AgentID":"a1","RoleID":"r1","Priority":0}]}`,
		"/v1/agents": `[{"ID":"a1","Name":"dev","TeamID":"t1","Model":"m","Runtime":"rt","AssignedRole":"r1","CurrentProject":"p",
			"CurrentWorkflowID":"w","LeaseExpiresAt":"2026-12-23T10:00:00Z"},{"ID":"a2","Name":"free","TeamID":"t1","LeaseExpiresAt":"0001-01-01T00:00:00Z"}]`,
		"/v1/agents/claim": `{"ID":"a1","Name":"dev","LeaseExpiresAt":"2026-12-23T10:00:00Z"}`,
		"/v1/roles/r1":     `{"ID":"r1","Name":"developer","ParentID":"r0","builtin":false,"builtin_version":0,"CreatedAt":"2026-12-01T00:00:00Z"}`,
		"/v1/agents/a1/wake-spec": `{"agent_id":"a1","state_drive":"st","secrets_drive_read_only":false,"drives":null,"shares":["s"],"cores":2,
			"memory_gib":4,"tags":["agent"],"env":{"A":"b"},"max_idle_minutes":0,"created_at":"2026-12-19T00:00:00Z"}`,
		"/v1/agents/a1/wake": `{"status":"waking","agent_id":"a1","nexus_vm_id":"vm1","recreated":false,"retry_after_seconds":0,"error":""}`,
		"/v1/auto-switch/agents": `{"agents":[{"id":"a1","name":"dev","account":"x","model":"m","switching":false,"off_list":false,
			"accounts":[{"account":"x","model":"m","usable":true,"reason":"already on it"},{"account":"y","model":"","usable":false,"reason":"no key"}]}]}`,
		"/v1/memory/review":               `{"level":"agent","owner_id":"a1","owner_name":"","documents":[],"unreadable":0}`,
		"/v1/auto-switch":                 `{"id":"rol_1"}`,
		"/v1/account-rollouts/rol_1":      `{"id":"rol_1","state":"running","switched":0,"total":2,"agents":[],"finished_at":null}`,
		"/v1/directory/principals":        `{"etag":"e","principals":[{"kind":"user","principal":"s","username":"kaz","display_name":"","teams":[],"is_lead":false}]}`,
		"/v1/profiles/resolve-candidates": `{"agent_id":"a1","canonical_model":"m","strategy":"","candidates":[{"id":"c","tier":"overflow","credential_source":"","allot":{"provider":"p","account":"a","group":""},"profile":{"runtime":"rt","model":"m"}}]}`,
	},
	"wire": {
		"/v1/agents/a1": `{"id":"a1","name":"dev","team_id":"t1","nexus_vm_id":"vm1","created_at":"2026-11-30T23:00:00Z","switch":{"step":"off"},"roles":[{"agent_id":"a1","role_id":"r1"}]}`,
		"/v1/agents": `{"agents":[{"id":"a1","name":"dev","team_id":"t1","model":"m","runtime":"rt","assigned_role":"r1","current_project":"p",
			"current_workflow_id":"w","lease_expires_at":"2026-12-23T10:00:00Z"},{"id":"a2","name":"free","team_id":"t1"}]}`,
		"/v1/agents/claim":        `{"id":"a1","name":"dev","lease_expires_at":"2026-12-23T10:00:00Z"}`,
		"/v1/roles/r1":            `{"id":"r1","name":"developer","parent_id":"r0"}`,
		"/v1/agents/a1/wake-spec": `{"agent_id":"a1","state_drive":"st","shares":["s"],"cores":2,"memory_gib":4,"tags":["agent"],"env":{"A":"b"}}`,
		"/v1/agents/a1/wake":      `{"status":"waking","agent_id":"a1","nexus_vm_id":"vm1","recreated":false}`,
		"/v1/auto-switch/agents": `{"agents":[{"id":"a1","name":"dev","account":"x","model":"m",
			"accounts":[{"account":"x","model":"m","usable":true,"reason":"already on it"},{"account":"y","usable":false,"reason":"no key"}]}]}`,
		"/v1/memory/review":               `{"level":"agent","owner_id":"a1"}`,
		"/v1/auto-switch":                 `{"id":"rol_1"}`,
		"/v1/account-rollouts/rol_1":      `{"id":"rol_1","state":"running","total":2}`,
		"/v1/directory/principals":        `{"etag":"e","principals":[{"kind":"user","principal":"s","username":"kaz"}]}`,
		"/v1/profiles/resolve-candidates": `{"agent_id":"a1","canonical_model":"m","candidates":[{"id":"c","tier":"overflow","allot":{"provider":"p","account":"a"},"profile":{"runtime":"rt","model":"m"}}]}`,
	},
}

// TestHive_BothForms reads every typed Hive answer in both forms and expects
// the same result.
func TestHive_BothForms(t *testing.T) {
	results := map[string][]any{}
	for form, answers := range hiveForms {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, ok := answers[r.URL.Path]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = io.WriteString(w, body)
		}))
		defer srv.Close()
		cfg := svcclient.Config{BaseURL: srv.URL, Token: "tok"}
		ctx := context.Background()
		add := func(v any, err error) {
			t.Helper()
			if err != nil {
				t.Errorf("%s: %v", form, err)
			}
			results[form] = append(results[form], v)
		}
		a, err := NewWithConfig(cfg)
		if err != nil {
			t.Fatal(err)
		}
		add(a.ResolveAgent(ctx, "a1"))
		add(a.ResolveRole(ctx, "r1"))
		add(a.GetAgentRoles(ctx, "a1"))
		add(a.GetAgentSwitch(ctx, "a1"))
		add(a.GetTeamMembers(ctx, "t1"))
		add(a.ListAgents(ctx, domain.HiveAgentFilter{TeamID: "t1"}))
		add(a.ClaimAgent(ctx, "r1", "p", "w", 60))
		spec, _ := NewWakeSpecClient(cfg)
		add(spec.GetAgentWakeSpec(ctx, "a1"))
		wake, _ := NewWakeClient(cfg)
		add(wake.WakeAgent(ctx, domain.WakeAgentRequest{AgentID: "a1"}))
		sw, _ := NewAutoSwitchClient(cfg)
		add(sw.StartSwitch(ctx, "acct", "m", []string{"a1"}))
		add(sw.SwitchFinished(ctx, "rol_1"))
		add(sw.ListAutoSwitchAgents(ctx))
		dir, _ := NewDirectory(cfg)
		add(dir.ListPrincipals(ctx))
		mem, _ := NewMemoryClient(cfg)
		readable, unreadable, err := mem.AgentMemory(ctx, "a1")
		add([2]int{readable, unreadable}, err)
		cand, _ := NewCandidateClient(cfg)
		set, err := cand.ResolveCandidates(ctx, domain.CandidateRequest{Agent: "a1"})
		if err == nil {
			set.Candidates[0].Raw = nil // kept as sent, so it differs
		}
		add(set, err)
		hasVM, err := spec.HasAgentVM(ctx, "a1")
		add(hasVM, err)
		if !hasVM {
			t.Errorf("%s: no VM", form)
		}
	}
	for i, today := range results["today"] {
		if !reflect.DeepEqual(today, results["wire"][i]) {
			t.Errorf("result %d differs:\ntoday %+v\nwire  %+v", i, today, results["wire"][i])
		}
	}
	list := results["wire"][5].([]domain.HiveAgentRecord)
	if len(list) != 2 || list[0].CurrentWorkflowID != "w" || list[0].LeaseExpiresAt == nil || list[1].LeaseExpiresAt != nil {
		t.Errorf("agents = %+v", list)
	}
	if ag := results["wire"][0].(*domain.IdentityAgent); ag.TeamID != "t1" || len(ag.Roles) != 1 || ag.Roles[0].ID != "r1" {
		t.Errorf("agent = %+v", ag)
	}
}
