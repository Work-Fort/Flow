// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

func (c sharedPolicyClient) eval(status int, q *policyv1.EvalPolicyRequest) *policyv1.EvalPolicyResponse {
	c.t.Helper()
	var out policyv1.EvalPolicyResponse
	if status != http.StatusOK {
		c.send(status, "reader", "POST", "/eval", q, nil)
		return nil
	}
	c.send(status, "reader", "POST", "/eval", q, &out)
	return &out
}

func decisionNames(r *policyv1.EvalPolicyResponse) string {
	var out []string
	for _, d := range r.GetDecisions() {
		out = append(out, d.GetPrincipal())
	}
	return strings.Join(out, " ")
}

func TestSharedPolicyEval(t *testing.T) {
	c := newSharedPolicyClient(t)
	kaz := c.as("kazw")
	projects, instances := map[string]string{}, map[string]string{}
	for _, name := range []string{"alpha", "beta"} {
		var out struct {
			ID string `json:"id"`
		}
		expect(t, kaz, http.StatusCreated, "POST", "/v1/projects", map[string]any{"name": name, "channel_name": "#" + name}, &out)
		projects[name] = out.ID
		expect(t, kaz, http.StatusCreated, "POST", "/v1/instances", map[string]any{
			"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "tm_1", "name": name, "project_id": out.ID,
		}, &out)
		instances[name] = out.ID
	}
	in := func(kv ...string) map[string]string {
		m := map[string]string{}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}

	// May this principal do X here.
	one := c.eval(200, &policyv1.EvalPolicyRequest{Principal: proto.String("scoped"), Permission: "work_item:write", Resource: in("project", "alpha")})
	if d := one.GetDecisions(); len(d) != 1 || !d[0].GetAllowed() || one.GetPermission() != "flow:work_item:write" || one.GetRevision() != 1 || one.Total != nil ||
		len(d[0].GetSources()) != 1 || d[0].GetSources()[0].GetRule() != "r-alpha" || d[0].GetSources()[0].GetGrant().GetScope()["project"] != "alpha" {
		t.Errorf("scoped in alpha = %v", one)
	}
	for _, q := range []*policyv1.EvalPolicyRequest{
		{Permission: "work_item:write", Resource: in("project", projects["beta"])},
		{Permission: "work_item:write"},
		{Permission: "audit:read", Anywhere: true},
	} {
		q.Principal = proto.String("scoped")
		if d := c.eval(200, q).GetDecisions(); len(d) != 1 || d[0].GetAllowed() || d[0].GetDeniedReason() != "no_grant" {
			t.Errorf("%v = %v", q, d)
		}
	}
	if d := c.eval(200, &policyv1.EvalPolicyRequest{Principal: proto.String("scoped"), Permission: "work_item:write", Anywhere: true}).GetDecisions(); !d[0].GetAllowed() {
		t.Errorf("anywhere = %v", d)
	}
	for who, kind := range map[string]string{"alice": "super_admin", "kazw": "bootstrap"} {
		if d := c.eval(200, &policyv1.EvalPolicyRequest{Principal: &who, Permission: "policy:super_admin"}).GetDecisions(); !d[0].GetAllowed() || d[0].GetSources()[0].GetKind() != kind {
			t.Errorf("%s = %v", who, d)
		}
	}

	// Everything one principal can do agrees with what Flow lets them do.
	all := c.eval(200, &policyv1.EvalPolicyRequest{Principal: proto.String("scoped"), Resource: in("instance", instances["alpha"], "project", projects["alpha"])})
	var caps policyv1.ListCapabilitiesResponse
	c.send(200, "reader", "GET", "/capabilities", nil, &caps)
	allowed := map[string]bool{}
	for _, d := range all.GetDecisions() {
		allowed[d.GetPermission()] = d.GetAllowed()
	}
	if len(allowed) != len(caps.GetCapabilities()) || !allowed["flow:project:read"] || allowed["flow:audit:read"] || allowed["flow:template:read"] {
		t.Errorf("everything = %v", allowed)
	}
	expect(t, c.as("scoped"), http.StatusOK, "GET", "/v1/projects/"+projects["alpha"], nil, nil)
	expect(t, c.as("scoped"), http.StatusForbidden, "GET", "/v1/audit?project_id="+projects["alpha"], nil, nil)
	expect(t, c.as("scoped"), http.StatusForbidden, "GET", "/v1/templates", nil, nil)

	// A draft is evaluated without being saved, in either form.
	snap := c.current()
	doc := proto.CloneOf(snap.GetPolicy())
	doc.Rules = append(doc.Rules, &policyv1.Rule{Principals: []string{"newbie", "team:ops"}, Grants: []*policyv1.Grant{{Permission: "flow:template:read"}}})
	for _, draft := range []*policyv1.PolicyDraft{structuredDraft(doc), hujsonDraft(`{"flow": [{"project": "*", "principals": ["newbie", "team:ops"], "capabilities": ["template:read"]}]}`)} {
		got := c.eval(200, &policyv1.EvalPolicyRequest{Permission: "flow:template:read", Draft: draft, PrincipalQuery: proto.String("E")})
		if names := decisionNames(got); got.Revision != nil || !strings.HasSuffix(names, "newbie team:ops") {
			t.Errorf("draft = %v", got)
		} else if d := got.GetDecisions(); !strings.HasPrefix(d[len(d)-2].GetSources()[0].GetRule(), "rules[") {
			t.Errorf("rule without an ID = %v", d)
		}
	}
	if got := c.eval(200, &policyv1.EvalPolicyRequest{Permission: "flow:template:read"}); decisionNames(got) != "alice kazw ops" || got.GetTotal() != 3 { // ops has policy:operate
		t.Errorf("after the drafts = %v", got)
	}

	for name, q := range map[string]*policyv1.EvalPolicyRequest{
		"no question":           {},
		"unknown permission":    {Permission: "flow:nope:read"},
		"unknown key":           {Permission: "project:read", Resource: in("repo", "x")},
		"anywhere and resource": {Permission: "project:read", Resource: in("project", "alpha"), Anywhere: true},
		"group":                 {Principal: proto.String("group:admin")},
		"team":                  {Principal: proto.String("team:ops")},
		"zero limit":            {Permission: "project:read", Limit: proto.Uint32(0)},
		"bad token":             {Permission: "project:read", PageToken: proto.String("x")},
		"bad draft":             {Permission: "project:read", Draft: hujsonDraft(`{"flow": [{"project": "*"}]}`)},
		"empty draft":           {Permission: "project:read", Draft: &policyv1.PolicyDraft{}},
		"other project":         {Permission: "work_item:read", Resource: in("project", "beta", "instance", instances["alpha"])},
	} {
		t.Run(name, func(t *testing.T) { sharedPolicyClient{t, c.env}.eval(http.StatusBadRequest, q) })
	}
	c.send(http.StatusForbidden, "scoped", "POST", "/eval", &policyv1.EvalPolicyRequest{Permission: "project:read"}, nil)
}

// Rules for "self", the groups and projects of API keys, and claims count.
func TestSharedPolicyEval_CallersOwnProject(t *testing.T) {
	c := newSharedPolicyClient(t)
	kaz := c.as("kazw")
	c.env.Hive.SeedPoolAgent("worker", "worker", "tm_1")
	c.env.Hive.SetPrincipals(harness.HivePrincipal{Kind: "agent", Principal: "worker", Username: "worker"},
		harness.HivePrincipal{Kind: "agent", Principal: "idle", Username: "idle"})
	for _, name := range []string{"alpha", "beta"} {
		expect(t, kaz, http.StatusCreated, "POST", "/v1/projects", map[string]any{"name": name, "channel_name": "#" + name}, nil)
	}
	expect(t, kaz, http.StatusOK, "POST", "/v1/policy/import", map[string]any{"flow": []any{
		map[string]any{"id": "read", "project": "*", "principals": []string{"reader"}, "capabilities": []string{"policy:read"}},
		map[string]any{"id": "own", "project": "self", "principals": []string{"*"}, "capabilities": []string{"agent:read"}},
		map[string]any{"id": "tok", "project": "*", "principals": []string{"group:keys"}, "capabilities": []string{"template:read"}},
	}}, nil)
	var key struct {
		Key string `json:"plaintext_api_key"`
	}
	expect(t, kaz, http.StatusCreated, "POST", "/v1/keys", map[string]any{"name": "k", "principal": "keyed", "project": "beta", "groups": []string{"keys"}}, &key)
	expect(t, kaz, http.StatusOK, "POST", "/v1/scheduler/_diag/claim", map[string]any{
		"role": "developer", "project": "alpha", "workflow_id": "wf-1", "lease_ttl_seconds": 60,
	}, nil)

	for _, q := range []struct {
		want string
		req  *policyv1.EvalPolicyRequest
	}{
		{"kazw worker", &policyv1.EvalPolicyRequest{Permission: "agent:read", Resource: map[string]string{"project": "alpha"}}},
		{"kazw keyed", &policyv1.EvalPolicyRequest{Permission: "agent:read", Resource: map[string]string{"project": "beta"}}},
		{"kazw keyed worker", &policyv1.EvalPolicyRequest{Permission: "agent:read", Anywhere: true}},
		{"kazw", &policyv1.EvalPolicyRequest{Permission: "agent:read"}},
		{"kazw keyed", &policyv1.EvalPolicyRequest{Permission: "template:read"}},
	} {
		if got := decisionNames(c.eval(200, q.req)); got != q.want {
			t.Errorf("%v = %q, want %q", q.req, got, q.want)
		}
		// Asking about one of them gives the same answer.
		for _, who := range []string{"worker", "keyed", "idle"} {
			q.req.Principal = &who
			if got := c.eval(200, q.req).GetDecisions()[0].GetAllowed(); got != slices.Contains(strings.Fields(q.want), who) {
				t.Errorf("%v = %v", q.req, got)
			}
		}
	}
	expect(t, harness.NewClient(c.env.Daemon.BaseURL(), key.Key), http.StatusOK, "GET", "/v1/templates", nil, nil)
}

func TestSharedPolicyEval_PagesManyPrincipals(t *testing.T) {
	const people, agents = 700, 500
	c := newSharedPolicyClient(t)
	var directory []harness.HivePrincipal
	var members []string
	for i := range people {
		directory = append(directory, harness.HivePrincipal{Kind: "user", Principal: fmt.Sprintf("sub-%04d", i), Username: fmt.Sprintf("user-%04d", i)})
		members = append(members, fmt.Sprintf("user-%04d", i))
	}
	for i := range agents {
		directory = append(directory, harness.HivePrincipal{Kind: "agent", Principal: fmt.Sprintf("agent-%04d", i), Username: fmt.Sprintf("agent-%04d", i)})
	}
	c.env.Hive.SetPrincipals(directory...)
	save := func(extra string) {
		t.Helper()
		doc := structuredDraft(&policyv1.Policy{
			Groups: []*policyv1.Group{{Name: "people", Members: members}},
			Rules: []*policyv1.Rule{
				{Id: "read", Principals: []string{"reader", extra}, Grants: []*policyv1.Grant{{Permission: "flow:policy:read"}}},
				{Id: "agents", Principals: []string{"agent-*"}, Grants: []*policyv1.Grant{{Permission: "flow:work_item:read"}}},
				{Id: "people", Principals: []string{"group:people"}, Grants: []*policyv1.Grant{{Permission: "flow:work_item:read", Scope: map[string]string{"project": "app-*"}}}},
			},
		})
		c.send(200, "kazw", "PUT", "", &policyv1.ReplacePolicyRequest{Draft: doc}, nil)
	}
	save("x")

	q := &policyv1.EvalPolicyRequest{Permission: "flow:work_item:read", Resource: map[string]string{"project": "app-1"}, Limit: proto.Uint32(1000)}
	const total = people + agents + 2 // and "agent-*" and the bootstrap admin
	var names []string
	for {
		start := time.Now()
		page := c.eval(200, q)
		if took := time.Since(start); took > 2*time.Second {
			t.Errorf("a page took %s", took)
		}
		if page.GetTotal() != total || len(page.GetDecisions()) > 200 {
			t.Fatalf("page of %d, total %d, want %d", len(page.GetDecisions()), page.GetTotal(), total)
		}
		names = append(names, strings.Fields(decisionNames(page))...)
		if page.NextPageToken == nil {
			break
		}
		q.PageToken = page.NextPageToken
	}
	if len(names) != total || !slices.IsSorted(names) || len(slices.Compact(slices.Clone(names))) != total {
		t.Errorf("%d names, want %d sorted ones", len(names), total)
	}

	q.PrincipalQuery = proto.String("USER-00")
	c.eval(http.StatusBadRequest, q) // the token is for another query
	q.PageToken, q.Limit = nil, nil
	page := c.eval(200, q)
	if page.GetTotal() != 100 || len(page.GetDecisions()) != 50 || page.NextPageToken == nil {
		t.Fatalf("query: %d of %d", len(page.GetDecisions()), page.GetTotal())
	}
	q.PageToken = page.NextPageToken
	if next := c.eval(200, q); next.GetDecisions()[0].GetPrincipal() != "user-0050" || next.NextPageToken != nil {
		t.Errorf("second page = %s", decisionNames(next))
	}
	save("y")
	c.eval(http.StatusConflict, q)
}
