// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"encoding/json"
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

func TestActionActor(t *testing.T) {
	const iss = "https://id.example.test"
	for _, tc := range []struct {
		name          string
		id            flowauth.Identity
		direct        bool
		named, person bool
	}{
		{"person", flowauth.Identity{Issuer: iss, Subject: "p", AuthMethod: "oidc"}, true, true, true},
		{"person over MCP", flowauth.Identity{Issuer: iss, Subject: "p", AuthMethod: "oidc"}, false, false, false},
		{"agent", flowauth.Identity{Issuer: iss, Subject: "a", AuthMethod: "oidc", Agent: true}, true, true, false},
		{"admin's key", flowauth.Identity{Subject: "kaz", AuthMethod: "key"}, true, false, false},
		{"outsider", flowauth.Identity{Issuer: iss, Subject: "x", AuthMethod: "oidc", External: true}, true, false, false},
	} {
		a := actionActor(flowauth.ContextWithIdentity(t.Context(), tc.id), tc.direct)
		if (a != nil) != tc.named || a != nil && a.Person != tc.person {
			t.Errorf("%s: %+v", tc.name, a)
		}
	}
}
