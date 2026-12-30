// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestSetupGrants_REST opts in to setup grants, creates projects for new teams with
// them, turns them off, restarts the daemon and revokes them.
func TestSetupGrants_REST(t *testing.T) {
	const (
		suffix = ".services.example.internal"
		create = "provisioning:delegate_create"
		denied = "DELEGATION_DENIED"
	)
	dir := t.TempDir()
	caCert, caKey, caPath := writeE2ETestCA(t, dir, "root")
	srvCert, srvKey := writeE2ESignedCert(t, dir, "srv", caCert, caKey, "127.0.0.1", []string{"localhost"}, []net.IP{net.ParseIP("127.0.0.1")}, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth})
	env := harness.NewEnv(t,
		harness.WithEnvPolicyFile(writePolicy(t, `{"flow": [
			{"project": "*", "principals": ["kazw"], "capabilities": ["*"]},
			{"project": "*", "principals": ["ann"], "capabilities": ["project:provision", "policy:operate"]},
			{"project": "team:tm_1", "principals": ["setup"], "capabilities": ["`+create+`"]}]}`)),
		harness.WithEnvMTLS(harness.MTLSOpts{CertFile: srvCert, KeyFile: srvKey, ClientCAFile: caPath, SANSuffix: suffix}),
		harness.WithEnvExtraArgs("--service-principals", "setup"),
	)
	t.Cleanup(func() { env.Cleanup(t) })
	ann := harness.HivePrincipal{Kind: "user", Principal: "100", Username: "ann"}
	env.Hive.SetPrincipals(ann, harness.HivePrincipal{Kind: "user", Principal: "usr-kazw", Username: "kazw"}, harness.HivePrincipal{Kind: "agent", Principal: "agt-1", Username: "helper"})
	team := func(n int) {
		env.Hive.CreateTeam(harness.HiveTeam{ID: fmt.Sprintf("tm_%d", n), Slug: fmt.Sprintf("team-%d", n), Members: []harness.HivePrincipal{ann},
			Projects: []harness.HiveProject{{ID: fmt.Sprintf("h-%d", n), Name: fmt.Sprintf("project-%d", n)}}})
	}

	certFile, keyFile := writeE2ESignedCert(t, dir, "setup", caCert, caKey, "ignored", []string{"setup" + suffix}, nil, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth})
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	service := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{pair}, RootCAs: pool}}}
	t.Cleanup(service.CloseIdleConnections)
	provision := func(what string, n, want int, code string) {
		t.Helper()
		raw, err := json.Marshal(map[string]any{
			"idempotency_key": "k", "hive_project_id": fmt.Sprintf("h-%d", n),
			"project": map[string]any{"name": fmt.Sprintf("project-%d", n), "channel_name": fmt.Sprintf("#project-%d", n)},
			"context": map[string]any{"actor_issuer": env.JWKS.Issuer(), "actor_subject": "100", "team_id": fmt.Sprintf("tm_%d", n), "plan_id": "plan-1", "run_id": "run-1", "step_id": "flow-project"},
		})
		if err != nil {
			t.Fatal(err)
		}
		resp, err := service.Post(env.Daemon.MTLSBaseURL()+"/v1/provisioning/projects", "application/json", bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		defer resp.Body.Close()
		if body, err := io.ReadAll(resp.Body); err != nil || resp.StatusCode != want || !strings.Contains(string(body), code) {
			t.Errorf("%s: team %d: %d %s (%v), want %d %s", what, n, resp.StatusCode, body, err, want, code)
		}
	}
	client := func(id, name string) *harness.Client {
		return harness.NewClient(env.Daemon.BaseURL(), env.JWKS.SignJWT(id, name, name, "user"))
	}
	const base = "/v1/policy/setup-grants"
	admin := func(path string, want int, body map[string]any, out any) {
		t.Helper()
		expect(t, client("usr-kazw", "kazw"), want, "POST", base+path, body, out)
	}
	grants := func(query string, want ...string) {
		t.Helper()
		var list struct {
			Grants []struct {
				TeamID string `json:"team_id"`
			} `json:"grants"`
		}
		expect(t, client("usr-kazw", "kazw"), http.StatusOK, "GET", base+"/grants"+query, nil, &list)
		var got []string
		for _, g := range list.Grants {
			got = append(got, g.TeamID)
		}
		if !slices.Equal(got, want) {
			t.Errorf("grants%s = %v, want %v", query, got, want)
		}
	}
	on := map[string]any{"idempotency_key": "on", "service_principal": "setup", "operations": []string{create}, "base_revision": "0"}

	// An older Hive proves nothing, so nothing can be turned on.
	env.Hive.SetTeams(harness.HiveTeam{ID: "tm_0", Slug: "team-0", Members: []harness.HivePrincipal{ann}})
	admin("/rules/enable", http.StatusServiceUnavailable, on, nil)
	env.Hive.SetTeams()
	team(1)
	team(2)
	provision("by hand", 1, http.StatusCreated, "")
	provision("off by default", 2, http.StatusForbidden, denied)
	expect(t, client("100", "ann"), http.StatusForbidden, "POST", base+"/rules/enable", on, nil)
	admin("/rules/enable", http.StatusOK, on, nil)
	env.Hive.DeleteTeam("tm_2") // the team at the cutoff
	team(3)
	team(4)
	provision("on", 3, http.StatusCreated, "")
	provision("on, sent again", 3, http.StatusCreated, "")
	provision("on, not there yet", 5, http.StatusServiceUnavailable, "UNAVAILABLE")

	admin("/rules/disable", http.StatusOK, map[string]any{"idempotency_key": "off", "service_principal": "setup", "operations": []string{create}}, nil)
	env.Daemon.Restart(t)
	provision("off, issued before", 3, http.StatusCreated, "")
	provision("off, new team", 4, http.StatusForbidden, denied)
	provision("off, by hand", 1, http.StatusCreated, "")
	grants("", "tm_3")

	var revoked struct {
		Count int `json:"revoked_count"`
	}
	admin("/grants/bulk-revoke", http.StatusOK, map[string]any{"service_principal": "setup", "operations": []string{create}, "all_teams": true}, &revoked)
	if revoked.Count != 1 {
		t.Errorf("revoked %d grants, want 1", revoked.Count)
	}
	provision("revoked", 3, http.StatusForbidden, denied)
	env.Daemon.Restart(t)
	provision("revoked, after a restart", 3, http.StatusForbidden, denied)
	provision("revoked, by hand", 1, http.StatusCreated, "")
	grants("")
	grants("?include_revoked=true", "tm_3")
}
