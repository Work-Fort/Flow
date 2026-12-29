// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestProjectLeadSetup sets up a project with a chosen Lead: vectors
// lead-older-hive-blocked-in-preview, lead-assigned-with-agent,
// lead-older-hive-ignores-assignment and lead-cleanup-same-run.
func TestProjectLeadSetup(t *testing.T) {
	env := harness.NewEnv(t, harness.WithEnvPolicyFile(writePolicy(t, `{"flow": [
		{"project": "*", "principals": ["ann"], "capabilities": ["project:provision"]}]}`)))
	defer env.Cleanup(t)
	env.Hive.SetTeams(harness.HiveTeam{ID: "tm_a", Slug: "a", Members: []harness.HivePrincipal{{Kind: "user", Principal: "person-1", Username: "ann"}}})
	ann := harness.NewClient(env.Daemon.BaseURL(), env.JWKS.SignJWTWithGroups("person-1", "ann", "Ann", nil))

	type plan struct {
		PlanID   string `json:"plan_id"`
		CanStart bool   `json:"can_start"`
		Choices  struct {
			Agents []struct {
				IsProjectLead bool `json:"is_project_lead"`
			} `json:"agents"`
		} `json:"choices"`
		Components []struct {
			ID             string `json:"component_id"`
			Availability   string `json:"availability"`
			BlockedReasons []struct {
				Code string `json:"code"`
			} `json:"blocked_reasons"`
		} `json:"components"`
	}
	makePlan := func() (p plan) {
		t.Helper()
		expect(t, ann, http.StatusCreated, "POST", "/v1/project-plans", map[string]any{"choices": map[string]any{
			"team_id": "tm_a", "display_name": "Orbit", "slug": "orbit",
			"agents": []map[string]any{{"agent_id": "orbit-lead", "name": "orbit-lead", "role_id": "role-lead", "is_project_lead": true}},
		}}, &p)
		if len(p.Choices.Agents) != 1 || !p.Choices.Agents[0].IsProjectLead {
			t.Fatalf("the plan lost the choice: %+v", p)
		}
		return p
	}
	type run struct {
		ID    string `json:"run_id"`
		State string `json:"state"`
		Steps []struct {
			ID    string `json:"step_id"`
			State string `json:"state"`
		} `json:"steps"`
		Retained []any `json:"retained"`
	}
	type answer struct {
		Run run `json:"run"`
	}
	waitFor := func(id, state string) run {
		t.Helper()
		var a answer
		for range 100 {
			expect(t, ann, http.StatusOK, "GET", "/v1/project-provisionings/"+id, nil, &a)
			if a.Run.State == "PROVISIONING_RUN_STATE_"+state {
				return a.Run
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("run = %+v, want %s", a.Run, state)
		return run{}
	}
	start := func(key string) string {
		t.Helper()
		p := makePlan()
		if !p.CanStart {
			t.Fatalf("plan = %+v", p)
		}
		var a answer
		expect(t, ann, http.StatusCreated, "POST", "/v1/project-provisionings", map[string]any{"plan_id": p.PlanID, "client_request_id": key}, &a)
		return a.Run.ID
	}

	// An older Hive.
	p := makePlan()
	i := slices.IndexFunc(p.Components, func(c struct {
		ID             string `json:"component_id"`
		Availability   string `json:"availability"`
		BlockedReasons []struct {
			Code string `json:"code"`
		} `json:"blocked_reasons"`
	}) bool {
		return c.ID == "agent-orbit-lead"
	})
	if c := p.Components[i]; p.CanStart || c.Availability != "COMPONENT_AVAILABILITY_UNSUPPORTED" || len(c.BlockedReasons) != 1 || c.BlockedReasons[0].Code != "project_lead_unsupported" {
		t.Errorf("with an older Hive: %+v", p)
	}
	st, body, err := ann.PostJSON("/v1/project-provisionings", map[string]any{"plan_id": p.PlanID, "client_request_id": "older"}, nil)
	if err != nil || st != http.StatusConflict || len(env.Hive.ProvisioningCalls()) != 0 {
		t.Errorf("start with an older Hive: %d %s %v, calls %v", st, body, err, env.Hive.ProvisioningCalls())
	}

	env.Hive.SetLeadSupport(true, true)
	waitFor(start("good"), "SUCCEEDED")
	calls := env.Hive.ProvisioningCalls()
	i = slices.IndexFunc(calls, func(c harness.HiveProvisioningCall) bool { return c.Path == "/v1/provisioning/agents" })
	if i < 0 || calls[i].Body["is_project_lead"] != true || calls[i].Body["project_id"] != "prj_hive" {
		t.Fatalf("calls = %+v", calls)
	}

	// Announced, but not done: the step fails, and cancelling removes the agent
	// before the project.
	env.Hive.SetLeadSupport(true, false)
	id := start("ignored")
	r := waitFor(id, "PARTIAL")
	for _, s := range r.Steps {
		if want := map[string]string{"project": "SUCCEEDED", "agent-orbit-lead": "FAILED_PERMANENT", "runtime-orbit-lead": "PENDING"}[s.ID]; s.State != "PROVISIONING_STEP_STATE_"+want {
			t.Errorf("step %s is %s, want %s", s.ID, s.State, want)
		}
	}
	from := len(env.Hive.ProvisioningCalls())
	expect(t, ann, http.StatusOK, "POST", "/v1/project-provisionings/"+id+"/cancel", map[string]any{"idempotency_key": "k"}, nil)
	r = waitFor(id, "CANCELLED")
	var removed []string
	for _, c := range env.Hive.ProvisioningCalls()[from:] {
		removed = append(removed, strings.TrimPrefix(c.Path, "/v1/provisioning/"))
	}
	if want := []string{"agents/orbit-lead/conditional-delete", "projects/prj_hive/conditional-delete"}; !slices.Equal(removed, want) || len(r.Retained) != 0 {
		t.Errorf("removed %q, retained %v", removed, r.Retained)
	}
}

// TestProjectLeadMerges merges a pull request under MERGE_POLICY_LEAD_APPROVES as
// agents: only one that Hive lists as a Lead of this project at that moment, and
// nobody while Hive can't say. Vector lead-of-sibling-project-denied, on Flow's
// side.
func TestProjectLeadMerges(t *testing.T) {
	head := strings.Repeat("a", 40)
	repo := harness.NewGitRepo(t, "acme/app")
	git := repo.Handler(t)
	var mu sync.Mutex
	var merges []map[string]any
	var githubURL atomic.Value
	combine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if harness.ServeUpstreamPRsViaGitHub(w, r, func() string { return githubURL.Load().(string) }) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "POST /api/v1/repos/acme/app/upstream/publish":
			_ = json.NewEncoder(w).Encode(map[string]any{"branch": "feat/x", "commit": head, "upstream_branch": "feat/x"})
		case "GET /api/v1/repos/acme/app":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "102", "name": "acme/app", "merge_policy": "MERGE_POLICY_LEAD_APPROVES", "merge_policy_revision": "2"})
		case "POST /api/v1/workflow-actions/merge":
			var in map[string]any
			_ = json.NewDecoder(r.Body).Decode(&in)
			mu.Lock()
			merges = append(merges, in)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"operation": map[string]any{"operation_id": "op", "state": "PROVISIONING_STEP_STATE_SUCCEEDED"}, "merge_sha": strings.Repeat("9", 40)})
		default:
			w.Header().Del("Content-Type")
			git.ServeHTTP(w, r)
		}
	}))
	defer combine.Close()
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/check-runs"):
			_, _ = w.Write([]byte(`{"check_runs":[{"name":"ci","status":"completed","conclusion":"success"}]}`))
		case r.Method+" "+r.URL.Path == "POST /repos/acme/app/pulls", r.Method+" "+r.URL.Path == "GET /repos/acme/app/pulls/7":
			if r.Method == http.MethodPost {
				w.WriteHeader(http.StatusCreated)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "state": "open", "head": map[string]any{"ref": "feat/x", "sha": head}, "base": map[string]any{"ref": "master"}})
		case r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer github.Close()
	githubURL.Store(github.URL)

	env := harness.NewEnv(t, harness.WithEnvPolicyFile(writePolicy(t, `{"flow": [{"project": "*", "principals": ["ann", "orbit-lead", "comet-lead"], "capabilities": [
		"project:write", "project:read", "template:read", "instance:read", "instance:write", "work_item:read", "work_item:write", "work_item:transition", "forge:merge"]},
		{"project": "*", "principals": ["root"], "capabilities": ["policy:super_admin", "bot:manage"]}]}`)),
		harness.WithEnvExtraArgs("--combine-url", combine.URL, "--github-api-url", github.URL))
	defer env.Cleanup(t)
	ann := harness.NewClient(env.Daemon.BaseURL(), env.JWKS.SignJWTWithGroups("person-1", "ann", "Ann", nil))
	root := harness.NewClient(env.Daemon.BaseURL(), env.JWKS.SignJWTWithGroups("person-2", "root", "Root", nil))
	env.Hive.SetPrincipals(harness.HivePrincipal{Kind: "agent", Principal: "orbit-lead", AgentAccessState: harness.AgentActive}, harness.HivePrincipal{Kind: "agent", Principal: "comet-lead", AgentAccessState: harness.AgentActive})
	agent := func(id string) *harness.Client {
		var key struct {
			Plaintext string `json:"plaintext_api_key"`
		}
		expect(t, root, http.StatusCreated, "POST", "/v1/keys", map[string]any{"name": id, "principal": id}, &key)
		return harness.NewClient(env.Daemon.BaseURL(), key.Plaintext)
	}
	orbit, comet := agent("orbit-lead"), agent("comet-lead")

	var project, inst, item struct {
		ID   string `json:"id"`
		Step string `json:"current_step_id"`
	}
	expect(t, ann, http.StatusCreated, "POST", "/v1/projects", map[string]any{"name": "orbit", "channel_name": "#orbit"}, &project)
	expect(t, ann, http.StatusCreated, "POST", "/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "tm_a", "name": "orbit", "project_id": project.ID, "lead": "comet-lead",
		"integration_configs": []map[string]any{
			{"adapter_type": "combine", "config": map[string]any{"repo": "acme/app"}},
			{"adapter_type": "github", "config": map[string]any{"repo": "acme/app", "default_base": "master"}},
		}}, &inst)
	repo.Commit(t, "feat/x", "master", "work")
	expect(t, ann, http.StatusCreated, "POST", "/v1/instances/"+inst.ID+"/items", map[string]any{"title": "X", "assigned_agent_id": "worker", "fields": map[string]any{"combine_branch": "feat/x"}}, &item)
	for _, tr := range []string{"trn_df_start", "trn_df_review", "trn_df_gate"} {
		expect(t, ann, http.StatusOK, "POST", "/v1/items/"+item.ID+"/transition", map[string]any{"transition_id": tr}, nil)
	}
	expect(t, ann, http.StatusOK, "POST", "/v1/items/"+item.ID+"/approve", map[string]any{}, nil)
	expect(t, ann, http.StatusOK, "PUT", "/v1/instances/"+inst.ID+"/merge-policy", map[string]any{"merge_policy": "MERGE_POLICY_LEAD_APPROVES", "expected_revision": "0"}, nil)
	expect(t, ann, http.StatusOK, "PUT", "/v1/instances/"+inst.ID+"/publication-policy", map[string]any{
		"expected_revision": "0", "approval_mode": "PUBLICATION_APPROVAL_MODE_LEAD_REVIEWED", "publish_grant_id": "grant-1", "publish_grant_revision": "2",
		"target": map[string]any{"provider": "github", "upstream_repo_id": "gh-900", "upstream_base_ref": "master", "publishing_account_id": "a1", "visibility": "private"}}, nil)

	teams := func(leads ...string) {
		env.Hive.SetTeams(harness.HiveTeam{ID: "tm_a", Slug: "a", Projects: []harness.HiveProject{
			{ID: project.ID, Name: "orbit", LeadAgentIDs: leads}, {ID: "prj_2", Name: "comet", LeadAgentIDs: []string{"comet-lead"}}}})
	}
	refused := func(who *harness.Client, status int, code string) {
		t.Helper()
		var problem struct {
			Code string `json:"code"`
		}
		st, body, err := who.Do("POST", "/v1/items/"+item.ID+"/transition", map[string]any{"transition_id": "trn_df_merge"}, nil)
		if jerr := json.Unmarshal(body, &problem); err != nil || jerr != nil || st != status || problem.Code != code {
			t.Errorf("merge: %d %s %v, want %d %s", st, body, err, status, code)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(merges) != 0 {
			t.Fatalf("merged: %v", merges)
		}
	}
	teams("orbit-lead")
	refused(comet, http.StatusForbidden, "not_project_lead")
	teams() // disabled, removed, or the project moved: Hive cleared it
	refused(orbit, http.StatusForbidden, "not_project_lead")
	teams("orbit-lead")
	refused(comet, http.StatusForbidden, "not_project_lead") // Flow has seen the Lead of now
	env.Hive.SetTeams()                                      // no directory: the last answer doesn't count
	refused(orbit, http.StatusServiceUnavailable, "project_lead_unknown")
	teams("orbit-lead")
	expect(t, orbit, http.StatusOK, "POST", "/v1/items/"+item.ID+"/transition", map[string]any{"transition_id": "trn_df_merge"}, &item)
	if len(merges) != 1 || merges[0]["context"].(map[string]any)["actor_subject"] != "orbit-lead" || item.Step != "stp_df_done" {
		t.Errorf("merges = %v, item at %s", merges, item.Step)
	}
	if env.Hive.TeamsUnchanged() == 0 {
		t.Error("Flow never asked with If-None-Match")
	}
}
