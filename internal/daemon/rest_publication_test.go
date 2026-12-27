// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/publication"
)

func TestPublicationRoutes(t *testing.T) {
	e := newActionEnv(t, nil)
	path := filepath.Join(t.TempDir(), "permissions.hujson")
	if err := os.WriteFile(path, []byte(`{"flow": [
		{"project": "alpha", "principals": ["ann", "agent"], "capabilities": ["work_item:read", "instance:read", "instance:write"]},
		{"project": "alpha", "principals": ["bob"], "capabilities": ["work_item:read", "instance:read"]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	pol, err := policy.NewReloader(t.Context(), path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pol.Close)
	registerPublicationRoutes(e.mux, e.store, NewAuthzService(e.store, pol), publication.New(e.store, nil, nil))

	const iss = "https://id.example.test"
	ann := flowauth.Identity{Issuer: iss, Subject: "person-1", Username: "ann", AuthMethod: "oidc"}
	bob := flowauth.Identity{Issuer: iss, Subject: "person-2", Username: "bob", AuthMethod: "oidc"}
	agent := flowauth.Identity{Issuer: iss, Subject: "agent-1", Username: "agent", AuthMethod: "oidc", Agent: true}
	key := flowauth.Identity{Subject: "ann", Username: "ann", AuthMethod: "key"}
	const (
		pub    = "/v1/instances/ins_rev/publication-policy"
		merge  = "/v1/instances/ins_rev/merge-policy"
		target = `"target":{"provider":"github","upstream_repo_id":"gh-900","upstream_base_ref":"main","publishing_account_id":"a1","visibility":"public","fork_repo_id":"gh-901","fork_visibility":"public"`
		grant  = `"publish_grant_id":"grant-1","publish_grant_revision":"2"`
		lead   = `"approval_mode":"PUBLICATION_APPROVAL_MODE_LEAD_REVIEWED"`
		invent = "PROVISIONING_ERROR_CODE_INVALID_CONTEXT"
		stale  = "PROVISIONING_ERROR_CODE_POLICY_REVISION_STALE"
		denied = "PROVISIONING_ERROR_CODE_DELEGATION_DENIED"
	)
	for _, s := range []struct {
		name         string
		id           *flowauth.Identity
		method, path string
		body         string
		status       int
		has          []string
	}{
		{"default", &bob, "GET", pub, "", 200, []string{"HUMAN_EACH_CHANGE"}},
		{"no merge policy", &bob, "GET", merge, "", 200, nil},
		{"stranger reads", &flowauth.Identity{Subject: "eve", AuthMethod: "oidc"}, "GET", pub, "", 403, []string{denied}},
		{"nobody reads", nil, "GET", merge, "", 403, nil},
		{"unknown instance", &ann, "PUT", "/v1/instances/ins_none/merge-policy", `{}`, 403, nil},
		{"agent changes", &agent, "PUT", merge, `{"merge_policy":"MERGE_POLICY_LEAD_APPROVES","expected_revision":"0"}`, 403, []string{denied}},
		{"key changes", &key, "PUT", merge, `{"merge_policy":"MERGE_POLICY_LEAD_APPROVES","expected_revision":"0"}`, 403, []string{denied}},
		{"reader changes", &bob, "PUT", merge, `{"merge_policy":"MERGE_POLICY_LEAD_APPROVES","expected_revision":"0"}`, 403, []string{denied}},
		{"no revision", &ann, "PUT", merge, `{"merge_policy":"MERGE_POLICY_LEAD_APPROVES"}`, 400, []string{invent}},
		{"no policy", &ann, "PUT", merge, `{"expected_revision":"0"}`, 400, []string{invent}},
		{"unknown policy", &ann, "PUT", merge, `{"merge_policy":77,"expected_revision":"0"}`, 400, []string{invent}},
		{"unverified fork", &ann, "PUT", pub, `{"expected_revision":"0",` + lead + `,` + target + `},` + grant + `}`, 400, []string{invent}},
		{"fork without upstream only", &ann, "PUT", pub, `{"expected_revision":"0",` + lead + `,` + target + `,"fork_verified":true},` + grant + `}`, 403, []string{"MERGE_POLICY_DENIED"}},
		{"upstream only", &ann, "PUT", merge, `{"merge_policy":"MERGE_POLICY_UPSTREAM_ONLY","expected_revision":"0"}`, 200, []string{`"revision":"1"`}},
		{"stale", &ann, "PUT", merge, `{"merge_policy":"MERGE_POLICY_UPSTREAM_ONLY","expected_revision":"0"}`, 409, []string{stale}},
		{"consent without a grant", &ann, "PUT", pub, `{"expected_revision":"0",` + lead + `}`, 400, []string{invent}},
		{"unspecified mode", &ann, "PUT", pub, `{"expected_revision":"0"}`, 400, []string{invent}},
		{"publication revision required", &ann, "PUT", pub, `{` + lead + `,` + target + `,"fork_verified":true},` + grant + `}`, 400, []string{invent}},
		{"consent", &ann, "PUT", pub, `{"expected_revision":"0",` + lead + `,` + target + `,"fork_verified":true},` + grant + `}`, 200, []string{`"consented_by_subject":"person-1"`, `"revision":"1"`}},
		{"agent revokes", &agent, "POST", pub + "/revoke", `{"idempotency_key":"k"}`, 403, []string{denied}},
		{"revoke without a key", &ann, "POST", pub + "/revoke", `{}`, 400, []string{invent}},
		{"revoke", &ann, "POST", pub + "/revoke", `{"idempotency_key":"k"}`, 200, []string{"HUMAN_EACH_CHANGE", "consent_revoked_at", `"revision":"2"`}},
		{"still pending", &bob, "GET", pub, "", 200, []string{"consent_revoked_at", `"publish_grant_id":"grant-1"`}},
		{"item", &bob, "GET", "/v1/items/wi_rev/publication", "", 200, []string{"PUBLICATION_STATE_WAITING_FOR_APPROVAL"}},
		{"item of another project", &bob, "GET", "/v1/items/wi_rev_beta/publication", "", 403, nil},
	} {
		status, raw := e.do(s.id, s.method, s.path, s.body)
		body := strings.ReplaceAll(string(raw), " ", "")
		if status != s.status {
			t.Errorf("%s: %d %s, want %d", s.name, status, body, s.status)
		}
		for _, h := range s.has {
			if !strings.Contains(body, h) {
				t.Errorf("%s: %s lacks %s", s.name, body, h)
			}
		}
		if strings.Contains(body, "revocation_confirmed_at") {
			t.Errorf("%s: confirmed without Combine: %s", s.name, body)
		}
	}
}

// Flow's side of vector merge-human-only-background-lead: a refusal inside a
// merge hook is a 403 with a code too.
func TestMergePolicyProblem(t *testing.T) {
	err := mapDomainErr(fmt.Errorf("%w: github merge_pr: %w: only a person", domain.ErrHookFailed, domain.ErrMergePolicyDenied))
	b, merr := json.Marshal(err)
	if merr != nil || !strings.Contains(string(b), `"status":403`) || !strings.Contains(string(b), `"code":"merge_policy_denied"`) {
		t.Fatalf("problem = %s, %v", b, merr)
	}
}

// Vectors agent-identity-not-inferred, agent-credential-restrictions-refused and
// lead-publishes-as-lead: who a caller is for Combine, and whether they may act.
func TestActionActor(t *testing.T) {
	const iss = "https://id.example.test"
	dir := &fakeDirectory{list: []domain.Principal{
		{Kind: "agent", Principal: "lead-1", Username: "lead", Enabled: true},
		{Kind: "user", Principal: "person-2", Username: "Lead-1", Enabled: true},
	}}
	e := newActionEnv(t, dir)
	authz := NewAuthzService(e.store, nil).WithKnownPrincipals(dir, nil)
	inst, err := e.store.GetInstance(t.Context(), "ins_rev")
	if err != nil {
		t.Fatal(err)
	}
	agentKey := flowauth.Identity{Subject: "lead-1", Username: "lead-1", AuthMethod: "key", AgentKey: true}
	key := func(change func(*flowauth.Identity)) flowauth.Identity {
		id := agentKey
		change(&id)
		return id
	}
	for _, tc := range []struct {
		name   string
		id     flowauth.Identity
		direct bool
		issuer string
		person bool
		want   error
	}{
		{"person", flowauth.Identity{Issuer: iss, Subject: "p", AuthMethod: "oidc"}, true, iss, true, nil},
		{"person over MCP", flowauth.Identity{Issuer: iss, Subject: "p", AuthMethod: "oidc"}, false, "", false, domain.ErrMissingRight},
		{"token with the agents' issuer", flowauth.Identity{Issuer: flowauth.AgentIssuer, Subject: "lead-1", AuthMethod: "oidc"}, true, "", false, domain.ErrMissingRight},
		{"agent with a token", flowauth.Identity{Issuer: iss, Subject: "lead-1", AuthMethod: "oidc", Agent: true}, true, "", false, domain.ErrMissingRight},
		{"agent's certificate", flowauth.Identity{Subject: "lead-1", AuthMethod: "mtls"}, true, flowauth.AgentIssuer, false, nil},
		{"agent's certificate over MCP", flowauth.Identity{Subject: "lead-1", AuthMethod: "mtls"}, false, flowauth.AgentIssuer, false, nil},
		{"agent's key", agentKey, true, flowauth.AgentIssuer, false, nil},
		{"agent's key for the project", key(func(id *flowauth.Identity) { id.Project = "alpha" }), true, flowauth.AgentIssuer, false, nil},
		{"agent's key for another project", key(func(id *flowauth.Identity) { id.Project = "beta" }), true, flowauth.AgentIssuer, false, domain.ErrCredentialRestricted},
		{"agent's key for an unknown project", key(func(id *flowauth.Identity) { id.Project = "gone" }), true, flowauth.AgentIssuer, false, domain.ErrCredentialRestricted},
		{"agent's key with a scope", key(func(id *flowauth.Identity) { id.RestrictedScope = "read" }), true, flowauth.AgentIssuer, false, domain.ErrCredentialRestricted},
		{"key of a person with that login", key(func(id *flowauth.Identity) { id.AgentKey = false }), true, "", false, domain.ErrMissingRight},
		{"the agent's username is no ID", flowauth.Identity{Subject: "lead", AuthMethod: "mtls"}, true, flowauth.AgentIssuer, false, domain.ErrMissingRight},
		{"IDs are compared exactly", flowauth.Identity{Subject: "LEAD-1", AuthMethod: "mtls"}, true, flowauth.AgentIssuer, false, domain.ErrMissingRight},
		{"certificate of a service", flowauth.Identity{Subject: "adjutant", AuthMethod: "mtls"}, true, flowauth.AgentIssuer, false, domain.ErrMissingRight},
		{"outsider", flowauth.Identity{Issuer: iss, Subject: "x", AuthMethod: "oidc", External: true}, true, "", false, domain.ErrMissingRight},
	} {
		a := actionActor(flowauth.ContextWithIdentity(t.Context(), tc.id), authz, tc.direct)
		if a == nil || a.Issuer != tc.issuer || a.Subject != tc.id.Subject || a.Person != tc.person {
			t.Errorf("%s: %+v", tc.name, a)
			continue
		}
		if err := a.Verify(t.Context(), inst); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, err, tc.want)
		}
	}
	if a := actionActor(t.Context(), authz, true); a != nil {
		t.Errorf("nobody: %+v", a)
	}
	dir.err = domain.ErrRuntimeUnavailable
	if err := actionActor(flowauth.ContextWithIdentity(t.Context(), agentKey), authz, true).Verify(t.Context(), inst); !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Errorf("without Hive: %v", err)
	}
}

func TestKeyForAgent(t *testing.T) {
	dir := &fakeDirectory{list: []domain.Principal{
		{Kind: "agent", Principal: "lead-1", Username: "lead", Enabled: true},
		{Kind: "agent", Principal: "lead-2", Enabled: true},
		{Kind: "user", Principal: "person-2", Username: "Lead-2", Enabled: true},
	}}
	authz := NewAuthzService(nil, nil).WithKnownPrincipals(dir, nil)
	for principal, want := range map[string]bool{"lead-1": true, "lead": false, "Lead-1": false, "lead-2": false, "person-2": false, "new": false} {
		if got := authz.keyForAgent(t.Context(), principal); got != want {
			t.Errorf("%s: %v, want %v", principal, got, want)
		}
	}
	dir.err = domain.ErrRuntimeUnavailable
	if authz.keyForAgent(t.Context(), "lead-1") {
		t.Error("marked without an answer from Hive")
	}
}

func TestActionProblemCodes(t *testing.T) {
	for want, err := range map[string]error{"credential_restricted": domain.ErrCredentialRestricted, "missing_right": domain.ErrMissingRight} {
		b, merr := json.Marshal(mapDomainErr(fmt.Errorf("%w: publish: %w", domain.ErrHookFailed, err)))
		if merr != nil || !strings.Contains(string(b), `"status":403`) || !strings.Contains(string(b), `"code":"`+want+`"`) {
			t.Errorf("problem = %s, %v", b, merr)
		}
	}
}
