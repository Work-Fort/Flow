// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// actionCall is a call of one of Combine's workflow actions.
type actionCall struct {
	Action  string
	Context struct {
		ActorIssuer  string `json:"actor_issuer"`
		ActorSubject string `json:"actor_subject"`
		ActorKind    string `json:"actor_kind"`
	} `json:"context"`
}

// TestAgentActsThroughCombine publishes and merges as a Lead: Combine gets the
// issuer for agents and the Hive agent ID, the same for a key and a certificate.
// Vectors lead-publishes-as-lead, merge-human-only-background-lead,
// agent-credential-restrictions-refused, agent-identity-not-inferred and
// agent-issuer-no-fallback.
func TestAgentActsThroughCombine(t *testing.T) {
	const agents, suffix = "urn:workfort:hive:agents", ".agents.example.internal"
	repo := harness.NewGitRepo(t, "acme/app")
	repo.Branch(t, "feat/x", true)
	gitHandler := repo.Handler(t)

	var mu sync.Mutex
	var calls []actionCall
	var otherWrites []string // on GitHub, or without a context in Combine
	var sha string
	var refuseMerge atomic.Bool
	var githubURL atomic.Value
	answer := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	combineSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if action, ok := strings.CutPrefix(r.URL.Path, "/api/v1/workflow-actions/"); ok {
			c := actionCall{Action: action}
			body, _ := io.ReadAll(r.Body)
			if err := json.Unmarshal(body, &c); err != nil {
				t.Errorf("%s: %v", action, err)
			}
			mu.Lock()
			calls = append(calls, c)
			mu.Unlock()
			op := map[string]any{"operation_id": "op-" + action, "state": "PROVISIONING_STEP_STATE_SUCCEEDED"}
			switch {
			case action == "merge" && refuseMerge.Load():
				answer(w, http.StatusForbidden, map[string]any{"code": "PROVISIONING_ERROR_CODE_DELEGATION_DENIED", "message": "unknown actor issuer"})
			case action == "merge":
				answer(w, http.StatusOK, map[string]any{"operation": op, "merge_sha": strings.Repeat("d", 40)})
			case action == "upstream-pull-requests":
				answer(w, http.StatusOK, map[string]any{"operation": op, "pull_request": map[string]any{"provider": "github", "upstream_repo_id": "gh-900", "pr_number": "42"}})
			default:
				answer(w, http.StatusOK, map[string]any{"operation": op})
			}
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/acme/app" {
			answer(w, http.StatusOK, map[string]any{"id": "102", "name": "acme/app", "merge_policy_revision": "2"})
			return
		}
		if r.Method != http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/") {
			mu.Lock()
			otherWrites = append(otherWrites, r.Method+" "+r.URL.Path)
			mu.Unlock()
		}
		if harness.ServeUpstreamPRsViaGitHub(w, r, func() string { return githubURL.Load().(string) }) {
			return
		}
		gitHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(combineSrv.Close)
	githubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch path := strings.TrimPrefix(r.URL.Path, "/repos/acme/app/"); {
		case r.Method != http.MethodGet:
			otherWrites = append(otherWrites, r.Method+" "+r.URL.Path)
			w.WriteHeader(http.StatusForbidden)
		case path == "pulls/42":
			answer(w, http.StatusOK, map[string]any{"number": 42, "state": "open",
				"head": map[string]any{"ref": "feat/x", "sha": sha}, "base": map[string]any{"ref": "master", "sha": strings.Repeat("c", 40)}})
		case strings.HasSuffix(path, "/check-runs"):
			_, _ = w.Write([]byte(`{"check_runs":[{"name":"ci","status":"completed","conclusion":"success"}]}`))
		case strings.HasSuffix(path, "/status"), path == "actions/runs":
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(githubSrv.Close)
	githubURL.Store(githubSrv.URL)

	dir := t.TempDir()
	caCert, caKey, caPath := writeE2ETestCA(t, dir, "root")
	srvCert, srvKey := writeE2ESignedCert(t, dir, "srv", caCert, caKey, "127.0.0.1", []string{"localhost"}, []net.IP{net.ParseIP("127.0.0.1")}, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth})
	env := harness.NewEnv(t, harness.WithEnvExtraArgs("--combine-url", combineSrv.URL, "--github-api-url", githubSrv.URL),
		harness.WithEnvMTLS(harness.MTLSOpts{CertFile: srvCert, KeyFile: srvKey, ClientCAFile: caPath, SANSuffix: suffix}))
	t.Cleanup(func() { env.Cleanup(t) })
	// Somebody's login is spelled like the ID of the agent lead-2.
	lead1 := harness.HivePrincipal{Kind: "agent", Principal: "lead-1", Username: "lead", AgentAccessState: harness.AgentActive}
	lead2 := harness.HivePrincipal{Kind: "agent", Principal: "lead-2", AgentAccessState: harness.AgentActive}
	person2 := harness.HivePrincipal{Kind: "user", Principal: "usr-2", Username: "lead-2"}
	env.Hive.SetPrincipals(lead1, lead2, person2)

	person := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-1", "ann", "Ann", "user"))
	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	cert := func(name string) *harness.Client {
		certFile, keyFile := writeE2ESignedCert(t, dir, name, caCert, caKey, "ignored", []string{name + suffix}, nil, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth})
		pair, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			t.Fatal(err)
		}
		return harness.NewClientHTTP(env.Daemon.MTLSBaseURL(), &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
			TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{pair}, RootCAs: pool}}})
	}
	var made struct {
		ID string `json:"id"`
	}
	project := func(name string) string {
		expect(t, person, http.StatusCreated, "POST", "/v1/projects", map[string]any{"name": name, "channel_name": "#" + name}, &made)
		return made.ID
	}
	orbit := project("orbit")
	env.Hive.SetTeams(harness.HiveTeam{ID: "team-a", Slug: "eng", Members: []harness.HivePrincipal{lead1, lead2, person2},
		Projects: []harness.HiveProject{{ID: orbit, Name: "orbit", LeadAgentIDs: []string{"lead-1"}}}})
	project("other")
	key := func(principal, project string) *harness.Client {
		var out struct {
			Plaintext string `json:"plaintext_api_key"`
		}
		expect(t, person, http.StatusCreated, "POST", "/v1/keys", map[string]any{"name": principal, "principal": principal, "project": project}, &out)
		return harness.NewClient(env.Daemon.BaseURL(), out.Plaintext)
	}
	leadKey, leadCert := key("lead-1", "orbit"), cert("lead-1")
	restricted, personal, stranger := key("lead-1", "other"), key("lead-2", ""), cert("nobody")

	expect(t, person, http.StatusCreated, "POST", "/v1/templates", map[string]any{"name": "agent-actor"}, &made)
	tpl := made.ID
	hook := func(n int, transition, adapter, action string) map[string]any {
		return map[string]any{"id": fmt.Sprintf("ih_aa_%d", n), "transition_id": transition, "event": "on_transition", "adapter_type": adapter, "action": action}
	}
	expect(t, person, http.StatusOK, "PATCH", "/v1/templates/"+tpl, map[string]any{
		"steps": []map[string]any{
			{"id": "stp_aa_gate", "key": "gate", "name": "Gate", "type": "gate", "position": 0, "approval": map[string]any{"mode": "any", "required_approvers": 1, "approver_role_id": ""}},
			{"id": "stp_aa_pr", "key": "pr", "name": "PR", "type": "task", "position": 1},
			{"id": "stp_aa_done", "key": "done", "name": "Done", "type": "task", "position": 2},
		},
		"transitions": []map[string]any{
			{"id": "trn_aa_publish", "key": "publish", "name": "Publish", "from_step_id": "stp_aa_gate", "to_step_id": "stp_aa_pr"},
			{"id": "trn_aa_merge", "key": "merge", "name": "Merge", "from_step_id": "stp_aa_pr", "to_step_id": "stp_aa_done"},
		},
		"integration_hooks": []map[string]any{hook(1, "trn_aa_publish", "combine", "publish_branch"), hook(2, "trn_aa_publish", "github", "open_pr"),
			hook(3, "trn_aa_merge", "github", "merge_pr")},
	}, nil)
	expect(t, person, http.StatusCreated, "POST", "/v1/instances", map[string]any{
		"template_id": tpl, "team_id": "team-a", "name": "orbit", "project_id": orbit, "lead": "lead-1",
		"integration_configs": []map[string]any{
			{"adapter_type": "combine", "config": map[string]any{"repo": "acme/app"}},
			{"adapter_type": "github", "config": map[string]any{"repo": "acme/app", "default_base": "master"}},
		},
	}, &made)
	inst := made.ID
	mergePolicy := func(policy, revision string) {
		t.Helper()
		expect(t, person, http.StatusOK, "PUT", "/v1/instances/"+inst+"/merge-policy", map[string]any{"merge_policy": policy, "expected_revision": revision}, nil)
	}
	mergePolicy("MERGE_POLICY_LEAD_APPROVES", "0")
	expect(t, person, http.StatusOK, "PUT", "/v1/instances/"+inst+"/publication-policy", map[string]any{
		"approval_mode": "PUBLICATION_APPROVAL_MODE_LEAD_REVIEWED", "expected_revision": "0", "publish_grant_id": "grant-1", "publish_grant_revision": "2",
		"target": map[string]any{"provider": "github", "upstream_repo_id": "gh-900", "upstream_base_ref": "master", "publishing_account_id": "a1", "visibility": "public"},
	}, nil)
	expect(t, person, http.StatusCreated, "POST", "/v1/instances/"+inst+"/items", map[string]any{"title": "Change",
		"fields": map[string]any{"combine_branch": "feat/x", "pr_title": "Fix the parser"}}, &made)
	item := "/v1/items/" + made.ID

	refused := func(name string, c *harness.Client, path string, body map[string]any, code string) {
		t.Helper()
		mu.Lock()
		before := len(calls)
		mu.Unlock()
		status, raw, err := c.PostJSON(item+path, body, nil)
		var problem struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(raw, &problem)
		if err != nil || status != http.StatusForbidden || problem.Code != code {
			t.Errorf("%s: %d %s %v, want 403 %s", name, status, raw, err, code)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(calls) != before {
			t.Errorf("%s: Combine was called: %+v", name, calls[before:])
		}
	}
	asLead := map[string]any{"transition_id": "trn_aa_merge", "actor_agent_id": "lead-1"}

	forged := env.JWKS.SignClaims(map[string]any{"iss": agents, "sub": "lead-1", "aud": "flow"})
	if status, raw, err := harness.NewClient(env.Daemon.BaseURL(), forged).GetJSON(item, nil); err != nil || status != http.StatusUnauthorized {
		t.Errorf("a token with the agents' issuer: %d %s %v", status, raw, err)
	}

	approve := map[string]any{"agent_id": "lead-1"}
	refused("publish with a key for another project", restricted, "/approve", approve, "credential_restricted")
	refused("publish with a personal key", personal, "/approve", approve, "missing_right")
	expect(t, leadKey, http.StatusOK, "POST", item+"/approve", map[string]any{}, nil)

	var published struct {
		Approval struct {
			HeadSHA string `json:"head_sha"`
			Issuer  string `json:"approved_by_issuer"`
			Subject string `json:"approved_by_subject"`
			Kind    string `json:"approved_by_kind"`
		} `json:"approval"`
	}
	expect(t, person, http.StatusOK, "GET", item+"/publication", nil, &published)
	if a := published.Approval; a.Issuer != agents || a.Subject != "lead-1" || a.Kind != "ACTING_PRINCIPAL_KIND_AGENT" {
		t.Errorf("approval = %+v", a)
	}
	mu.Lock()
	sha = published.Approval.HeadSHA
	mu.Unlock()

	refused("merge with a key for another project", restricted, "/transition", asLead, "credential_restricted")
	refused("merge with a personal key", personal, "/transition", asLead, "missing_right")
	refused("merge with a certificate of no agent", stranger, "/transition", asLead, "missing_right")
	mergePolicy("MERGE_POLICY_HUMAN_ONLY", "1")
	refused("merge by a Lead with HUMAN_ONLY", leadCert, "/transition", asLead, "merge_policy_denied")
	mergePolicy("MERGE_POLICY_LEAD_APPROVES", "2")

	// An older Combine doesn't know the issuer: one try, and nothing else.
	refuseMerge.Store(true)
	if status, raw, err := leadCert.PostJSON(item+"/transition", asLead, nil); err != nil || status < 400 || !strings.Contains(string(raw), "unknown actor issuer") {
		t.Errorf("refused by Combine: %d %s %v", status, raw, err)
	}
	refuseMerge.Store(false)
	expect(t, leadCert, http.StatusOK, "POST", item+"/transition", asLead, nil)

	mu.Lock()
	defer mu.Unlock()
	var actions []string
	for _, c := range calls {
		actions = append(actions, c.Action)
		if c.Context.ActorIssuer != agents || c.Context.ActorSubject != "lead-1" || c.Context.ActorKind != "ACTING_PRINCIPAL_KIND_AGENT" {
			t.Errorf("%s as %+v", c.Action, c.Context)
		}
	}
	if got := strings.Join(actions, " "); got != "publish-branch upstream-pull-requests merge merge" {
		t.Errorf("actions = %s", got)
	}
	if len(otherWrites) != 0 {
		t.Errorf("written without an actor: %v", otherWrites)
	}
}
