// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

type searchPRLink struct {
	Forge         string `json:"forge"`
	Repo          string `json:"repo"`
	Number        int64  `json:"number"`
	URL           string `json:"url"`
	State         string `json:"state"`
	CombineRepo   string `json:"combine_repo"`
	CombineBranch string `json:"combine_branch"`
}

type searchPRResult struct {
	Items []struct {
		ID         string        `json:"id"`
		ActionKind string        `json:"action_kind"`
		PR         *searchPRLink `json:"pr"`
	} `json:"items"`
	Total int `json:"total"`
}

func (r searchPRResult) ids() []string {
	var out []string
	for _, it := range r.Items {
		out = append(out, it.ID)
	}
	slices.Sort(out)
	return out
}

// TestSearchWorkItems_PRLink checks the pr object of GET /v1/items rows and the
// pr_repo, pr_number and has_pr filters, over REST and MCP: an item with a
// GitHub PR, one with only a Combine branch (before publish) and one with no
// link.
func TestSearchWorkItems_PRLink(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)
	tok := env.Daemon.SignJWT("usr-lead", "lead", "Lead", "user")
	c := harness.NewClient(env.Daemon.BaseURL(), tok)

	var inst struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "t", "name": "prs",
		"integration_configs": []map[string]any{
			{"adapter_type": "combine", "config": map[string]any{"repo": "app"}},
			{"adapter_type": "github", "config": map[string]any{"repo": "Acme/App", "default_base": "master"}},
		},
	}, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: %d %s %v", status, body, err)
	}
	create := func(title string, fields map[string]any) string {
		t.Helper()
		var item struct {
			ID string `json:"id"`
		}
		if status, body, err := c.PostJSON("/v1/instances/"+inst.ID+"/items", map[string]any{
			"title": title, "assigned_agent_id": "lead", "fields": fields,
		}, &item); err != nil || status != http.StatusCreated {
			t.Fatalf("create %s: %d %s %v", title, status, body, err)
		}
		return item.ID
	}
	withPR := create("with PR", map[string]any{
		"combine_branch": "feat/a", "github_pr_number": 42,
		"github_pr_url": "https://github.com/Acme/App/pull/42", "github_pr_state": "open",
	})
	branchOnly := create("branch only", map[string]any{"combine_repo": "app-fork", "combine_branch": "feat/b"})
	noLink := create("no link", map[string]any{"requester": "lead"})

	search := func(query string) searchPRResult {
		t.Helper()
		var res searchPRResult
		if status, body, err := c.GetJSON("/v1/items?"+query, &res); err != nil || status != http.StatusOK {
			t.Fatalf("GET /v1/items?%s: %d %s %v", query, status, body, err)
		}
		return res
	}

	all := search("instance_id=" + inst.ID)
	if all.Total != 3 {
		t.Fatalf("all = %+v", all)
	}
	byID := map[string]*searchPRLink{}
	for _, it := range all.Items {
		byID[it.ID] = it.PR
	}
	if got := byID[withPR]; got == nil || *got != (searchPRLink{
		Forge: "github", Repo: "Acme/App", Number: 42, URL: "https://github.com/Acme/App/pull/42", State: "open",
		CombineRepo: "app", CombineBranch: "feat/a",
	}) {
		t.Errorf("with PR: pr = %+v", got)
	}
	if got := byID[branchOnly]; got == nil || *got != (searchPRLink{
		Forge: "github", Repo: "Acme/App", CombineRepo: "app-fork", CombineBranch: "feat/b",
	}) {
		t.Errorf("branch only: pr = %+v", got)
	}
	if got := byID[noLink]; got != nil {
		t.Errorf("no link: pr = %+v, want absent", got)
	}

	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"has_pr=true", []string{withPR, branchOnly}},
		{"pr_repo=acme/app", []string{withPR, branchOnly}},
		{"pr_repo=app-fork", []string{branchOnly}},
		{"pr_repo=other/repo,app-fork", []string{branchOnly}},
		{"pr_number=42", []string{withPR}},
		{"pr_number=7,42&pr_repo=Acme/App", []string{withPR}},
		{"pr_number=7", nil},
		{"needs_my_action=true&has_pr=true", []string{withPR, branchOnly}},
		{"needs_my_action=true&pr_number=42", []string{withPR}},
	} {
		want := slices.Clone(tc.want)
		slices.Sort(want)
		got := search("instance_id=" + inst.ID + "&" + tc.query)
		if !slices.Equal(got.ids(), want) || got.Total != len(want) {
			t.Errorf("%s: ids=%v total=%d, want %v", tc.query, got.ids(), got.Total, want)
		}
	}
	// Pagination applies after the PR filters.
	if got := search("instance_id=" + inst.ID + "&has_pr=true&limit=1"); got.Total != 2 || len(got.Items) != 1 {
		t.Errorf("has_pr limit=1: %+v", got)
	}
	if status, body, _ := c.GetJSON("/v1/items?pr_number=abc", nil); status != http.StatusUnprocessableEntity {
		t.Errorf("pr_number=abc: %d %s, want 422", status, body)
	}

	mcp := harness.NewMCPClient(env.Daemon.BaseURL()+"/mcp", tok)
	if err := mcp.Initialize(); err != nil {
		t.Fatalf("mcp initialize: %v", err)
	}
	text, err := mcp.Call("search_work_items", map[string]any{
		"instance_id": inst.ID, "has_pr": true, "pr_repo": "acme/app", "pr_number": "42",
	})
	var mcpRes searchPRResult
	if err != nil || json.Unmarshal([]byte(text), &mcpRes) != nil || mcpRes.Total != 1 ||
		mcpRes.Items[0].ID != withPR || mcpRes.Items[0].PR == nil || mcpRes.Items[0].PR.Number != 42 ||
		mcpRes.Items[0].PR.Repo != "Acme/App" {
		t.Fatalf("search_work_items = %s, %v", text, err)
	}
}
