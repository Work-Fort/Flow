// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

const sharedBase = "/v1/policy/shared"

const savedPolicyDoc = `// dropped
{
	// kept
	"sibling": {"limit": 1},
	"groups": {"admin": ["alice"], "operators": ["ops"], "team": []},
	"flow": [
		// everything
		{"id": "r-admin", "project": "*", "principals": ["group:admin"], "capabilities": ["*"]},
		{"id": "r-ops", "project": "*", "principals": ["group:operators"], "capabilities": ["policy:operate"]},
		{"id": "r-read", "project": "*", "principals": ["reader"], "capabilities": ["policy:read"]},
		{"id": "r-alpha", "project": "alpha", "principals": ["scoped"], "capabilities": ["*"]},
	],
	"tests": [{"name": "outsider", "principal": "eve", "deny": ["flow:project:read"]}],
}`

type sharedPolicyClient struct {
	t   *testing.T
	env *harness.Env
}

func (c sharedPolicyClient) as(name string) *harness.Client {
	return harness.NewClient(c.env.Daemon.BaseURL(), c.env.JWKS.SignJWTWithGroups("id-"+name, name, name, nil))
}

// send sends in, a Proto message or nil, and reads the answer into out unless
// that is nil.
func (c sharedPolicyClient) send(status int, user, method, path string, in, out proto.Message) string {
	c.t.Helper()
	var body any
	if in != nil {
		raw, err := wire.Marshal(in)
		if err != nil {
			c.t.Fatal(err)
		}
		body = json.RawMessage(raw)
	}
	st, raw, err := c.as(user).Do(method, sharedBase+path, body, nil)
	if err != nil || st != status {
		c.t.Fatalf("%s %s %s: status=%d want %d body=%s err=%v", user, method, path, st, status, raw, err)
	}
	if out != nil {
		proto.Reset(out)
		if err := wire.Unmarshal(raw, out); err != nil {
			c.t.Fatalf("%s %s: %v: %s", method, path, err, raw)
		}
	}
	return string(raw)
}

func (c sharedPolicyClient) current() *policyv1.PolicySnapshot {
	c.t.Helper()
	var out policyv1.GetPolicyResponse
	c.send(http.StatusOK, "alice", "GET", "", nil, &out)
	return out.GetSnapshot()
}

func structuredDraft(p *policyv1.Policy) *policyv1.PolicyDraft {
	return &policyv1.PolicyDraft{Source: &policyv1.PolicyDraft_Policy{Policy: p}}
}

func hujsonDraft(s string) *policyv1.PolicyDraft {
	return &policyv1.PolicyDraft{Source: &policyv1.PolicyDraft_Hujson{Hujson: s}}
}

func newSharedPolicyClient(t *testing.T) sharedPolicyClient {
	t.Helper()
	env := harness.NewEnv(t, harness.WithEnvDaemonEnv("FLOW_BOOTSTRAP_ADMIN=kazw"))
	t.Cleanup(func() { env.Cleanup(t) })
	c := sharedPolicyClient{t, env}
	var saved policyv1.ReplacePolicyResponse
	c.send(http.StatusOK, "kazw", "PUT", "", &policyv1.ReplacePolicyRequest{Draft: hujsonDraft(savedPolicyDoc), BaseRevision: proto.Int64(0), Note: "first"}, &saved)
	if !saved.GetSaved() || saved.GetRevision().GetRevision() != 1 || saved.GetReport().GetCommentsDropped() != 0 || len(saved.GetReport().GetTests()) != 1 {
		t.Fatalf("first save = %v", &saved)
	}
	return c
}

func TestSharedPolicySave(t *testing.T) {
	c := newSharedPolicyClient(t)
	snap := c.current()
	sum := sha256.Sum256([]byte(savedPolicyDoc))
	if snap.GetHujson() != savedPolicyDoc || snap.GetRevision().GetSha256() != hex.EncodeToString(sum[:]) {
		t.Fatalf("a HuJSON draft is not stored as it is: %v", snap)
	}

	// A structured save keeps the other keys and the comments it can.
	doc := proto.CloneOf(snap.GetPolicy())
	doc.Rules = append(doc.Rules, &policyv1.Rule{Id: "star", Principals: []string{"root"}, Grants: []*policyv1.Grant{{Permission: "*"}}})
	var validated policyv1.ValidatePolicyResponse
	c.send(http.StatusOK, "reader", "POST", "/validate", &policyv1.ValidatePolicyRequest{Draft: structuredDraft(doc)}, &validated)
	var saved policyv1.ReplacePolicyResponse
	c.send(http.StatusOK, "alice", "PUT", "", &policyv1.ReplacePolicyRequest{Draft: structuredDraft(doc), BaseRevision: proto.Int64(1), Note: "why"}, &saved)
	if r := saved.GetReport(); !saved.GetSaved() || !r.GetValid() || r.GetCommentsDropped() != 1 || !proto.Equal(r, validated.GetReport()) {
		t.Errorf("saved = %v\nvalidated = %v", &saved, &validated)
	}
	if rev := saved.GetRevision(); rev.GetRevision() != 2 || rev.GetNote() != "why" || rev.GetCreatedBy() != "alice" || rev.GetCreatedAt() == nil || rev.RolledBackFrom != nil {
		t.Errorf("revision = %v", rev)
	}
	snap = c.current()
	if !proto.Equal(snap.GetPolicy(), doc) || snap.GetRevision().GetSha256() != saved.GetRevision().GetSha256() {
		t.Errorf("policy = %v, want %v", snap, doc)
	}
	for text, want := range map[string]bool{"// kept": true, `"sibling": {"limit": 1}`: true, "// everything": true, "// dropped": false} {
		if strings.Contains(snap.GetHujson(), text) != want {
			t.Errorf("source has %q = %t:\n%s", text, !want, snap.GetHujson())
		}
	}

	// The older routes read it: "*" is stored as "*", also the one for a project
	// that reads as many grants. Their edits keep the rest of the document.
	var old struct {
		Flow []struct {
			ID           string   `json:"id"`
			Capabilities []string `json:"capabilities"`
		} `json:"flow"`
	}
	expect(t, c.as("alice"), http.StatusOK, "GET", "/v1/policy", nil, &old)
	for _, r := range old.Flow {
		if slices.Contains([]string{"r-admin", "r-alpha", "star"}, r.ID) && !slices.Equal(r.Capabilities, []string{"*"}) {
			t.Errorf("%s = %q", r.ID, r.Capabilities)
		}
	}
	expect(t, c.as("ops"), http.StatusOK, "POST", "/v1/policy/groups/team/members", map[string]any{"principals": []string{"dev"}}, nil)
	for _, text := range []string{"// kept", "// everything", `"outsider"`, `"dev"`} {
		if src := c.current().GetHujson(); !strings.Contains(src, text) {
			t.Errorf("an older edit lost %q:\n%s", text, src)
		}
	}
	// The tests in the document only run here, not there.
	expect(t, c.as("ops"), http.StatusCreated, "POST", "/v1/policy/rules",
		map[string]any{"project": "*", "principals": []string{"eve"}, "capabilities": []string{"project:read"}}, nil)
	c.send(http.StatusUnprocessableEntity, "alice", "PUT", "", &policyv1.ReplacePolicyRequest{Draft: hujsonDraft(c.current().GetHujson())}, nil)
}

func TestSharedPolicySave_Refusals(t *testing.T) {
	c := newSharedPolicyClient(t)
	doc := c.current().GetPolicy()
	valid := structuredDraft(doc)

	// Only policy:operate and policy:super_admin replace, and only the latter
	// rolls back.
	for _, user := range []string{"reader", "scoped", "nobody"} {
		c.send(http.StatusForbidden, user, "PUT", "", &policyv1.ReplacePolicyRequest{Draft: valid}, nil)
		c.send(http.StatusForbidden, user, "POST", "/rollback", &policyv1.RollbackPolicyRequest{Revision: 1}, nil)
	}
	for _, path := range []string{"/revisions", "/revisions/1"} {
		c.send(http.StatusForbidden, "scoped", "GET", path, nil, nil)
		c.send(http.StatusOK, "reader", "GET", path, nil, nil)
	}
	c.send(http.StatusForbidden, "scoped", "POST", "/validate", &policyv1.ValidatePolicyRequest{Draft: valid}, nil)

	// 400 and 404.
	c.send(http.StatusBadRequest, "alice", "PUT", "", &policyv1.ReplacePolicyRequest{}, nil)
	c.send(http.StatusBadRequest, "alice", "POST", "/validate", &policyv1.ValidatePolicyRequest{}, nil)
	c.send(http.StatusBadRequest, "alice", "POST", "/rollback", &policyv1.RollbackPolicyRequest{}, nil)
	c.send(http.StatusNotFound, "alice", "POST", "/rollback", &policyv1.RollbackPolicyRequest{Revision: 9}, nil)
	c.send(http.StatusNotFound, "alice", "GET", "/revisions/9", nil, nil)
	c.send(http.StatusNotFound, "alice", "GET", "/revisions/9223372036854775807", nil, nil)
	for _, path := range []string{"/revisions/x", "/revisions/0", "/revisions?before=x", "/revisions?limit=0"} {
		c.send(http.StatusBadRequest, "alice", "GET", path, nil, nil)
	}
	expect(t, c.as("alice"), http.StatusBadRequest, "PUT", sharedBase, map[string]any{"draft": 1}, nil)

	// 409, before the draft is looked at.
	c.send(http.StatusConflict, "alice", "PUT", "", &policyv1.ReplacePolicyRequest{Draft: hujsonDraft("{"), BaseRevision: proto.Int64(7)}, nil)
	c.send(http.StatusConflict, "alice", "POST", "/rollback", &policyv1.RollbackPolicyRequest{Revision: 1, BaseRevision: proto.Int64(0)}, nil)

	// 422 with the reasons, and validate gives the same ones.
	rule := func(permission string) func(p *policyv1.Policy) {
		return func(p *policyv1.Policy) {
			p.Rules = append(p.Rules, &policyv1.Rule{Principals: []string{"eve"}, Grants: []*policyv1.Grant{{Permission: permission}}})
		}
	}
	for name, x := range map[string]struct {
		change func(p *policyv1.Policy)
		code   string
	}{
		"unknown permission": {rule("flow:project:fly"), "unknown_permission"},
		"duplicate rule":     {func(p *policyv1.Policy) { p.Rules[1].Id = p.Rules[0].Id }, "duplicate_rule_id"},
		"principal pattern":  {func(p *policyv1.Policy) { p.Rules[2].Principals = []string{"a*b"} }, "invalid_pattern"},
		"failing test":       {rule("flow:project:read"), ""},
	} {
		next := proto.CloneOf(doc)
		x.change(next)
		var resp policyv1.ReplacePolicyResponse
		c.send(http.StatusUnprocessableEntity, "alice", "PUT", "", &policyv1.ReplacePolicyRequest{Draft: structuredDraft(next)}, &resp)
		if resp.GetSaved() || resp.GetRevision() != nil || resp.GetReport().GetValid() {
			t.Errorf("%s: %v", name, &resp)
		}
		found := false
		for _, i := range resp.GetReport().GetIssues() {
			found = found || i.GetCode() == x.code && i.GetSeverity() == "error"
		}
		if x.code == "" {
			tests := resp.GetReport().GetTests()
			found = len(tests) == 1 && !tests[0].GetPassed() && tests[0].GetAllowed() && len(tests[0].GetSources()) == 1
		}
		if !found {
			t.Errorf("%s: report %v", name, resp.GetReport())
		}
		var checked policyv1.ValidatePolicyResponse
		c.send(http.StatusOK, "alice", "POST", "/validate", &policyv1.ValidatePolicyRequest{Draft: structuredDraft(next)}, &checked)
		if x.code != "" && !proto.Equal(checked.GetReport(), resp.GetReport()) || checked.GetReport().GetValid() {
			t.Errorf("%s: validate says %v, save %v", name, checked.GetReport(), resp.GetReport())
		}
	}
	c.send(http.StatusUnprocessableEntity, "alice", "PUT", "", &policyv1.ReplacePolicyRequest{Draft: hujsonDraft("{\n]")}, nil)

	if rev := c.current().GetRevision().GetRevision(); rev != 1 {
		t.Errorf("a refused change was saved as revision %d", rev)
	}
}

// policy:operate saves what touches nothing protected and gives no
// administrative permission, and never rolls back. validate says what it may not change.
func TestSharedPolicySave_ProtectedRules(t *testing.T) {
	c := newSharedPolicyClient(t)
	report := func(user string, change func(p *policyv1.Policy)) *policyv1.ValidationReport {
		t.Helper()
		next := c.current().GetPolicy()
		change(next)
		var resp policyv1.ValidatePolicyResponse
		c.send(http.StatusOK, user, "POST", "/validate", &policyv1.ValidatePolicyRequest{Draft: structuredDraft(next)}, &resp)
		return resp.GetReport()
	}
	give := func(permission string) func(p *policyv1.Policy) {
		return func(p *policyv1.Policy) {
			p.Rules = append(p.Rules, &policyv1.Rule{Principals: []string{"dev"}, Grants: []*policyv1.Grant{{Permission: permission}}})
		}
	}
	for name, change := range map[string]func(p *policyv1.Policy){
		"protected rule":  func(p *policyv1.Policy) { p.Rules = p.Rules[1:] },
		"protected group": func(p *policyv1.Policy) { p.Groups[0].Members = append(p.Groups[0].Members, "dev") },
		"super admin":     give("flow:policy:super_admin"),
		"star":            give("*"),
		"privileged":      give("flow:audit:read"),
		"to themselves": func(p *policyv1.Policy) {
			p.Rules = append(p.Rules, &policyv1.Rule{Principals: []string{"ops"}, Grants: []*policyv1.Grant{{Permission: "flow:audit:read"}}})
		},
		"new holder":     func(p *policyv1.Policy) { p.Rules[2].Principals = append(p.Rules[2].Principals, "dev") },
		"removed holder": func(p *policyv1.Policy) { p.Rules = slices.Delete(p.Rules, 2, 3) },
		"tests":          func(p *policyv1.Policy) { p.Tests = nil },
		"changed test":   func(p *policyv1.Policy) { p.Tests[0].Deny = []string{"flow:project:write"} },
		"merge":          give("flow:forge:merge"),
		"bots":           give("flow:bot:manage"),
		"schedules":      give("flow:schedule:write"),
		"agent leases":   give("flow:agent:schedule"),
		"agents":         give("flow:runtime_agents:write"),
		"sharkfin":       give("flow:webhook_receive:sharkfin"),
		"combine":        give("flow:webhook_receive:combine"),
		"for everyone": func(p *policyv1.Policy) {
			p.Rules = append(p.Rules, &policyv1.Rule{Principals: []string{"*"}, Grants: []*policyv1.Grant{{Permission: "flow:template:read"}}})
		},
		"own subject": func(p *policyv1.Policy) {
			p.Rules = append(p.Rules, &policyv1.Rule{Principals: []string{"id-ops"}, Grants: []*policyv1.Grant{{Permission: "flow:template:read"}}})
		},
	} {
		r := report("ops", change)
		if r.GetValid() || !slices.ContainsFunc(r.GetIssues(), func(i *policyv1.ValidationIssue) bool { return i.GetCode() == "policy_admin_required" }) {
			t.Errorf("%s: a delegated admin gets %v", name, r)
		}
		if r := report("alice", change); !r.GetValid() {
			t.Errorf("%s: a super admin gets %v", name, r)
		}
		next := c.current().GetPolicy()
		change(next)
		c.send(http.StatusForbidden, "ops", "PUT", "", &policyv1.ReplacePolicyRequest{Draft: structuredDraft(next)}, nil)
	}
	c.send(http.StatusForbidden, "ops", "PUT", "", &policyv1.ReplacePolicyRequest{Draft: hujsonDraft(`{"groups": {}, "flow": []}`)}, nil)
	if rev := c.current().GetRevision().GetRevision(); rev != 1 {
		t.Errorf("a refused change was saved as revision %d", rev)
	}

	// Nor other services' keys, which only a HuJSON draft can change.
	for _, doc := range []string{strings.Replace(savedPolicyDoc, `"limit": 1`, `"limit": 2`, 1), strings.Replace(savedPolicyDoc, `"sibling"`, `"service_settings"`, 1)} {
		var checked policyv1.ValidatePolicyResponse
		c.send(http.StatusOK, "ops", "POST", "/validate", &policyv1.ValidatePolicyRequest{Draft: hujsonDraft(doc)}, &checked)
		issues := checked.GetReport().GetIssues()
		if checked.GetReport().GetValid() || len(issues) == 0 || !strings.Contains(issues[len(issues)-1].GetMessage(), `"s`) {
			t.Errorf("another key = %v", &checked)
		}
		c.send(http.StatusForbidden, "ops", "PUT", "", &policyv1.ReplacePolicyRequest{Draft: hujsonDraft(doc)}, nil)
	}

	// They may add a test.
	if r := report("ops", func(p *policyv1.Policy) {
		p.Tests = append(p.Tests, &policyv1.AssertionTest{Name: "new", Principal: "dev", Deny: []string{"flow:audit:read"}})
	}); !r.GetValid() {
		t.Errorf("a new test = %v", r)
	}

	// An ordinary change is saved, with the status codes that everyone gets.
	ordinary := give("flow:template:read")
	if r := report("ops", ordinary); !r.GetValid() {
		t.Errorf("an ordinary rule = %v", r)
	}
	var view policyv1.GetPolicyResponse
	c.send(http.StatusOK, "ops", "GET", "", nil, &view)
	if !view.GetCanReplace() {
		t.Error("can_replace is not set for a delegated admin")
	}
	next := proto.CloneOf(view.GetSnapshot().GetPolicy())
	ordinary(next)
	var saved policyv1.ReplacePolicyResponse
	c.send(http.StatusOK, "ops", "PUT", "", &policyv1.ReplacePolicyRequest{Draft: structuredDraft(next), BaseRevision: proto.Int64(1)}, &saved)
	if r := saved.GetRevision(); !saved.GetSaved() || r.GetRevision() != 2 || r.GetCreatedBy() != "ops" {
		t.Errorf("a delegated save = %v", &saved)
	}
	c.send(http.StatusConflict, "ops", "PUT", "", &policyv1.ReplacePolicyRequest{Draft: structuredDraft(next), BaseRevision: proto.Int64(1)}, nil)
	next.Rules = append(next.Rules, &policyv1.Rule{Principals: []string{"eve"}, Grants: []*policyv1.Grant{{Permission: "flow:project:read"}}})
	c.send(http.StatusUnprocessableEntity, "ops", "PUT", "", &policyv1.ReplacePolicyRequest{Draft: structuredDraft(next)}, nil)

	// A rollback is not, even one that only takes back that ordinary rule.
	c.send(http.StatusForbidden, "ops", "POST", "/rollback", &policyv1.RollbackPolicyRequest{Revision: 1}, nil)
	if rev := c.current().GetRevision().GetRevision(); rev != 2 {
		t.Errorf("a refused rollback was saved as revision %d", rev)
	}
	c.send(http.StatusOK, "alice", "POST", "/rollback", &policyv1.RollbackPolicyRequest{Revision: 1}, nil)
	promoted := c.current().GetPolicy()
	give("flow:policy:super_admin")(promoted)
	c.send(http.StatusOK, "alice", "PUT", "", &policyv1.ReplacePolicyRequest{Draft: structuredDraft(promoted)}, nil)
	c.send(http.StatusForbidden, "ops", "POST", "/rollback", &policyv1.RollbackPolicyRequest{Revision: 1}, nil)
	c.send(http.StatusOK, "alice", "POST", "/rollback", &policyv1.RollbackPolicyRequest{Revision: 1}, nil)
	c.send(http.StatusForbidden, "ops", "POST", "/rollback", &policyv1.RollbackPolicyRequest{Revision: 4}, nil)
	// Nor may they change who holds what through a group.
	grouped := strings.NewReplacer(`"limit": 1`, `"limit": 3`, `["reader"]`, `["reader", "group:team"]`).Replace(savedPolicyDoc)
	c.send(http.StatusOK, "alice", "PUT", "", &policyv1.ReplacePolicyRequest{Draft: hujsonDraft(grouped)}, nil)
	c.send(http.StatusForbidden, "ops", "POST", "/rollback", &policyv1.RollbackPolicyRequest{Revision: 1}, nil)
	member := c.current().GetPolicy()
	for _, g := range member.Groups {
		if g.GetName() == "team" {
			g.Members = []string{"dev"}
		}
	}
	c.send(http.StatusForbidden, "ops", "PUT", "", &policyv1.ReplacePolicyRequest{Draft: structuredDraft(member)}, nil)
	c.send(http.StatusOK, "alice", "POST", "/rollback", &policyv1.RollbackPolicyRequest{Revision: 1}, nil)

	ops := c.as("ops")
	expect(t, ops, http.StatusForbidden, "DELETE", "/v1/policy/rules/r-admin", nil, nil)
	expect(t, ops, http.StatusForbidden, "POST", "/v1/policy/rules", map[string]any{"project": "*", "principals": []string{"dev"}, "capabilities": []string{"*"}}, nil)
	expect(t, ops, http.StatusCreated, "POST", "/v1/policy/rules", map[string]any{"project": "*", "principals": []string{"dev"}, "capabilities": []string{"template:read"}}, nil)
}

func TestSharedPolicyRevisionsAndRollback(t *testing.T) {
	c := newSharedPolicyClient(t)
	// Revision 2 changes a group and another service's key.
	second := strings.NewReplacer(`"limit": 1`, `"limit": 2`, `"team": []`, `"team": ["x"]`).Replace(savedPolicyDoc)
	c.send(http.StatusOK, "alice", "PUT", "", &policyv1.ReplacePolicyRequest{Draft: hujsonDraft(second)}, nil)

	var back policyv1.RollbackPolicyResponse
	c.send(http.StatusOK, "alice", "POST", "/rollback", &policyv1.RollbackPolicyRequest{Revision: 1, BaseRevision: proto.Int64(2), Note: "oops"}, &back)
	if r := back.GetRevision(); !back.GetSaved() || r.GetRevision() != 3 || r.GetRolledBackFrom() != 1 || r.GetNote() != "oops" || !back.GetReport().GetValid() || back.GetReport().GetCommentsDropped() != 0 {
		t.Errorf("rollback = %v", &back)
	}
	if snap := c.current(); snap.GetHujson() != savedPolicyDoc || snap.GetRevision().GetRolledBackFrom() != 1 {
		t.Errorf("after the rollback: %v", snap)
	}

	// Newest first, in pages.
	var got []int64
	for before := ""; ; {
		var page policyv1.ListPolicyRevisionsResponse
		c.send(http.StatusOK, "reader", "GET", "/revisions?limit=2"+before, nil, &page)
		for _, r := range page.GetRevisions() {
			got = append(got, r.GetRevision())
			var one policyv1.GetPolicyRevisionResponse
			c.send(http.StatusOK, "reader", "GET", fmt.Sprintf("/revisions/%d", r.GetRevision()), nil, &one)
			sum := sha256.Sum256([]byte(one.GetSnapshot().GetHujson()))
			if !proto.Equal(one.GetSnapshot().GetRevision(), r) || r.GetSha256() != hex.EncodeToString(sum[:]) || len(one.GetSnapshot().GetPolicy().GetRules()) != 4 {
				t.Errorf("revision = %v, listed as %v", &one, r)
			}
		}
		if page.NextBefore == nil {
			break
		}
		before = fmt.Sprintf("&before=%d", page.GetNextBefore())
	}
	if !slices.Equal(got, []int64{3, 2, 1}) {
		t.Errorf("revisions = %v", got)
	}

	// The tests of the old revision run on what exists now: eve gets the project
	// once it has the name that the rule gives.
	var project struct {
		ID string `json:"id"`
	}
	expect(t, c.as("alice"), http.StatusCreated, "POST", "/v1/projects", map[string]any{"name": "beta", "channel_name": "#beta"}, &project)
	doc := strings.NewReplacer(`"tests": [`, `"tests": [{"principal": "eve", "resource": {"project": "`+project.ID+`"}, "deny": ["project:read"]}, `,
		`"flow": [`, `"flow": [{"id": "r-eve", "project": "gamma", "principals": ["eve"], "capabilities": ["project:read"]}, `).Replace(savedPolicyDoc)
	c.send(http.StatusOK, "alice", "PUT", "", &policyv1.ReplacePolicyRequest{Draft: hujsonDraft(doc)}, nil)
	c.send(http.StatusOK, "alice", "PUT", "", &policyv1.ReplacePolicyRequest{Draft: hujsonDraft(savedPolicyDoc)}, nil)
	expect(t, c.as("alice"), http.StatusOK, "PATCH", "/v1/projects/"+project.ID, map[string]any{"name": "gamma"}, nil)
	c.send(http.StatusUnprocessableEntity, "alice", "POST", "/rollback", &policyv1.RollbackPolicyRequest{Revision: 4}, &back)
	if ts := back.GetReport().GetTests(); back.GetSaved() || back.GetRevision() != nil || len(ts) != 2 || ts[0].GetPassed() || ts[0].GetPermission() != "flow:project:read" || !ts[1].GetPassed() {
		t.Errorf("refused rollback = %v", &back)
	}
	if rev := c.current().GetRevision().GetRevision(); rev != 5 {
		t.Errorf("a refused rollback was saved as revision %d", rev)
	}
	// The older route does not run them.
	expect(t, c.as("alice"), http.StatusOK, "POST", "/v1/policy/rollback", map[string]any{"revision": 4}, nil)
}

// A team rule with a protected permission is saved with a warning, on every
// route, and a delegated admin still may not save it.
func TestSharedPolicySave_PrivilegedTeamGrant(t *testing.T) {
	c := newSharedPolicyClient(t)
	const code = "privileged_team_grant"
	paths := func(r *policyv1.ValidationReport) []string {
		var out []string
		for _, i := range r.GetIssues() {
			if i.GetCode() == code {
				if i.GetSeverity() != "warning" || !strings.Contains(i.GetMessage(), "team:flow") {
					t.Errorf("issue = %v", i)
				}
				out = append(out, i.GetPath())
			}
		}
		return out
	}
	base := c.current().GetPolicy()
	at := fmt.Sprintf("rules[%d].grants", len(base.GetRules()))
	scoped := func(permission, project string) *policyv1.Grant {
		return &policyv1.Grant{Permission: permission, Scope: map[string]string{"project": project}}
	}
	for _, x := range []struct {
		name   string
		grants []*policyv1.Grant
		want   []string
	}{
		{"routine", []*policyv1.Grant{{Permission: "flow:work_item:read"}, {Permission: "flow:work_item:write"}}, nil},
		{"audit", []*policyv1.Grant{{Permission: "flow:work_item:read"}, {Permission: "flow:audit:read"}}, []string{at}},
		{"merge in one project", []*policyv1.Grant{scoped("flow:forge:merge", "alpha")}, []string{at}},
		// Saved as two rules, which come from the same one of the draft.
		{"split", []*policyv1.Grant{scoped("flow:work_item:read", "alpha"), scoped("flow:audit:read", "beta")}, []string{at}},
		{"star", []*policyv1.Grant{{Permission: "*"}}, []string{at}},
	} {
		doc := proto.CloneOf(base)
		doc.Rules = append(doc.Rules, &policyv1.Rule{Id: "r-team", Principals: []string{"team:flow"}, Grants: x.grants})
		draft := structuredDraft(doc)
		var checked policyv1.ValidatePolicyResponse
		c.send(http.StatusOK, "alice", "POST", "/validate", &policyv1.ValidatePolicyRequest{Draft: draft}, &checked)
		if got := paths(checked.GetReport()); !checked.GetReport().GetValid() || !slices.Equal(got, x.want) {
			t.Errorf("%s: validate = %v", x.name, &checked)
		}
		c.send(http.StatusForbidden, "ops", "PUT", "", &policyv1.ReplacePolicyRequest{Draft: draft}, nil)
		var saved policyv1.ReplacePolicyResponse
		c.send(http.StatusOK, "alice", "PUT", "", &policyv1.ReplacePolicyRequest{Draft: draft}, &saved)
		if got := paths(saved.GetReport()); !saved.GetSaved() || !saved.GetReport().GetValid() || !slices.Equal(got, x.want) {
			t.Errorf("%s: save = %v", x.name, &saved)
		}
	}

	// A HuJSON draft, and the older route.
	source := `{"flow": [{"project": "*", "principals": ["kaz"], "capabilities": ["*"]}, {"project": "*", "principals": ["team:flow"], "capabilities": ["audit:read"]}]}`
	var checked policyv1.ValidatePolicyResponse
	c.send(http.StatusOK, "alice", "POST", "/validate", &policyv1.ValidatePolicyRequest{Draft: hujsonDraft(source)}, &checked)
	if got := paths(checked.GetReport()); !checked.GetReport().GetValid() || !slices.Equal(got, []string{"rules[1].grants"}) {
		t.Errorf("hujson = %v", &checked)
	}
	c.send(http.StatusOK, "alice", "POST", "/rollback", &policyv1.RollbackPolicyRequest{Revision: 1}, nil)
	for _, x := range []struct {
		capability string
		want       int
	}{{"work_item:read", 0}, {"forge:merge", 1}, {"*", 2}} {
		body := map[string]any{"project": "*", "principals": []string{"team:flow"}, "capabilities": []string{x.capability}}
		expect(t, c.as("ops"), http.StatusForbidden, "POST", "/v1/policy/rules", body, nil)
		var out struct {
			Revision struct {
				Warnings []string `json:"warnings"`
			} `json:"revision"`
		}
		expect(t, c.as("alice"), http.StatusCreated, "POST", "/v1/policy/rules", body, &out)
		// The rules of earlier rounds are still there.
		warnings := out.Revision.Warnings
		if len(warnings) != x.want || x.want > 0 && !strings.Contains(warnings[x.want-1], "grants "+x.capability+" on project") {
			t.Errorf("%s: warnings = %q", x.capability, warnings)
		}
	}
}
