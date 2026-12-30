// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestDelegatedProvisioning_REST runs the delegated provisioning routes against
// a daemon with services that have client certificates.
func TestDelegatedProvisioning_REST(t *testing.T) {
	const suffix = ".services.example.internal"
	dir := t.TempDir()
	caCert, caKey, caPath := writeE2ETestCA(t, dir, "root")
	srvCert, srvKey := writeE2ESignedCert(t, dir, "srv", caCert, caKey, "127.0.0.1", []string{"localhost"}, []net.IP{net.ParseIP("127.0.0.1")}, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth})
	env := harness.NewEnv(t,
		harness.WithEnvPolicyFile(writePolicy(t, `{"flow": [{"project": "*", "principals": ["kazw"], "capabilities": ["*"]}]}`)),
		harness.WithEnvMTLS(harness.MTLSOpts{CertFile: srvCert, KeyFile: srvKey, ClientCAFile: caPath, SANSuffix: suffix}),
		harness.WithEnvExtraArgs("--service-principals", "setup,creator,cleaner,legacy,star"),
	)
	t.Cleanup(func() { env.Cleanup(t) })
	ann, bea := harness.HivePrincipal{Kind: "user", Principal: "100", Username: "ann"}, harness.HivePrincipal{Kind: "user", Principal: "200", Username: "bea"}
	env.Hive.SetPrincipals(ann, bea,
		harness.HivePrincipal{Kind: "user", Principal: "usr-kazw", Username: "kazw"},
		harness.HivePrincipal{Kind: "agent", Principal: "agt-1", Username: "helper"},
	)
	env.Hive.SetTeams(
		harness.HiveTeam{ID: "tm_a", Slug: "a", Members: []harness.HivePrincipal{ann}, Projects: []harness.HiveProject{{ID: "h-1", Name: "orbit"}}},
		harness.HiveTeam{ID: "tm_b", Slug: "b", Members: []harness.HivePrincipal{bea}, Projects: []harness.HiveProject{{ID: "h-2", Name: "other"}}},
	)
	kaz := harness.NewClient(env.Daemon.BaseURL(), env.JWKS.SignJWT("usr-kazw", "kazw", "Kaz", "user"))

	const (
		create  = "provisioning:delegate_create"
		cleanup = "provisioning:delegate_cleanup"
	)
	rule := func(project, principal string, capabilities ...string) map[string]any {
		return map[string]any{"project": project, "principals": []string{principal}, "capabilities": capabilities}
	}
	revision := int64(1) // the seeded policy file
	setPolicy := func(setup ...map[string]any) {
		t.Helper()
		var rev struct {
			Revision int64 `json:"revision"`
		}
		expect(t, kaz, http.StatusOK, "PUT", "/v1/policy", map[string]any{"groups": map[string]any{}, "expected_revision": revision, "flow": append([]map[string]any{
			rule("*", "kazw", "*"), rule("*", "star", "*"), rule("*", "legacy", "provisioning:delegate"),
			rule("*", "ann", "project:provision"), rule("*", "bea", "project:provision"),
			rule("team:tm_a", "creator", create), rule("team:tm_a", "cleaner", cleanup),
			rule("team:tm_a", "agt-1", create, cleanup), rule("team:tm_a", "stranger", create, cleanup),
		}, setup...)}, &rev)
		revision = rev.Revision
	}
	setPolicy(rule("team:tm_a", "setup", create, cleanup))

	// Rules that could never give the capabilities are not saved.
	for _, r := range []map[string]any{
		rule("*", "setup", create), rule("team:*", "setup", create), rule("orbit", "setup", cleanup), rule("prj_1", "setup", cleanup),
		rule("team:tm_a", "*", create), rule("team:tm_a", "set*", create), rule("team:tm_a", "group:g", cleanup), rule("team:tm_a", "team:a", cleanup),
		rule("team:tm_a", "setup", "project:read"), rule("team:tm_a", "setup", "*"),
	} {
		if status, body, err := kaz.PostJSON("/v1/policy/rules", r, nil); err != nil || status < 400 || status >= 500 {
			t.Errorf("rule %v was accepted: %d %s %v", r, status, body, err)
		}
	}
	if status, body, err := kaz.PostJSON("/v1/projects", map[string]any{"name": "team:tm_a", "channel_name": "#x"}, nil); err != nil || status != http.StatusUnprocessableEntity {
		t.Errorf("project named like a team: %d %s %v, want 422", status, body, err)
	}

	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	withCert := func(name string) *http.Client {
		certFile, keyFile := writeE2ESignedCert(t, dir, name, caCert, caKey, "ignored", []string{name + suffix}, nil, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth})
		pair, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			t.Fatal(err)
		}
		c := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{pair}, RootCAs: pool,
		}}}
		t.Cleanup(c.CloseIdleConnections)
		return c
	}
	post := func(what string, c *http.Client, path string, body map[string]any, want int, code string) []byte {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := c.Post(env.Daemon.MTLSBaseURL()+path, "application/json", bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		defer resp.Body.Close()
		answer, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want || !strings.Contains(string(answer), code) {
			t.Errorf("%s: %d %s (%v), want %d %s", what, resp.StatusCode, answer, err, want, code)
		}
		return answer
	}
	const route, denied = "/v1/provisioning/projects", "DELEGATION_DENIED"
	request := func(team, person, key string, more map[string]any) map[string]any {
		body := map[string]any{"idempotency_key": key, "context": map[string]any{
			"actor_issuer": env.JWKS.Issuer(), "actor_subject": person, "team_id": team, "plan_id": "plan-1", "run_id": "run-1", "step_id": "flow-project",
		}}
		for k, v := range more {
			body[k] = v
		}
		return body
	}
	orbit := map[string]any{"hive_project_id": "h-1", "project": map[string]any{"name": "orbit", "channel_name": "#orbit"}}
	other := map[string]any{"hive_project_id": "h-2", "project": map[string]any{"name": "other", "channel_name": "#other"}}
	setup, creator, cleaner := withCert("setup"), withCert("creator"), withCert("cleaner")

	var made struct {
		Project struct {
			ID string `json:"id"`
		} `json:"project"`
	}
	if err := json.Unmarshal(post("create", setup, route, request("tm_a", "100", "k", orbit), http.StatusCreated, ""), &made); err != nil || made.Project.ID == "" {
		t.Fatalf("created %+v, %v", made, err)
	}
	post("create again", setup, route, request("tm_a", "100", "k", orbit), http.StatusCreated, made.Project.ID)
	gonePath := route + "/" + made.Project.ID + "/conditional-delete"
	gone := map[string]any{"project_id": made.Project.ID, "expected_idempotency_key": "k", "expected_revision": 1}

	for _, name := range []string{"legacy", "star", "agt-1", "stranger"} {
		c := withCert(name)
		post(name+" creates", c, route, request("tm_a", "100", "k", orbit), http.StatusForbidden, denied)
		post(name+" cleans up", c, gonePath, request("tm_a", "100", "d", gone), http.StatusForbidden, denied)
	}
	post("creator cleans up", creator, gonePath, request("tm_a", "100", "d", gone), http.StatusForbidden, denied)
	post("cleaner creates", cleaner, route, request("tm_a", "100", "k", orbit), http.StatusForbidden, denied)
	post("other team, create", setup, route, request("tm_b", "200", "k", other), http.StatusForbidden, denied)
	post("other team, cleanup", setup, gonePath, request("tm_b", "200", "d", gone), http.StatusForbidden, denied)
	post("no team, create", setup, route, request("", "100", "k", orbit), http.StatusBadRequest, "INVALID_CONTEXT")
	post("no team, cleanup", setup, gonePath, request("", "100", "d", gone), http.StatusBadRequest, "INVALID_CONTEXT")

	// A revoked right counts at once, also for a request that is sent again.
	setPolicy()
	post("create again after the revoke", setup, route, request("tm_a", "100", "k", orbit), http.StatusForbidden, denied)
	setPolicy(rule("team:tm_a", "setup", cleanup))
	post("create again with cleanup only", setup, route, request("tm_a", "100", "k", orbit), http.StatusForbidden, denied)
	post("cleanup", setup, gonePath, request("tm_a", "100", "d", gone), http.StatusOK, made.Project.ID)
	setPolicy()
	post("cleanup again after the revoke", setup, gonePath, request("tm_a", "100", "d", gone), http.StatusForbidden, denied)
}
