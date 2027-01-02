// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// journeyBundle is the contract's workflow with a gate for people only, and without the
// hooks that need a forge.
func journeyBundle(t *testing.T) []byte {
	return harness.EditBundle(t, harness.ContractBundle(t, "release-approval"), func(doc map[string]any) {
		approval := doc["steps"].([]any)[2].(map[string]any)["approval"].(map[string]any)
		approval["human_only"] = true
		delete(approval, "subject_kind")
		hooks := doc["hooks"].([]any)
		doc["hooks"] = []any{hooks[1], hooks[3], hooks[4]}
	})
}

// TestWorkflowInstallJourney takes a workflow from the catalog to an item that a person
// released, in a daemon that is connected to the other services. pkg/embed has the same
// for an embedded Flow.
func TestWorkflowInstallJourney(t *testing.T) {
	cat := harness.NewCatalogStub(t)
	const builders = `"capabilities": ["template:read", "template:write", "instance:read", "instance:write", "work_item:read", "work_item:write", "work_item:transition"]`
	const workers = `"capabilities": ["template:read", "instance:read", "work_item:read", "work_item:write", "work_item:transition"]`
	env := harness.NewEnv(t, harness.WithEnvCatalog(cat), harness.WithEnvPolicyFile(writePolicy(t, `{"flow": [
		{"project": "*", "principals": ["root"], "capabilities": ["*"]},
		{"project": "*", "principals": ["sam", "worker-wi-1"], `+builders+`},
		{"project": "*", "principals": ["ann", "worker-wi-2"], `+workers+`}]}`)))
	defer env.Cleanup(t)
	// Hive gives the worker the role, and even one with the name of the slot.
	env.Hive.AddRole(harness.HiveRole{ID: "role-approver", Name: "approver"})
	env.Hive.AddRole(harness.HiveRole{ID: "slot:approvers", Name: "slot"})
	env.Hive.AddAgent(harness.HiveAgentWithRoles{HiveAgent: harness.HiveAgent{ID: "worker-wi-1", Name: "worker-wi-1"}, Roles: []harness.HiveRoleAssignment{{RoleID: "role-approver"}, {RoleID: "slot:approvers"}}})
	token := func(name string, groups ...string) string {
		return env.JWKS.SignJWTWithGroups("usr-"+name, name, name, groups)
	}
	want := func(status int, method, path, who string, body any) string {
		t.Helper()
		st, raw, err := harness.NewClient(env.Daemon.BaseURL(), who).Do(method, path, body, nil)
		if err != nil || st != status {
			t.Errorf("%s %s = %d, %v, want %d: %s", method, path, st, err, status, raw)
		}
		return string(raw)
	}
	create := func(path, who string, body any) string {
		t.Helper()
		var out struct {
			ID  string `json:"id"`
			Key string `json:"plaintext_api_key"`
		}
		if err := json.Unmarshal([]byte(want(http.StatusCreated, "POST", path, who, body)), &out); err != nil || out.ID+out.Key == "" {
			t.Fatalf("POST %s: %v", path, err)
		}
		if out.Key != "" {
			return out.Key
		}
		return out.ID
	}
	admin := token("root")
	key := func(name string) string {
		return create("/v1/keys", admin, map[string]any{"name": name, "principal": name})
	}
	worker, otherWorker := key("worker-wi-1"), key("worker-wi-2")
	sam, ann := token("sam"), token("ann", "role-approver", "slot:approvers")

	const path = "/v1/templates/import"
	request := func(digest string, extra map[string]any) map[string]any {
		body := map[string]any{"source_id": harness.CatalogSource, "entry_id": "release-approval", "expected_digest": digest}
		maps.Copy(body, extra)
		return body
	}
	type answer struct {
		EntryDigest  string         `json:"entry_digest"`
		BundleDigest string         `json:"bundle_digest"`
		Template     map[string]any `json:"template"`
		Code         string         `json:"code"`
	}
	send := func(status int, code, who string, body map[string]any) (out answer) {
		t.Helper()
		if err := json.Unmarshal([]byte(want(status, "POST", path, who, body)), &out); err != nil || out.Code != code {
			t.Errorf("answer %+v, %v, want the code %q", out, err, code)
		}
		return out
	}

	// Who has the right decides, not what they are.
	entry, digest := cat.Publish("release-approval", "1.0.0", journeyBundle(t), nil)
	for _, who := range []string{ann, otherWorker} {
		want(http.StatusForbidden, "POST", path, who, request(entry, map[string]any{"dry_run": true}))
		want(http.StatusForbidden, "POST", path, who, request(entry, nil))
	}
	for _, who := range []string{sam, worker} {
		if got := send(http.StatusOK, "", who, request(entry, map[string]any{"dry_run": true})); got.Template != nil || got.EntryDigest != entry || got.BundleDigest != digest {
			t.Errorf("dry run = %+v", got)
		}
	}

	// Only what the catalog publishes now, and what was reviewed.
	forger := harness.NewCatalogStub(t)
	forged := harness.EditBundle(t, journeyBundle(t), func(doc map[string]any) { delete(doc["transitions"].([]any)[2].(map[string]any), "required_role_slot") })
	forgedEntry, forgedDigest := forger.Publish("release-approval", "1.0.0", forged, nil)
	send(http.StatusConflict, "entry_digest_mismatch", sam, request(forgedEntry, map[string]any{"expected_bundle_digest": forgedDigest}))
	want(http.StatusUnprocessableEntity, "POST", path, sam, request(forgedEntry, map[string]any{"bundle": string(forged)}))
	cat.Swap(digest, forged)
	send(http.StatusConflict, "bundle_digest_mismatch", sam, request(entry, nil))
	cat.Swap(digest, nil)
	cat.Publish("release-approval", "1.0.1", forged, nil)
	send(http.StatusConflict, "entry_digest_mismatch", sam, request(entry, map[string]any{"expected_bundle_digest": digest}))
	cat.Withdraw("release-approval")
	send(http.StatusNotFound, "entry_not_found", sam, request(entry, nil))
	cat.Publish("release-approval", "1.0.0", journeyBundle(t), nil)

	made := send(http.StatusCreated, "", worker, request(entry, map[string]any{"expected_bundle_digest": digest}))
	if again := send(http.StatusOK, "", sam, request(entry, nil)); again.Template["id"] != made.Template["id"] {
		t.Errorf("the retry made %v", again.Template["id"])
	}
	if got := want(http.StatusOK, "GET", "/v1/instances", admin, nil); strings.Contains(got, "release") {
		t.Errorf("instances after the import: %s", got)
	}

	// With empty slots nobody gets past the gate, whatever groups they claim.
	instance := create("/v1/instances", sam, map[string]any{"template_id": "release-approval", "team_id": "team", "name": "Releases"})
	var tmpl struct {
		Steps       []map[string]any `json:"steps"`
		Transitions []map[string]any `json:"transitions"`
	}
	if err := json.Unmarshal([]byte(want(http.StatusOK, "GET", "/v1/templates/release-approval", sam, nil)), &tmpl); err != nil {
		t.Fatal(err)
	}
	atGate := func(title string) string {
		t.Helper()
		item := create("/v1/instances/"+instance+"/items", worker, map[string]any{"title": title, "fields": map[string]any{"risk": "low"}})
		for _, tr := range []string{"start", "submit"} {
			want(http.StatusOK, "POST", "/v1/items/"+item+"/transition", worker, map[string]any{"transition_id": tr})
		}
		return item
	}
	step := func(item string) string {
		t.Helper()
		var w struct {
			Step string `json:"current_step_id"`
		}
		if err := json.Unmarshal([]byte(want(http.StatusOK, "GET", "/v1/items/"+item, sam, nil)), &w); err != nil {
			t.Fatal(err)
		}
		for _, s := range tmpl.Steps {
			if s["id"] == w.Step {
				return fmt.Sprint(s["key"])
			}
		}
		return w.Step
	}
	approve := func(status int, who, item string) {
		t.Helper()
		want(status, "POST", "/v1/items/"+item+"/approve", who, map[string]any{})
	}
	first := atGate("First")
	for _, who := range []string{ann, sam, worker, admin} {
		approve(http.StatusForbidden, who, first)
	}

	// Choosing who approves changes a gate for people, so only a person may.
	tmpl.Steps[2]["approval"].(map[string]any)["approver_role_id"] = "role-approver"
	tmpl.Transitions[2]["required_role_id"] = "role-approver"
	for _, x := range slices.Concat(tmpl.Steps, tmpl.Transitions) {
		delete(x, "template_id") // only in answers
	}
	fill := map[string]any{"steps": tmpl.Steps, "transitions": tmpl.Transitions}
	want(http.StatusForbidden, "PATCH", "/v1/templates/release-approval", worker, fill)
	want(http.StatusOK, "PATCH", "/v1/templates/release-approval", sam, fill)

	for _, who := range []string{sam, worker, admin} { // no role, and no person
		approve(http.StatusForbidden, who, first)
	}
	if got := step(first); got != "approval" {
		t.Errorf("the item is at %s before the approval", got)
	}
	approve(http.StatusOK, ann, first)
	if got := step(first); got != "released" {
		t.Errorf("the item is at %s after the approval", got)
	}

	// Taking rights back works at once, and a withdrawn workflow stays where it is used.
	second := atGate("Second")
	approve(http.StatusForbidden, token("ann"), second)
	cat.Withdraw("release-approval")
	send(http.StatusNotFound, "entry_not_found", sam, request(entry, nil))
	approve(http.StatusOK, ann, second)
	cat.Publish("release-approval", "1.0.0", journeyBundle(t), nil)
	cat.Approve(false)
	send(http.StatusNotFound, "source_not_approved", sam, request(entry, nil))
	cat.Approve(true)
	rule := func(caps []string, who ...string) map[string]any {
		return map[string]any{"project": "*", "principals": who, "capabilities": caps}
	}
	want(http.StatusOK, "POST", "/v1/policy/import", admin, map[string]any{"flow": []any{
		rule([]string{"*"}, "root"), rule([]string{"template:read", "work_item:read", "work_item:write"}, "ann", "sam", "worker-wi-1", "worker-wi-2"),
	}})
	for _, who := range []string{sam, worker} {
		want(http.StatusForbidden, "POST", path, who, request(entry, nil))
	}
	if got := cat.Credentials(); len(got) != 0 {
		t.Errorf("the catalog was sent %d credentials", len(got))
	}
	for _, m := range env.Sharkfin.Messages() {
		if strings.Contains(m.Body, "Released:") {
			t.Errorf("a hook without a channel posted %q in %s", m.Body, m.Channel)
		}
	}
}
