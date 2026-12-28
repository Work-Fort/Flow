// SPDX-License-Identifier: Apache-2.0
package daemon_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	daemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/workflow"
)

const (
	wiVoid = "wi_0519fceb"
	wiSF   = "wi_531ebec5"
)

// matchFixture has one instance per product and one without a repository.
type matchFixture struct {
	t     *testing.T
	store domain.Store
}

func newMatchFixture(t *testing.T) *matchFixture {
	t.Helper()
	ctx := context.Background()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := workflow.SeedBuiltinTemplates(ctx, store); err != nil {
		t.Fatal(err)
	}
	for id, configs := range map[string]map[string]string{
		"ins_void": {"combine": `{"repo":"voidable"}`, "github": `{"repo":"Work-Fort/Voidable","auto_close_on_pr_merge":true}`},
		"ins_sf":   {"combine": `{"repo":"sharkfin"}`, "github": `{"repo":"Work-Fort/Sharkfin","auto_close_on_pr_merge":true}`},
		"ins_rt":   {"runtime": `{"repo":"/srv/Sharkfin.git"}`},
		"ins_none": {"chat": `{"channel":"c"}`},
	} {
		inst := &domain.WorkflowInstance{ID: id, TemplateID: workflow.BuiltinDualForgeSDLCTemplateID, TemplateVersion: 1, TeamID: "t", Name: id}
		for adapter, cfg := range configs {
			inst.IntegrationConfigs = append(inst.IntegrationConfigs, domain.IntegrationConfig{
				ID: "ic_" + id + adapter, InstanceID: id, AdapterType: adapter, Config: json.RawMessage(cfg),
			})
		}
		if err := store.CreateInstance(ctx, inst); err != nil {
			t.Fatal(err)
		}
	}
	return &matchFixture{t: t, store: store}
}

func (f *matchFixture) item(id, instance, fields string) {
	f.t.Helper()
	if fields == "" {
		fields = `{}`
	}
	if err := f.store.CreateWorkItem(context.Background(), &domain.WorkItem{
		ID: id, InstanceID: instance, Title: "x", CurrentStepID: "stp_df_github_pr_open",
		Priority: domain.PriorityNormal, Fields: json.RawMessage(fields),
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *matchFixture) link(id, adapter, serviceType, extID string) {
	f.t.Helper()
	if err := f.store.UpsertExternalLink(context.Background(), &domain.ExternalLink{
		WorkItemID: id, Adapter: adapter, ServiceType: serviceType, ExternalID: extID,
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *matchFixture) fields(id string) map[string]any {
	f.t.Helper()
	wi, err := f.store.GetWorkItem(context.Background(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	m := map[string]any{}
	if err := json.Unmarshal(wi.Fields, &m); err != nil {
		f.t.Fatal(err)
	}
	return m
}

func (f *matchFixture) links(id string) []string {
	f.t.Helper()
	ls, err := f.store.ListExternalLinks(context.Background(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	out := []string{}
	for _, l := range ls {
		out = append(out, l.Adapter+" "+l.ServiceType+" "+l.ExternalID)
	}
	return out
}

// untouched returns a check that an item is exactly as it is now.
func (f *matchFixture) untouched(id string) func() {
	f.t.Helper()
	get := func() (*domain.WorkItem, []string) {
		wi, err := f.store.GetWorkItem(context.Background(), id)
		if err != nil {
			f.t.Fatal(err)
		}
		return wi, f.links(id)
	}
	wi, links := get()
	return func() {
		f.t.Helper()
		if now, nowLinks := get(); !reflect.DeepEqual(wi, now) || !reflect.DeepEqual(links, nowLinks) {
			f.t.Errorf("%s changed:\n%+v %v\nto\n%+v %v", id, wi, links, now, nowLinks)
		}
	}
}

func (f *matchFixture) wantFields(id string, want map[string]any) {
	f.t.Helper()
	got := f.fields(id)
	for k, v := range want {
		if got[k] != v {
			f.t.Errorf("%s: %s = %v, want %v", id, k, got[k], v)
		}
	}
}

func (f *matchFixture) wantLinks(id string, want ...string) {
	f.t.Helper()
	if got := f.links(id); !slices.Equal(got, want) {
		f.t.Errorf("%s: links = %v, want %v", id, got, want)
	}
}

func (f *matchFixture) combine(event, repo string, object map[string]any) {
	f.t.Helper()
	key := "pull_request"
	if event == "issue_opened" || event == "issue_closed" {
		key = "issue"
	}
	h := daemon.HandleCombineWebhookWithStore(nil, nil, nil, f.store)
	if w := postCombine(f.t, h, event, map[string]any{"repository": map[string]any{"name": repo}, key: object}); w.Code != http.StatusNoContent {
		f.t.Fatalf("%s: status = %d", event, w.Code)
	}
}

func (f *matchFixture) github(event string, repo string, object map[string]any) {
	f.t.Helper()
	key := "pull_request"
	if event == "issues" {
		key = "issue"
	}
	body, _ := json.Marshal(map[string]any{"action": "x", "repository": map[string]any{"full_name": repo}, key: object})
	req := httptest.NewRequest(http.MethodPost, "/v1/webhooks/github", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-Hub-Signature-256", signGitHubPayload("sec", body))
	w := httptest.NewRecorder()
	svc := workflow.New(f.store, nil, evaluators.New())
	daemon.HandleGitHubWebhook(daemon.GitHubWebhookConfig{Secret: "sec", Store: f.store, Service: svc}).ServeHTTP(w, req)
	svc.WaitRules()
	if w.Code != http.StatusNoContent {
		f.t.Fatalf("%s: status = %d", event, w.Code)
	}
}

func pull(number int, branch, body string) map[string]any {
	return map[string]any{"number": number, "title": "A change", "body": body, "source_branch": branch}
}

// #flow#4279: sharkfin#222 named a Voidable item before its own one.
func TestCombineWebhook_PRTakesItsOwnReposItem(t *testing.T) {
	f := newMatchFixture(t)
	f.item(wiVoid, "ins_void", `{"combine_repo":"voidable","combine_branch":"feat/void","combine_pr_number":9,"combine_pr_state":"open"}`)
	f.item(wiSF, "ins_sf", `{"requester":"sharkfin-lead"}`)
	untouched := f.untouched(wiVoid)

	pr := pull(222, "feat/sf", "Needs "+wiVoid+" ("+wiVoid+"). Closes "+wiSF)
	for event, state := range map[string]string{"pull_request_opened": "open", "pull_request_merged": "merged"} {
		t.Run(event, func(t *testing.T) {
			f.t = t
			f.combine(event, "sharkfin", pr)
			untouched()
			f.wantLinks(wiSF, "combine pull_request sharkfin#222")
			f.wantFields(wiSF, map[string]any{
				"requester": "sharkfin-lead", "combine_repo": "sharkfin", "combine_branch": "feat/sf",
				"combine_pr_number": float64(222), "combine_pr_state": state,
			})
		})
	}
}

// A wrong link that is still there neither rewrites the item nor hides the
// right one.
func TestCombineWebhook_LinkedItemOfOtherRepo(t *testing.T) {
	f := newMatchFixture(t)
	f.item(wiVoid, "ins_void", `{"combine_repo":"voidable","combine_branch":"feat/void"}`)
	f.item(wiSF, "ins_sf", "")
	f.link(wiVoid, "combine", "pull_request", "sharkfin#222")
	untouched := f.untouched(wiVoid)
	f.combine("pull_request_merged", "sharkfin", pull(222, "feat/sf", wiVoid+" "+wiSF))
	untouched()
	f.wantLinks(wiSF, "combine pull_request sharkfin#222")
}

func TestCombineWebhook_LinkedItemKeepsItsBranch(t *testing.T) {
	f := newMatchFixture(t)
	f.item(wiSF, "ins_sf", `{"combine_repo":"Sharkfin","combine_branch":"feat/two","combine_pr_number":101,"combine_pr_state":"open"}`)
	f.link(wiSF, "combine", "pull_request", "sharkfin#100")
	f.link(wiSF, "combine", "pull_request", "sharkfin#101")

	f.combine("pull_request_closed", "sharkfin", pull(100, "feat/one", ""))
	f.wantFields(wiSF, map[string]any{"combine_branch": "feat/two", "combine_pr_number": float64(101), "combine_pr_state": "open"})

	f.combine("pull_request_merged", "sharkfin", pull(101, "feat/renamed", ""))
	f.wantFields(wiSF, map[string]any{
		"combine_repo": "Sharkfin", "combine_branch": "feat/two", "combine_pr_number": float64(101), "combine_pr_state": "merged",
	})
}

func TestCombineWebhook_PRMentionMatching(t *testing.T) {
	for name, c := range map[string]struct {
		instance, fields, linked string
		match                    bool
	}{
		"instance repo":               {instance: "ins_sf", match: true},
		"runtime repo":                {instance: "ins_rt", match: true},
		"repo field over instance":    {instance: "ins_void", fields: `{"combine_repo":" Sharkfin.git "}`, match: true},
		"same branch":                 {instance: "ins_sf", fields: `{"combine_branch":"refs/heads/feat/sf"}`, match: true},
		"same pull request, any case": {instance: "ins_sf", linked: "Sharkfin#222", match: true},
		"other branch":                {instance: "ins_sf", fields: `{"combine_branch":"feat/other"}`},
		"other pull request":          {instance: "ins_sf", linked: "sharkfin#100"},
		"other repo field":            {instance: "ins_sf", fields: `{"combine_repo":"voidable"}`},
		"other instance repo":         {instance: "ins_void"},
		"instance without a repo":     {instance: "ins_none"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newMatchFixture(t)
			f.item(wiSF, c.instance, c.fields)
			if c.linked != "" {
				f.link(wiSF, "combine", "pull_request", c.linked)
			}
			untouched := f.untouched(wiSF)
			f.combine("pull_request_opened", "sharkfin", pull(222, "feat/sf", wiSF))
			if !c.match {
				untouched()
				return
			}
			f.wantFields(wiSF, map[string]any{"combine_pr_number": float64(222), "combine_pr_state": "open"})
		})
	}
}

func TestCombineWebhook_IssueMentionMatching(t *testing.T) {
	f := newMatchFixture(t)
	const taken, none = "wi_aaaa0001", "wi_aaaa0002"
	f.item(wiVoid, "ins_void", `{"combine_repo":"voidable"}`)
	f.item(none, "ins_none", "")
	f.item(taken, "ins_sf", "")
	f.link(taken, "combine", "issue", "sharkfin#1")
	f.item(wiSF, "ins_sf", `{"combine_branch":"feat/sf"}`)
	checks := []func(){f.untouched(wiVoid), f.untouched(none), f.untouched(taken)}

	others := wiVoid + " " + none + " " + taken
	f.combine("issue_opened", "sharkfin", map[string]any{"number": 7, "title": others})
	f.wantLinks(wiSF)
	f.combine("issue_opened", "sharkfin", map[string]any{"number": 7, "title": others, "body": wiSF})
	for _, check := range checks {
		check()
	}
	f.wantLinks(wiSF, "combine issue sharkfin#7")
	f.wantFields(wiSF, map[string]any{
		"combine_repo": "sharkfin", "combine_branch": "feat/sf", "combine_issue_number": float64(7), "combine_issue_state": "open",
	})
}

func TestGitHubWebhook_MentionMatching(t *testing.T) {
	const taken, none = "wi_aaaa0001", "wi_aaaa0002"
	for event, kind := range map[string]string{"pull_request": "pull_request", "issues": "issue"} {
		t.Run(event, func(t *testing.T) {
			f := newMatchFixture(t)
			f.item(wiVoid, "ins_void", `{"github_repo":"Work-Fort/Voidable"}`)
			f.item(none, "ins_none", "")
			f.item(taken, "ins_sf", "")
			f.link(taken, "github", kind, "Work-Fort/Sharkfin#1")
			f.item(wiSF, "ins_sf", "")
			checks := []func(){f.untouched(wiVoid), f.untouched(none), f.untouched(taken)}

			object := map[string]any{
				"number": 7, "title": wiVoid, "body": none + " " + taken + " " + wiSF, "state": "closed", "merged": true,
				"html_url": "https://github.com/Work-Fort/Sharkfin/pull/7", "head": map[string]any{"ref": "feat/sf"},
			}
			f.github(event, "Work-Fort/Sharkfin", object)
			for _, check := range checks {
				check()
			}
			f.wantLinks(wiSF, "github "+kind+" Work-Fort/Sharkfin#7")
			if event == "issues" {
				f.wantFields(wiSF, map[string]any{"github_repo": "Work-Fort/Sharkfin", "github_issue_number": float64(7), "github_issue_state": "closed"})
				return
			}
			f.wantFields(wiSF, map[string]any{"github_pr_number": float64(7), "github_pr_merged": true})
			if wi, _ := f.store.GetWorkItem(context.Background(), wiSF); wi.CurrentStepID != "stp_df_done" {
				t.Errorf("step = %s, want stp_df_done", wi.CurrentStepID)
			}
		})
	}
}
