// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// openItemHints reads "<event> <item>" of an instance's events until the test
// ends. It returns once Flow says that the stream is connected.
func openItemHints(t *testing.T, baseURL, token, instance string) <-chan string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/v1/instances/"+instance+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(resp.Body)
	if line, err := r.ReadString('\n'); err != nil || resp.StatusCode != http.StatusOK || line != ": connected\n" {
		resp.Body.Close()
		t.Fatalf("events: %d %q %v", resp.StatusCode, line, err)
	}
	out := make(chan string, 32)
	go func() {
		defer resp.Body.Close()
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			if data, ok := strings.CutPrefix(line, "data: "); ok {
				var ev struct {
					ItemID string `json:"item_id"`
					Event  string `json:"event"`
				}
				if err := json.Unmarshal([]byte(data), &ev); err != nil {
					t.Errorf("event %q: %v", data, err)
				}
				out <- ev.Event + " " + ev.ItemID
			}
		}
	}()
	return out
}

// TestSignedGate covers a gate that takes only signed decisions about an
// uploaded file: create, upload, enter the gate, decide, act or send back, and
// the rule that tells the requesting agent how it ended.
func TestSignedGate(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)
	base := env.Daemon.BaseURL()
	devToken := env.Daemon.SignJWT("usr-dev", "dev", "Dev", "user")
	c := harness.NewClient(base, devToken)

	var made struct {
		ID string `json:"id"`
	}
	expect(t, c, http.StatusCreated, "POST", "/v1/templates", map[string]any{"name": "signed"}, &made)
	tpl := made.ID
	p := func(id string) string { return id + "_" + tpl }
	step := func(id, typ string, pos int) map[string]any {
		return map[string]any{"id": p(id), "key": id, "name": id, "type": typ, "position": pos}
	}
	tr := func(id, from, to string) map[string]any {
		return map[string]any{"id": p(id), "key": id, "name": id, "from_step_id": p(from), "to_step_id": p(to)}
	}
	gate := step("gate", "gate", 1)
	gate["approval"] = map[string]any{"mode": "any", "required_approvers": 1, "approver_role_id": "", "rejection_step_id": p("refused"),
		"require_signature": true, "allow_non_approver_close": true,
		"subject": map[string]any{"kind": "upload", "ref": "{{field.upload}}"}}
	steps := []any{step("draft", "task", 0), gate, step("approved", "task", 2), step("done", "task", 3), step("refused", "task", 4), step("withdrawn", "task", 5)}
	expect(t, c, http.StatusOK, "PATCH", "/v1/templates/"+tpl, map[string]any{
		"steps": steps,
		"transitions": []any{tr("submit", "draft", "gate"), tr("pass", "gate", "approved"), tr("back", "gate", "refused"),
			tr("finish", "approved", "done"), tr("invalid", "approved", "gate"), tr("withdraw", "gate", "withdrawn")},
		"integration_hooks": []any{map[string]any{"id": p("close"), "transition_id": p("withdraw"), "event": "transition",
			"adapter_type": "flow", "action": "close_without_publishing"}},
	}, nil)
	var tmpl struct {
		Steps []struct {
			Key      string `json:"key"`
			Approval *struct {
				RequireSignature      bool `json:"require_signature"`
				AllowNonApproverClose bool `json:"allow_non_approver_close"`
			} `json:"approval"`
		} `json:"steps"`
	}
	expect(t, c, http.StatusOK, "GET", "/v1/templates/"+tpl, nil, &tmpl)
	for _, st := range tmpl.Steps {
		if st.Key == "gate" && (st.Approval == nil || !st.Approval.RequireSignature || !st.Approval.AllowNonApproverClose) {
			t.Fatalf("gate step = %+v", st.Approval)
		}
	}
	expect(t, c, http.StatusCreated, "POST", "/v1/instances", map[string]any{
		"template_id": tpl, "team_id": "team-eng", "name": "signed", "key": "signed",
		"rules": []any{map[string]any{"key": "tell", "on": "item.entered_step",
			"when": `to_step in ["done", "refused"] && has(item.fields.notify)`,
			"do":   []any{map[string]any{"wake": map[string]any{"agent_id": "{{item.fields.notify}}", "prompt": "Your item was decided."}}}}},
	}, &made)
	inst := made.ID
	hints := openItemHints(t, base, devToken, inst)
	next := func(want string) {
		t.Helper()
		select {
		case got := <-hints:
			if got != want {
				t.Fatalf("hint %q, want %q", got, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("no hint %q", want)
		}
	}
	wakes := openWakeStream(t, base, env.Daemon.SignJWT("asker", "asker", "Asker", "agent"), "/v1/agents/me/wakes/stream", "")

	file := []byte("what is decided\n")
	sum := sha256.Sum256(file)
	sha := hex.EncodeToString(sum[:])
	submit := func() (item, attachment string) {
		t.Helper()
		expect(t, c, http.StatusCreated, "POST", "/v1/instances/"+inst+"/items", map[string]any{"title": "Decide",
			"fields": map[string]any{"upload": sha, "notify": "asker"}}, &made)
		item = made.ID
		resp, body := rawRequest(t, http.MethodPost, base+"/v1/items/"+item+"/attachments?filename=doc.txt", devToken, "text/plain", strings.NewReader(string(file)), nil)
		if err := json.Unmarshal(body, &made); err != nil || resp.StatusCode != http.StatusCreated {
			t.Fatalf("upload: %d %s", resp.StatusCode, body)
		}
		next("attachment.created " + item)
		moveItem(t, c, item, p("submit"))
		next("item.entered_step " + item)
		return item, made.ID
	}
	type gateView struct {
		CanApprove       bool `json:"can_approve"`
		RequireSignature bool `json:"require_signature"`
		Subject          struct {
			Ref    string `json:"ref"`
			Digest string `json:"digest"`
		} `json:"subject"`
	}
	atGate := func(item string) gateView {
		t.Helper()
		var g gateView
		expect(t, c, http.StatusOK, "GET", "/v1/items/"+item+"/gate", nil, &g)
		if !g.CanApprove || !g.RequireSignature || g.Subject.Ref != sha || g.Subject.Digest == "" {
			t.Fatalf("gate = %+v", g)
		}
		return g
	}
	signature := map[string]any{"key_id": "key-1", "algorithm": "alg/any", "statement": "AP8KIg==", "signature": "/gAB"}

	item, att := submit()
	g := atGate(item)
	expect(t, c, http.StatusConflict, "DELETE", "/v1/items/"+item+"/attachments/"+att, nil, nil)
	for _, verb := range []string{"approve", "reject"} {
		body := map[string]any{"comment": "unsigned"}
		if verb == "approve" {
			body["subject_digest"] = g.Subject.Digest
		}
		if status, raw, err := c.PostJSON("/v1/items/"+item+"/"+verb, body, nil); err != nil || status != http.StatusUnprocessableEntity || !strings.Contains(string(raw), "signature") {
			t.Fatalf("unsigned %s: %d %s %v", verb, status, raw, err)
		}
		args := []string{verb, item, "--comment", "from the shell"}
		if verb == "approve" {
			args = append(args, "--subject-digest", g.Subject.Digest)
		}
		cmd := exec.Command(env.Daemon.Binary(), args...)
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "FLOW_") {
				cmd.Env = append(cmd.Env, kv)
			}
		}
		cmd.Dir = t.TempDir()
		cmd.Env = append(cmd.Env, "FLOW_URL="+base, "FLOW_TOKEN="+devToken, "XDG_CONFIG_HOME="+cmd.Dir, "XDG_STATE_HOME="+cmd.Dir)
		if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "signature") {
			t.Fatalf("flow %s: %v %s", verb, err, out)
		}
	}
	approve := func() {
		t.Helper()
		expect(t, c, http.StatusOK, "POST", "/v1/items/"+item+"/approve", map[string]any{"subject_digest": atGate(item).Subject.Digest, "signature": signature}, nil)
		next("gate.approved " + item)
		next("item.entered_step " + item)
	}
	approve()
	// Whoever acts on it finds the signature invalid: the gate asks again.
	moveItem(t, c, item, p("invalid"))
	next("item.entered_step " + item)
	expect(t, c, http.StatusUnprocessableEntity, "POST", "/v1/items/"+item+"/transition", map[string]any{"transition_id": p("pass")}, nil)
	approve()
	moveItem(t, c, item, p("finish"))
	next("item.entered_step " + item)
	if w := nextWake(t, wakes, 10*time.Second); w.Data.Prompt != "Your item was decided." || w.Data.AgentID != "asker" {
		t.Fatalf("wake = %+v", w)
	}
	expect(t, c, http.StatusConflict, "DELETE", "/v1/items/"+item+"/attachments/"+att, nil, nil)
	var approvals []struct {
		Decision  string         `json:"decision"`
		Signature map[string]any `json:"signature"`
	}
	expect(t, c, http.StatusOK, "GET", "/v1/items/"+item+"/approvals", nil, &approvals)
	if len(approvals) != 2 {
		t.Fatalf("approvals = %+v", approvals)
	}
	for _, a := range approvals {
		for k, v := range signature {
			if a.Decision != "approved" || a.Signature[k] != v {
				t.Errorf("approval = %+v", a)
			}
		}
	}

	item, _ = submit()
	expect(t, c, http.StatusOK, "POST", "/v1/items/"+item+"/reject", map[string]any{"signature": signature}, nil)
	next("gate.rejected " + item)
	next("item.entered_step " + item)
	nextWake(t, wakes, 10*time.Second)

	// The caller lacks the approver role: it may withdraw the item only if the
	// gate says so.
	item, _ = submit()
	g = atGate(item)
	env.Hive.AddAgent(harness.HiveAgentWithRoles{HiveAgent: harness.HiveAgent{ID: "dev", Name: "dev"}})
	approval := gate["approval"].(map[string]any)
	approval["approver_role_id"] = "role-approver"
	withdraw := map[string]any{"transition_id": p("withdraw"), "reason": "No longer needed"}
	for _, allow := range []bool{false, true} {
		approval["allow_non_approver_close"] = allow
		expect(t, c, http.StatusOK, "PATCH", "/v1/templates/"+tpl, map[string]any{"steps": steps}, nil)
		expect(t, c, http.StatusForbidden, "POST", "/v1/items/"+item+"/approve", map[string]any{"subject_digest": g.Subject.Digest, "signature": signature}, nil)
		if !allow {
			expect(t, c, http.StatusForbidden, "POST", "/v1/items/"+item+"/transition", withdraw, nil)
		}
	}
	expect(t, c, http.StatusBadRequest, "POST", "/v1/items/"+item+"/transition", map[string]any{"transition_id": p("withdraw")}, nil)
	expect(t, c, http.StatusOK, "POST", "/v1/items/"+item+"/transition", withdraw, nil)
	next("item.entered_step " + item)
	select {
	case w := <-wakes:
		t.Errorf("a withdrawn item woke its requester: %+v", w)
	case <-time.After(500 * time.Millisecond):
	}

	stranger := harness.NewClientNoAuth(base)
	if status, _, err := stranger.GetJSON("/v1/instances/"+inst+"/events", nil); err != nil || status != http.StatusUnauthorized {
		t.Errorf("anonymous events: %d %v", status, err)
	}
}
