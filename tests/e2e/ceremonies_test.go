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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestCeremony_OpensAGate runs a hardware-key ceremony against the daemon: the
// registry comes from the admin command, the origin from Pylon and the operator
// from Hive. The delivery service uses its client certificate.
func TestCeremony_OpensAGate(t *testing.T) {
	dir := t.TempDir()
	ca, caKey, caPath := writeE2ETestCA(t, dir, "root")
	srvCert, srvKey := writeE2ESignedCert(t, dir, "srv", ca, caKey, "127.0.0.1", nil, []net.IP{net.IPv4(127, 0, 0, 1)}, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth})
	policy := filepath.Join(dir, "permissions.hujson")
	if err := os.WriteFile(policy, []byte(`{"flow": [
		{"project": "*", "principals": ["ann"], "capabilities": ["*"]},
		{"project": "*", "principals": ["eve"], "capabilities": ["work_item:read"]},
		{"project": "*", "principals": ["service-delivery"], "capabilities": ["ceremony:deliver"]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	opts := []harness.EnvOption{harness.WithEnvPolicyFile(policy),
		harness.WithEnvMTLS(harness.MTLSOpts{CertFile: srvCert, KeyFile: srvKey, ClientCAFile: caPath, SANSuffix: ".agents.example.internal"})}
	args := []string{"--fort-id", "fort-1"}
	db := os.Getenv("FLOW_E2E_PG_DSN")
	if harness.DefaultBackend() != "postgres" {
		db = filepath.Join(dir, "flow.db")
		args = append(args, "--db", db)
	}
	env := harness.NewEnv(t, append(opts, harness.WithEnvExtraArgs(args...))...)
	defer env.Cleanup(t)
	env.Hive.SetPrincipals(harness.HivePrincipal{Kind: "user", Principal: "u-bob", Username: "bob"}, harness.HivePrincipal{Kind: "user", Principal: "u-ann", Username: "ann"})

	ann := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("u-ann", "ann", "Ann", "user"))
	bob := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("u-bob", "bob", "Bob", "user"))
	eveToken := env.Daemon.SignJWT("u-eve", "eve", "Eve", "user")
	eve := harness.NewClient(env.Daemon.BaseURL(), eveToken)
	issuer := env.JWKS.Issuer()

	registry := filepath.Join(dir, "registry.hujson")
	if err := os.WriteFile(registry, []byte(`{
		// one recipient, one action
		"recipients": [{"target_node_id": "node-1", "recipient_id": "rcp-1", "key_fingerprint": "sha256:k", "delivery_service_id": "service-delivery"}],
		"actions": [{"action": "install-credentials", "target_node_id": "node-1", "recipient_id": "rcp-1", "ceremony_origin_ids": ["keys"],
			"operators": [{"issuer": "`+issuer+`", "subject": "u-bob"}]}],
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(t.Context(), os.Getenv("FLOW_BINARY"), "admin", "ceremonies", "import", "--db", db, registry).CombinedOutput(); err != nil {
		t.Fatalf("import: %v %s", err, out)
	}

	cert, key := writeE2ESignedCert(t, dir, "delivery", ca, caKey, "ignored", []string{"service-delivery.agents.example.internal"}, nil, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth})
	pair, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	tr := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: pool, ServerName: "127.0.0.1", Certificates: []tls.Certificate{pair}}}
	defer tr.CloseIdleConnections()
	service := &http.Client{Transport: tr, Timeout: 20 * time.Second}
	deliver := func(path string, body map[string]any, want int) map[string]any {
		t.Helper()
		raw, _ := json.Marshal(body)
		resp, err := service.Post(env.Daemon.MTLSBaseURL()+path, "application/json", bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		answer, _ := io.ReadAll(resp.Body)
		var m map[string]any
		if err := json.Unmarshal(answer, &m); err != nil || resp.StatusCode != want {
			t.Fatalf("%s: %d %s, want %d", path, resp.StatusCode, answer, want)
		}
		return m
	}
	post := func(c *harness.Client, path string, body, out any, want int) {
		t.Helper()
		if st, answer, err := c.PostJSON(path, body, out); err != nil && want < 300 || st != want {
			t.Fatalf("%s: %d %s %v, want %d", path, st, answer, err, want)
		}
	}

	source := "sha256:" + strings.Repeat("a", 64)
	var tpl, inst, item struct {
		ID string `json:"id"`
	}
	post(ann, "/v1/templates", map[string]any{"name": "ceremony", "description": "x"}, &tpl, http.StatusCreated)
	st, answer, err := ann.PatchJSON("/v1/templates/"+tpl.ID, map[string]any{
		"steps": []map[string]any{
			{"id": "stp_cer_todo", "key": "todo", "name": "Todo", "type": "task", "position": 0},
			{"id": "stp_cer_gate", "key": "gate", "name": "Gate", "type": "gate", "position": 1, "approval": map[string]any{"mode": "any", "required_approvers": 1, "approver_role_id": "",
				"subject": map[string]any{"kind": "hardware_key_ceremony", "params": map[string]any{"action": "install-credentials", "target_node_id": "node-1", "recipient_id": "rcp-1",
					"source_revision_digest": "{{field.source}}", "ceremony_origin_id": "keys", "delivery_service_id": "service-delivery", "operator_issuer": issuer, "operator_subject": "u-bob"}}}},
			{"id": "stp_cer_done", "key": "done", "name": "Done", "type": "task", "position": 2},
		},
		"transitions": []map[string]any{
			{"id": "trn_cer_in", "key": "in", "name": "In", "from_step_id": "stp_cer_todo", "to_step_id": "stp_cer_gate"},
			{"id": "trn_cer_out", "key": "out", "name": "Out", "from_step_id": "stp_cer_gate", "to_step_id": "stp_cer_done"},
		},
	}, nil)
	if err != nil || st != http.StatusOK {
		t.Fatalf("template: %d %s %v", st, answer, err)
	}
	post(ann, "/v1/instances", map[string]any{"template_id": tpl.ID, "team_id": "t", "name": "cer"}, &inst, http.StatusCreated)
	post(ann, "/v1/instances/"+inst.ID+"/items", map[string]any{"title": "Install", "fields": map[string]any{"source": source}}, &item, http.StatusCreated)
	post(ann, "/v1/items/"+item.ID+"/transition", map[string]any{"transition_id": "trn_cer_in", "actor_agent_id": "ann"}, nil, http.StatusOK)
	var gate struct {
		Subject struct {
			Digest  string `json:"digest"`
			Details []struct{ Key, Value string }
		} `json:"subject"`
	}
	if st, answer, err := ann.GetJSON("/v1/items/"+item.ID+"/gate", &gate); err != nil || st != http.StatusOK {
		t.Fatalf("gate: %d %s %v", st, answer, err)
	}
	revision := ""
	for _, d := range gate.Subject.Details {
		if d.Key == "gate_revision" {
			revision = d.Value
		}
	}
	step := func(want string) {
		t.Helper()
		var w struct {
			Step string `json:"current_step_id"`
		}
		if _, _, err := ann.GetJSON("/v1/items/"+item.ID, &w); err != nil || w.Step != want {
			t.Fatalf("the item is at %s, want %s (%v)", w.Step, want, err)
		}
	}
	post(ann, "/v1/items/"+item.ID+"/approve", map[string]any{"agent_id": "ann", "subject_digest": gate.Subject.Digest}, nil, http.StatusOK)
	step("stp_cer_gate")

	streams := map[string]*harness.WSClient{}
	for name, tok := range map[string]string{"bob": env.Daemon.SignJWT("u-bob", "bob", "Bob", "user"), "eve": eveToken} {
		ws, _, err := harness.DialWS(env.Daemon.BaseURL(), "/v1/notifications/subscribe", tok, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer ws.Close()
		if _, err := ws.ReadText(10 * time.Second); err != nil { // the badge
			t.Fatal(err)
		}
		streams[name] = ws
	}

	var cer map[string]any
	create := map[string]any{"ceremony_origin_id": "keys", "target_node_id": "node-1", "recipient_id": "rcp-1", "action": "install-credentials", "source_revision_digest": source,
		"operator_issuer": issuer, "operator_subject": "u-bob", "linked_work_item_id": item.ID, "linked_gate_step_id": "stp_cer_gate", "linked_gate_revision": revision}
	post(ann, "/v1/ceremonies", create, &cer, http.StatusCreated)
	post(eve, "/v1/ceremonies", create, nil, http.StatusForbidden)
	id := cer["binding"].(map[string]any)["request_id"].(string)
	path := "/v1/ceremonies/" + id
	var sum struct {
		Ceremonies int `json:"ceremony_count"`
	}
	if _, _, err := bob.GetJSON("/v1/me/action-summary", &sum); err != nil || sum.Ceremonies != 1 {
		t.Errorf("bob waits for %d ceremonies, %v", sum.Ceremonies, err)
	}
	if st, _, _ := eve.GetJSON(path, nil); st != http.StatusNotFound {
		t.Errorf("eve reads it: %d", st)
	}

	claim := map[string]any{"request_id": id, "claim_id": "clm-1", "subject_digest": cer["subject_digest"], "operator_issuer": issuer, "operator_subject": "u-bob",
		"ceremony_origin_id": "keys", "ceremony_registration_revision": "7", "origin": "https://keys.fort.example", "rp_id": "keys.fort.example"}
	post(ann, path+"/claim", claim, nil, http.StatusForbidden)
	deliver(path+"/claim", claim, http.StatusOK)
	if e := deliver(path+"/claim", claim, http.StatusConflict); e["code"] != "CEREMONY_ERROR_CODE_CLAIM_CONFLICT" {
		t.Errorf("a second claim: %v", e)
	}
	step("stp_cer_gate")
	receipt := map[string]any{"request_id": id, "idempotency_key": "r1", "claim_id": "clm-1", "subject_digest": cer["subject_digest"], "outcome": "CEREMONY_STATE_READY",
		"recipient_id": "rcp-1", "installed_revision": source}
	for range 2 { // the second is a replay
		if r := deliver(path+"/receipt", receipt, http.StatusOK); r["state"] != "CEREMONY_STATE_READY" {
			t.Errorf("receipt: %v", r)
		}
	}
	step("stp_cer_done")

	var states []string
	for len(states) < 3 {
		raw, err := streams["bob"].ReadText(10 * time.Second)
		if err != nil {
			t.Fatalf("bob's stream after %v: %v", states, err)
		}
		var f struct {
			Type  string `json:"type"`
			ID    string `json:"request_id"`
			State string `json:"state"`
		}
		if err := json.Unmarshal(raw, &f); err != nil {
			t.Fatal(err)
		}
		if f.Type == "ceremony_status" && f.ID == id {
			states = append(states, strings.TrimPrefix(f.State, "CEREMONY_STATE_"))
		}
	}
	if got := strings.Join(states, " "); got != "PENDING IN_PROGRESS READY" {
		t.Errorf("bob's stream had %s", got)
	}
	if raw, err := streams["eve"].ReadText(time.Second); err == nil && strings.Contains(string(raw), "ceremony") {
		t.Errorf("eve's stream had %s", raw)
	}
}
