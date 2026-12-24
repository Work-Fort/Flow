// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

type taggedItem struct {
	ID          string   `json:"id"`
	Tags        []string `json:"tags"`
	Description string   `json:"description"`
}

// TestTags sets, filters and reads the tags of work items through REST and MCP.
func TestTags(t *testing.T) {
	f := setupMCP(t)
	c := harness.NewClient(f.env.Daemon.BaseURL(), f.env.Daemon.SignJWT("svc-tags", "tagger", "Tagger", "service"))
	var inst struct {
		ID string `json:"id"`
	}
	expect(t, c, http.StatusCreated, "POST", "/v1/instances", map[string]any{"template_id": f.templateID, "team_id": "t", "name": "tags"}, &inst)
	items := "/v1/instances/" + inst.ID + "/items"
	create := func(body map[string]any) taggedItem {
		t.Helper()
		var w taggedItem
		expect(t, c, http.StatusCreated, "POST", items, body, &w)
		return w
	}
	both := create(map[string]any{"title": "both", "tags": []string{" GA ", "docs", "ga"}})
	if !slices.Equal(both.Tags, []string{"docs", "ga"}) {
		t.Fatalf("created with tags %v", both.Tags)
	}
	plain := create(map[string]any{"title": "plain"})
	var viaMCP taggedItem
	f.callDecode(t, "create_work_item", map[string]any{"instance_id": inst.ID, "title": "mcp", "tags": []string{"docs"}}, &viaMCP)

	// Refused with 422 naming the tag, and nothing changes.
	for path, body := range map[string]map[string]any{
		"POST " + items:                {"title": "x", "tags": []string{"a b"}},
		"PATCH /v1/items/" + both.ID:   {"title": "x", "add_tags": []string{"a b"}},
		"PATCH /v1/items/" + plain.ID:  {"tags": []string{"a b"}},
		"PATCH /v1/items/" + viaMCP.ID: {"remove_tags": []string{"a b"}},
	} {
		method, path, _ := strings.Cut(path, " ")
		st, raw, _ := c.Do(method, path, body, nil)
		if st != http.StatusUnprocessableEntity || !strings.Contains(string(raw), "a b") {
			t.Errorf("%s %s = %d %s", method, path, st, raw)
		}
	}

	// Filters: repeated and comma-separated tags mean all of them.
	list := func(path string) []string {
		t.Helper()
		var got []taggedItem
		expect(t, c, http.StatusOK, "GET", path, nil, &got)
		return taggedIDs(got)
	}
	search := func(query string) []string {
		t.Helper()
		var got struct {
			Items []taggedItem `json:"items"`
			Total int          `json:"total"`
		}
		expect(t, c, http.StatusOK, "GET", "/v1/items?"+query, nil, &got)
		if got.Total != len(got.Items) {
			t.Errorf("%s: total %d of %d items", query, got.Total, len(got.Items))
		}
		for _, it := range got.Items {
			if it.ID == both.ID && !slices.Equal(it.Tags, []string{"docs", "ga"}) {
				t.Errorf("%s: row has tags %v", query, it.Tags)
			}
		}
		return taggedIDs(got.Items)
	}
	want := func(what string, got []string, ids ...string) {
		t.Helper()
		slices.Sort(ids)
		if !slices.Equal(got, ids) {
			t.Errorf("%s = %v, want %v", what, got, ids)
		}
	}
	want("list", list(items), both.ID, plain.ID, viaMCP.ID)
	want("list docs", list(items+"?tag=Docs"), both.ID, viaMCP.ID)
	want("list docs and ga", list(items+"?tag=docs&tag=ga"), both.ID)
	want("list docs,ga", list(items+"?tag=docs,ga"), both.ID)
	scope := "instance_id=" + url.QueryEscape(inst.ID)
	want("search docs", search(scope+"&tag=docs"), both.ID, viaMCP.ID)
	want("search docs and ga", search(scope+"&tag=docs&tag=ga"), both.ID)
	want("search unused", search(scope+"&tag=unused"))
	expect(t, c, http.StatusUnprocessableEntity, "GET", "/v1/items?tag=a%20b", nil, nil)
	var listed []taggedItem
	f.callDecode(t, "list_work_items", map[string]any{"instance_id": inst.ID, "tags": []string{"docs", "ga"}}, &listed)
	want("MCP list", taggedIDs(listed), both.ID)
	var found struct {
		Items []taggedItem `json:"items"`
	}
	f.callDecode(t, "search_work_items", map[string]any{"instance_id": inst.ID, "tags": []string{"docs", "ga"}}, &found)
	want("MCP search", taggedIDs(found.Items), both.ID)
	if len(found.Items) == 1 && !slices.Equal(found.Items[0].Tags, []string{"docs", "ga"}) {
		t.Errorf("MCP search row has tags %v", found.Items[0].Tags)
	}

	type counts struct {
		TagCounts []map[string]any `json:"tag_counts"`
	}
	wantCounts := []map[string]any{{"tag": "docs", "count": 2.0}, {"tag": "ga", "count": 1.0}}
	var viaREST, status counts
	expect(t, c, http.StatusOK, "GET", "/v1/instances/"+inst.ID, nil, &viaREST)
	f.callDecode(t, "get_instance_status", map[string]any{"id": inst.ID}, &status)
	if !reflect.DeepEqual(viaREST.TagCounts, wantCounts) || !reflect.DeepEqual(status.TagCounts, wantCounts) {
		t.Errorf("tag counts = %v and %v, want %v", viaREST, status, wantCounts)
	}

	// Edits, each audited once with its actor. The API leaves out what an event
	// recorded; TestEditWorkItem_Audit checks that.
	var got taggedItem
	expect(t, c, http.StatusOK, "PATCH", "/v1/items/"+both.ID, map[string]any{
		"description": "private text", "add_tags": []string{"BUG"}, "remove_tags": []string{"ga"},
	}, &got)
	if !slices.Equal(got.Tags, []string{"bug", "docs"}) {
		t.Errorf("after an edit: %v", got.Tags)
	}
	got = taggedItem{}
	f.callDecode(t, "update_work_item", map[string]any{"id": both.ID, "tags": []string{}}, &got)
	if len(got.Tags) != 0 {
		t.Errorf("after clearing: %v", got.Tags)
	}
	expect(t, c, http.StatusOK, "PATCH", "/v1/items/"+both.ID, map[string]any{"title": "both"}, nil) // no change
	st, raw, err := c.GetJSON("/v1/audit?event_type=work_item_updated&workflow_id="+inst.ID, nil)
	if err != nil || st != http.StatusOK {
		t.Fatalf("audit = %d, %v: %s", st, err, raw)
	}
	if n := strings.Count(string(raw), "work_item_updated"); n != 2 {
		t.Errorf("%d work_item_updated events, want 2: %s", n, raw)
	}
	for _, s := range []string{"tagger", "mcp-agent"} {
		if !strings.Contains(string(raw), s) {
			t.Errorf("the audit log lacks %q: %s", s, raw)
		}
	}
	if strings.Contains(string(raw), "private text") {
		t.Errorf("the audit log has the description: %s", raw)
	}
}

func taggedIDs(items []taggedItem) []string {
	ids := []string{}
	for _, w := range items {
		ids = append(ids, w.ID)
	}
	slices.Sort(ids)
	return ids
}
