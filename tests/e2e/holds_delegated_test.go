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
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// delegatedHold is the part of a Hold that names who acted.
type delegatedHold struct {
	HoldID      string       `json:"hold_id"`
	Generation  uint32       `json:"generation"`
	State       string       `json:"state"`
	Actor       delegatedRef `json:"actor"`
	Delegate    delegatedRef `json:"delegate"`
	ReleasedBy  delegatedRef `json:"released_by"`
	ReleasedVia delegatedRef `json:"released_delegate"`
}

type delegatedRef struct {
	Username string `json:"username"`
	Kind     string `json:"kind"`
	Subject  string `json:"subject"`
	Issuer   string `json:"issuer"`
}

// TestDelegatedHolds_REST runs the delegated routes against a daemon that
// trusts two issuers, with services that have client certificates and keys.
func TestDelegatedHolds_REST(t *testing.T) {
	const suffix = ".services.example.internal"
	dir := t.TempDir()
	caCert, caKey, caPath := writeE2ETestCA(t, dir, "root")
	srvCert, srvKey := writeE2ESignedCert(t, dir, "srv", caCert, caKey, "127.0.0.1", []string{"localhost"}, []net.IP{net.ParseIP("127.0.0.1")}, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth})
	guests := harness.StartJWKSStub()
	t.Cleanup(guests.Stop)

	env := harness.NewEnv(t,
		harness.WithEnvPolicyFile(writePolicy(t, `{"flow": [{"project": "*", "principals": ["kazw"], "capabilities": ["*"]}]}`)),
		harness.WithEnvMTLS(harness.MTLSOpts{CertFile: srvCert, KeyFile: srvKey, ClientCAFile: caPath, SANSuffix: suffix}),
		harness.WithEnvExtraArgs("--service-principals", "sharkfin,holder,legacy,star",
			"--oidc-extra-issuers", fmt.Sprintf(`[{"issuer":%q,"client_id":"flow-guests","subject_prefix":"guest:","username_prefix":"g-","groups_prefix":"guest:"}]`, guests.Issuer())),
	)
	t.Cleanup(func() { env.Cleanup(t) })
	env.Hive.SetPrincipals(
		harness.HivePrincipal{Kind: "user", Principal: "100", Username: "alice"},
		harness.HivePrincipal{Kind: "user", Principal: "usr-kazw", Username: "kazw"},
		harness.HivePrincipal{Kind: "agent", Principal: "agt-1", Username: "helper"},
		harness.HivePrincipal{Kind: "agent", Principal: "agt-2", Username: "robot"},
	)
	kaz := harness.NewClient(env.Daemon.BaseURL(), env.JWKS.SignJWT("usr-kazw", "kazw", "Kaz", "user"))
	var project, other struct {
		ID string `json:"id"`
	}
	expect(t, kaz, http.StatusCreated, "POST", "/v1/projects", map[string]any{"name": "alpha", "channel_name": "#alpha"}, &project)
	expect(t, kaz, http.StatusCreated, "POST", "/v1/projects", map[string]any{"name": "beta", "channel_name": "#beta"}, &other)
	worker := func(name, projectID string) string {
		var inst, item struct {
			ID string `json:"id"`
		}
		expect(t, kaz, http.StatusCreated, "POST", "/v1/instances", map[string]any{
			"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "tm_1", "name": name, "project_id": projectID,
		}, &inst)
		expect(t, kaz, http.StatusCreated, "POST", "/v1/instances/"+inst.ID+"/items", map[string]any{"title": "item"}, &item)
		return "wkr_" + item.ID
	}
	inAlpha, inBeta := worker("a", project.ID), worker("b", other.ID)

	rules := func(delegate, people string) map[string]any {
		var p map[string]any
		doc := fmt.Sprintf(`{"groups": {}, "flow": [
			{"project": "*", "principals": ["kazw", "star"], "capabilities": ["*"]},
			{"project": "*", "principals": ["legacy", "sharkfin"], "capabilities": ["agent_control:delegate", "agent_control:hold", "agent_control:release", "agent_control:read"]},
			{"project": %[1]q, "principals": ["holder"], "capabilities": ["agent_control:delegate_hold"]},
			{"project": %[1]q, "principals": ["agt-2"], "capabilities": ["agent_control:delegate_hold", "agent_control:delegate_release"]}
			%[2]s %[3]s
		]}`, project.ID, delegate, people)
		if err := json.Unmarshal([]byte(doc), &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	delegates := fmt.Sprintf(`,{"project": %q, "principals": ["sharkfin"], "capabilities": ["agent_control:delegate_hold", "agent_control:delegate_release"]}
		,{"project": "agent:agt-1", "principals": ["sharkfin"], "capabilities": ["agent_control:delegate_hold", "agent_control:delegate_release"]}`, project.ID)
	people := `,{"project": "*", "principals": ["alice"], "capabilities": ["agent_control:hold", "agent_control:release"]}
		,{"project": "agent:agt-1", "principals": ["guest:100"], "capabilities": ["agent_control:hold", "agent_control:release"]}`
	revision := int64(1) // the seeded policy file
	setPolicy := func(delegate, people string) {
		t.Helper()
		body := rules(delegate, people)
		body["expected_revision"] = revision
		var rev struct {
			Revision int64 `json:"revision"`
		}
		expect(t, kaz, http.StatusOK, "PUT", "/v1/policy", body, &rev)
		revision = rev.Revision
	}
	setPolicy(delegates, people)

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
	post := func(what string, c *http.Client, path string, body any, want int) []byte {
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
		if err != nil || resp.StatusCode != want {
			t.Errorf("%s: %d %s (%v), want %d", what, resp.StatusCode, answer, err, want)
		}
		return answer
	}
	decode := func(raw []byte) (h delegatedHold) {
		t.Helper()
		if err := json.Unmarshal(raw, &h); err != nil {
			t.Fatalf("decode hold %s: %v", raw, err)
		}
		return h
	}
	person := func(issuer, subject string) map[string]any {
		return map[string]any{"actor_issuer": issuer, "actor_subject": subject}
	}
	create := func(kind, id string, actor any) map[string]any {
		return map[string]any{"target_kind": kind, "target_id": id, "reason": "looping", "actor": actor}
	}
	release := func(h delegatedHold, generation uint32, actor any) map[string]any {
		return map[string]any{"hold_id": h.HoldID, "generation": generation, "actor": actor}
	}
	const route = "/v1/delegated/holds"
	sharkfin, holder := withCert("sharkfin"), withCert("holder")
	alice, guest := person(env.JWKS.Issuer(), "100"), person(guests.Issuer(), "100")

	// Both issuers' people hold and release, and are recorded as who they are.
	for _, c := range []struct {
		name, user, issuer string
		actor              any
	}{
		{"main issuer", "alice", env.JWKS.Issuer(), alice},
		{"additional issuer", "", guests.Issuer(), guest},
	} {
		h := decode(post(c.name+" holds", sharkfin, route, create("agent", "agt-1", c.actor), http.StatusCreated))
		again := decode(post(c.name+" holds again", sharkfin, route, create("agent", "agt-1", c.actor), http.StatusOK))
		want := delegatedRef{Username: c.user, Kind: "user", Subject: "100", Issuer: c.issuer}
		if again.HoldID != h.HoldID || h.Actor != want || h.Delegate.Username != "sharkfin" || h.Delegate.Kind != "service" {
			t.Errorf("%s: hold = %+v, then %+v", c.name, h, again)
		}
		rel := decode(post(c.name+" releases", sharkfin, route+"/"+h.HoldID+"/release", release(h, h.Generation, c.actor), http.StatusOK))
		if rel.State != "released" || rel.ReleasedBy != want || rel.ReleasedVia.Username != "sharkfin" {
			t.Errorf("%s: released = %+v", c.name, rel)
		}
	}
	post("the guest has no right on workers", sharkfin, route, create("worker", inAlpha, guest), http.StatusForbidden)

	h := decode(post("hold-only delegate holds", holder, route, create("worker", inAlpha, alice), http.StatusCreated))
	path := route + "/" + h.HoldID + "/release"
	post("hold-only delegate releases", holder, path, release(h, h.Generation, alice), http.StatusForbidden)
	for _, name := range []string{"legacy", "star", "agt-2", "robot", "stranger"} {
		c := withCert(name)
		post(name+" holds", c, route, create("worker", inAlpha, alice), http.StatusForbidden)
		post(name+" releases", c, path, release(h, h.Generation, alice), http.StatusForbidden)
	}
	for what, body := range map[string]map[string]any{
		"other project":    create("worker", inBeta, alice),
		"unknown item":     create("worker", "wkr_wi_none", alice),
		"other agent":      create("agent", "agt-2", alice),
		"agent's name":     create("agent", "helper", alice),
		"untrusted issuer": create("agent", "agt-1", person("https://evil.example.com", "100")),
		"agents' issuer":   create("agent", "agt-1", person("urn:workfort:hive:agents", "agt-1")),
		"username":         create("agent", "agt-1", person(env.JWKS.Issuer(), "alice")),
	} {
		post(what, sharkfin, route, body, http.StatusForbidden)
	}
	post("no issuer", sharkfin, route, create("agent", "agt-1", person("", "100")), http.StatusBadRequest)
	post("no actor", sharkfin, route, create("agent", "agt-1", nil), http.StatusBadRequest)
	expectStatus(t, env, "alice on the delegated route", env.JWKS.SignJWT("100", "alice", "Alice", "user"), "POST", route, create("agent", "agt-1", alice), http.StatusForbidden)

	raw := post("stale generation", sharkfin, path, release(h, h.Generation+1, alice), http.StatusConflict)
	if !strings.Contains(string(raw), "stale_generation") {
		t.Errorf("stale generation = %s", raw)
	}
	post("other hold in the path", sharkfin, route+"/hld_other/release", release(h, h.Generation, alice), http.StatusBadRequest)

	// The older routes and MCP don't take a delegate.
	legacy := map[string]any{"username": "alice", "kind": "user", "subject": "100"}
	post("legacy create", sharkfin, "/v1/holds", create("agent", "agt-1", legacy), http.StatusForbidden)
	post("legacy release", sharkfin, "/v1/holds/"+h.HoldID+"/release", map[string]any{"generation": h.Generation, "actor": legacy}, http.StatusForbidden)
	var key struct {
		Token string `json:"plaintext_api_key"`
	}
	expect(t, kaz, http.StatusCreated, "POST", "/v1/keys", map[string]any{"name": "k", "principal": "sharkfin"}, &key)
	mcp := harness.NewMCPClient(env.Daemon.BaseURL()+"/mcp", key.Token)
	if err := mcp.Initialize(); err != nil {
		t.Fatal(err)
	}
	for tool, args := range map[string]map[string]any{
		"create_hold":  create("agent", "agt-1", legacy),
		"release_hold": {"id": h.HoldID, "generation": h.Generation, "actor": legacy},
	} {
		if _, err := mcp.Call(tool, args); err == nil || !strings.Contains(err.Error(), "forbidden") {
			t.Errorf("%s over MCP: %v, want forbidden", tool, err)
		}
		delete(args, "actor")
		if _, err := mcp.Call(tool, args); err == nil || !strings.Contains(err.Error(), "forbidden") {
			t.Errorf("%s over MCP without an actor: %v, want forbidden", tool, err)
		}
	}

	// Rights that are gone count at once, also for a request that is sent again.
	for what, change := range map[string]func(){
		"delegate revoked": func() { setPolicy("", people) },
		"person revoked":   func() { setPolicy(delegates, "") },
	} {
		change()
		post(what+": hold again", sharkfin, route, create("worker", inAlpha, alice), http.StatusForbidden)
		post(what+": release", sharkfin, path, release(h, h.Generation, alice), http.StatusForbidden)
	}
	setPolicy(delegates, people)
	post("release with a key's rights back", sharkfin, path, release(h, h.Generation, alice), http.StatusOK)
	expectStatus(t, env, "hold with a key", key.Token, "POST", route, create("worker", inAlpha, alice), http.StatusCreated)
}
