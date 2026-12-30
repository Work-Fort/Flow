// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

const (
	setupGrantsBase = "/v1/policy/setup-grants"
	setupCreate     = "provisioning:delegate_create"
	setupDenied     = "DELEGATION_DENIED"
)

// setupGrantsFlow is a daemon with a service "setup" that provisions projects for
// ann. kazw is the policy administrator, and ann a delegated one. The policy gives
// the service the permission by hand for team tm_1 only.
type setupGrantsFlow struct {
	t       *testing.T
	env     *harness.Env
	service *http.Client
	ann     harness.HivePrincipal
}

func newSetupGrantsFlow(t *testing.T) *setupGrantsFlow {
	t.Helper()
	const suffix = ".services.example.internal"
	dir := t.TempDir()
	caCert, caKey, caPath := writeE2ETestCA(t, dir, "root")
	srvCert, srvKey := writeE2ESignedCert(t, dir, "srv", caCert, caKey, "127.0.0.1", []string{"localhost"}, []net.IP{net.ParseIP("127.0.0.1")}, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth})
	env := harness.NewEnv(t,
		harness.WithEnvPolicyFile(writePolicy(t, `{"flow": [
			{"project": "*", "principals": ["kazw"], "capabilities": ["*"]},
			{"project": "*", "principals": ["ann"], "capabilities": ["project:provision", "policy:operate"]},
			{"project": "team:tm_1", "principals": ["setup"], "capabilities": ["`+setupCreate+`"]}]}`)),
		harness.WithEnvMTLS(harness.MTLSOpts{CertFile: srvCert, KeyFile: srvKey, ClientCAFile: caPath, SANSuffix: suffix}),
		harness.WithEnvExtraArgs("--service-principals", "setup"),
	)
	t.Cleanup(func() { env.Cleanup(t) })
	ann := harness.HivePrincipal{Kind: "user", Principal: "100", Username: "ann"}
	env.Hive.SetPrincipals(ann, harness.HivePrincipal{Kind: "user", Principal: "usr-kazw", Username: "kazw"}, harness.HivePrincipal{Kind: "agent", Principal: "agt-1", Username: "helper"})

	certFile, keyFile := writeE2ESignedCert(t, dir, "setup", caCert, caKey, "ignored", []string{"setup" + suffix}, nil, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth})
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	service := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{pair}, RootCAs: pool}}}
	t.Cleanup(service.CloseIdleConnections)
	return &setupGrantsFlow{t: t, env: env, service: service, ann: ann}
}

// team creates team tm_<n> in Hive, with project h-<n>.
func (f *setupGrantsFlow) team(n int) {
	f.env.Hive.CreateTeam(harness.HiveTeam{ID: fmt.Sprintf("tm_%d", n), Slug: fmt.Sprintf("team-%d", n), Members: []harness.HivePrincipal{f.ann},
		Projects: []harness.HiveProject{{ID: fmt.Sprintf("h-%d", n), Name: fmt.Sprintf("project-%d", n)}}})
}

// provision has the service set up the project of team n.
func (f *setupGrantsFlow) provision(what string, n, want int, code string) {
	f.t.Helper()
	raw, err := json.Marshal(map[string]any{
		"idempotency_key": "k", "hive_project_id": fmt.Sprintf("h-%d", n),
		"project": map[string]any{"name": fmt.Sprintf("project-%d", n), "channel_name": fmt.Sprintf("#project-%d", n)},
		"context": map[string]any{"actor_issuer": f.env.JWKS.Issuer(), "actor_subject": "100", "team_id": fmt.Sprintf("tm_%d", n), "plan_id": "plan-1", "run_id": "run-1", "step_id": "flow-project"},
	})
	if err != nil {
		f.t.Fatal(err)
	}
	resp, err := f.service.Post(f.env.Daemon.MTLSBaseURL()+"/v1/provisioning/projects", "application/json", bytes.NewReader(raw))
	if err != nil {
		f.t.Fatalf("%s: %v", what, err)
	}
	defer resp.Body.Close()
	if body, err := io.ReadAll(resp.Body); err != nil || resp.StatusCode != want || !strings.Contains(string(body), code) {
		f.t.Errorf("%s: team %d: %d %s (%v), want %d %s", what, n, resp.StatusCode, body, err, want, code)
	}
}

func (f *setupGrantsFlow) client(id, name string) *harness.Client {
	return harness.NewClient(f.env.Daemon.BaseURL(), f.env.JWKS.SignJWT(id, name, name, "user"))
}

// admin sends a change as the policy administrator.
func (f *setupGrantsFlow) admin(path string, want int, body map[string]any, out any) {
	f.t.Helper()
	expect(f.t, f.client("usr-kazw", "kazw"), want, "POST", setupGrantsBase+path, body, out)
}

// grants checks for which teams the list has grants.
func (f *setupGrantsFlow) grants(query string, want ...string) {
	f.t.Helper()
	var list struct {
		Grants []struct {
			TeamID string `json:"team_id"`
		} `json:"grants"`
	}
	expect(f.t, f.client("usr-kazw", "kazw"), http.StatusOK, "GET", setupGrantsBase+"/grants"+query, nil, &list)
	var got []string
	for _, g := range list.Grants {
		got = append(got, g.TeamID)
	}
	if !slices.Equal(got, want) {
		f.t.Errorf("grants%s = %v, want %v", query, got, want)
	}
}

// TestSetupGrants_REST opts in to setup grants, creates projects for new teams with
// them, turns them off, restarts the daemon and revokes them.
func TestSetupGrants_REST(t *testing.T) {
	const (
		create = setupCreate
		denied = setupDenied
		base   = setupGrantsBase
	)
	f := newSetupGrantsFlow(t)
	env, ann, team, provision, client, admin, grants := f.env, f.ann, f.team, f.provision, f.client, f.admin, f.grants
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

// TestDisableAutoSetupKeepsIssuedGrants_REST: turning the opt-in off stops new
// grants only. Issued ones stay visible and keep working, also after a restart,
// until the administrator revokes them, one at a time or in bulk. Nothing brings a
// revoked one back, and the permission given by hand for team 1 never changes.
func TestDisableAutoSetupKeepsIssuedGrants_REST(t *testing.T) {
	f := newSetupGrantsFlow(t)
	names := func(more map[string]any) map[string]any {
		body := map[string]any{"service_principal": "setup", "operations": []string{setupCreate}}
		maps.Copy(body, more)
		return body
	}
	type rules struct {
		Rules []struct {
			State  string `json:"state"`
			Active int    `json:"active_grant_count"`
		} `json:"rules"`
		Revision string `json:"revision"`
	}
	rule := func(what, state string, active int, revision string) {
		t.Helper()
		var got rules
		expect(t, f.client("usr-kazw", "kazw"), http.StatusOK, "GET", setupGrantsBase+"/rules", nil, &got)
		if len(got.Rules) != 1 || got.Rules[0].State != "SETUP_GRANT_RULE_STATE_"+state || got.Rules[0].Active != active || got.Revision != revision {
			t.Errorf("%s: rules %+v, want %s with %d grants at revision %s", what, got, state, active, revision)
		}
	}
	byHand := func(what string) {
		t.Helper()
		f.provision(what+", by hand", 1, http.StatusCreated, "")
	}

	f.team(1)
	f.team(2)
	f.admin("/rules/enable", http.StatusOK, names(map[string]any{"idempotency_key": "on", "base_revision": "0"}), nil)
	f.team(3)
	f.team(4)
	f.team(5)
	f.provision("on, created before", 2, http.StatusForbidden, setupDenied)
	for _, n := range []int{3, 4, 5} {
		f.provision("on", n, http.StatusCreated, "")
	}
	byHand("on")
	rule("on", "ENABLED", 3, "1")

	f.admin("/rules/disable", http.StatusOK, names(map[string]any{"idempotency_key": "off", "note": "enough teams"}), nil)
	f.team(6)
	for _, what := range []string{"off", "off, after a restart"} {
		for _, n := range []int{3, 4, 5} {
			f.provision(what, n, http.StatusCreated, "")
		}
		f.provision(what+", new team", 6, http.StatusForbidden, setupDenied)
		byHand(what)
		rule(what, "DISABLED", 3, "2")
		f.grants("", "tm_3", "tm_4", "tm_5") // not the one by hand
		if what == "off" {
			f.env.Daemon.Restart(t)
		}
	}

	f.admin("/grants/revoke", http.StatusNotFound, map[string]any{"service_principal": "setup", "operation": setupCreate, "team_id": "tm_1"}, nil)
	one := map[string]any{"service_principal": "setup", "operation": setupCreate, "team_id": "tm_3", "note": "team left"}
	f.admin("/grants/revoke", http.StatusOK, one, nil)
	f.admin("/grants/revoke", http.StatusOK, one, nil) // safe to repeat
	f.provision("one revoked", 3, http.StatusForbidden, setupDenied)
	f.provision("one revoked, another", 4, http.StatusCreated, "")
	f.grants("", "tm_4", "tm_5")

	for _, want := range []int{2, 0} {
		var revoked struct {
			Count int `json:"revoked_count"`
		}
		f.admin("/grants/bulk-revoke", http.StatusOK, names(map[string]any{"all_teams": true}), &revoked)
		if revoked.Count != want {
			t.Errorf("revoked %d grants, want %d", revoked.Count, want)
		}
	}
	gone := func(what string) {
		t.Helper()
		for range 2 {
			for _, n := range []int{3, 4, 5} {
				f.provision(what, n, http.StatusForbidden, setupDenied)
			}
		}
		byHand(what)
		f.grants("?include_revoked=true&limit=3", "tm_3", "tm_4", "tm_5")
	}
	gone("revoked")
	f.grants("")
	f.env.Daemon.Restart(t)
	gone("revoked, after a restart")
	f.admin("/rules/enable", http.StatusOK, names(map[string]any{"idempotency_key": "on again", "base_revision": "2"}), nil)
	f.team(7)
	f.provision("on again", 7, http.StatusCreated, "")
	gone("on again, revoked")
	f.provision("on again, created while off", 6, http.StatusForbidden, setupDenied)
	f.grants("", "tm_7")

	// Each change is audited once, with who made it.
	for event, want := range map[string]struct {
		count int
		by    string
	}{
		"setup_grants_enabled": {2, "usr-kazw"}, "setup_grants_disabled": {1, "usr-kazw"}, "setup_grants_revoked": {2, "usr-kazw"}, "setup_grant_issued": {4, "100"},
	} {
		var got struct {
			Events []struct {
				AgentID string `json:"agent_id"`
			} `json:"events"`
		}
		expect(t, f.client("usr-kazw", "kazw"), http.StatusOK, "GET", "/v1/audit?event_type="+event, nil, &got)
		if len(got.Events) != want.count {
			t.Errorf("%d events %s, want %d", len(got.Events), event, want.count)
		}
		for _, e := range got.Events {
			if e.AgentID != want.by {
				t.Errorf("%s by %q, want %q", event, e.AgentID, want.by)
			}
		}
	}
}

// Only policy:super_admin manages setup grants. A delegated administrator with
// policy:operate gets 403 on every route, and so does the calling service.
func TestSetupGrantsRefuseDelegatedAdmin_REST(t *testing.T) {
	f := newSetupGrantsFlow(t)
	f.team(1)
	var check struct {
		Allowed bool `json:"allowed"`
	}
	expect(t, f.client("usr-kazw", "kazw"), http.StatusOK, "POST", "/v1/policy/check", map[string]any{"subject": "100", "username": "ann", "capability": "policy:operate"}, &check)
	if !check.Allowed {
		t.Fatal("ann is not a delegated administrator")
	}
	names := map[string]any{"service_principal": "setup", "operations": []string{setupCreate}, "idempotency_key": "k", "base_revision": "0"}
	for _, r := range []struct {
		method, path string
		body         map[string]any
	}{
		{"GET", "/rules", nil},
		{"GET", "/grants", nil},
		{"POST", "/rules/enable", names},
		{"POST", "/rules/disable", names},
		{"POST", "/grants/revoke", map[string]any{"service_principal": "setup", "operation": setupCreate, "team_id": "tm_1"}},
		{"POST", "/grants/bulk-revoke", map[string]any{"service_principal": "setup", "operations": []string{setupCreate}, "all_teams": true}},
	} {
		var body any
		var raw []byte
		if r.body != nil {
			body = r.body
			raw, _ = json.Marshal(r.body)
		}
		expect(t, f.client("100", "ann"), http.StatusForbidden, r.method, setupGrantsBase+r.path, body, nil)
		req, err := http.NewRequestWithContext(t.Context(), r.method, f.env.Daemon.MTLSBaseURL()+setupGrantsBase+r.path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := f.service.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("the service: %s %s: %d, want 403", r.method, r.path, resp.StatusCode)
		}
	}
}

// TestSetupGrantsCLI does the same with "flow policy setup-grants".
func TestSetupGrantsCLI(t *testing.T) {
	f := newSetupGrantsFlow(t)
	dir := t.TempDir()
	flow := func(id, name string, ok bool, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), f.env.Daemon.Binary(), append([]string{"policy", "setup-grants"}, args...)...)
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "FLOW_") {
				cmd.Env = append(cmd.Env, kv)
			}
		}
		cmd.Env = append(cmd.Env, "FLOW_URL="+f.env.Daemon.BaseURL(), "FLOW_TOKEN="+f.env.JWKS.SignJWT(id, name, name, "user"), "XDG_CONFIG_HOME="+dir, "XDG_STATE_HOME="+dir)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if (err == nil) != ok {
			t.Fatalf("flow %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	admin := func(want string, args ...string) {
		t.Helper()
		if out := flow("usr-kazw", "kazw", true, args...); !strings.Contains(out, want) {
			t.Errorf("flow %v: no %s in\n%s", args, want, out)
		}
	}
	op := []string{"setup", "--operation", setupCreate}
	with := func(command string, more ...string) []string { return slices.Concat([]string{command}, op, more) }

	f.team(1)
	admin(`"revision": "0"`, "rules")
	admin(`"grants": []`, "list")
	for _, args := range [][]string{{"rules"}, {"list"}, with("enable"), with("disable"), with("revoke", "--team", "tm_1"), with("bulk-revoke", "--all-teams")} {
		if out := flow("100", "ann", false, args...); !strings.Contains(out, "policy:super_admin") {
			t.Errorf("flow %v: %s", args, out)
		}
	}
	admin(`"SETUP_GRANT_RULE_STATE_ENABLED"`, with("enable", "--note", "new teams")...)
	flow("usr-kazw", "kazw", false, with("disable", "--base-revision", "0")...) // out of date
	for _, n := range []int{2, 3, 4} {
		f.team(n)
		f.provision("on", n, http.StatusCreated, "")
	}
	admin(`"active_grant_count": 3`, with("disable", "--base-revision", "1")...)
	admin(`"SETUP_GRANT_RULE_STATE_DISABLED"`, "rules")
	admin(`"team_id": "tm_3"`, "list", "--service", "setup", "--operation", setupCreate, "--team", "tm_3")
	admin(`"next_page_token": "ey`, "list", "--limit", "1")

	admin(`"SETUP_GRANT_STATE_REVOKED"`, with("revoke", "--team", "tm_2")...)
	f.provision("revoked", 2, http.StatusForbidden, setupDenied)
	flow("usr-kazw", "kazw", false, with("bulk-revoke")...) // neither teams nor all
	admin(`"revoked_count": 1`, with("bulk-revoke", "--team", "tm_2,tm_3")...)
	f.provision("not revoked", 4, http.StatusCreated, "")
	admin(`"revoked_count": 1`, with("bulk-revoke", "--all-teams")...)
	admin(`"revoked_count": 0`, with("bulk-revoke", "--all-teams")...)
	f.provision("all revoked", 4, http.StatusForbidden, setupDenied)
	f.provision("all revoked, by hand", 1, http.StatusCreated, "")
	admin(`"grants": []`, "list")
	admin(`"team_id": "tm_4"`, "list", "--include-revoked")
}
