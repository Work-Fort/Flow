// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestCLI_MilestonesAndItemPlanning(t *testing.T) {
	type call struct {
		method, path, query string
		body                map[string]any
	}
	var calls []call
	milestone := map[string]any{"id": "mst_1", "key": "m1", "status": "active", "position": 1, "scope_type": "project", "scope_id": "prj"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		calls = append(calls, call{r.Method, r.URL.Path, r.URL.RawQuery, body})
		switch {
		case r.URL.Path == "/v1/milestones" && r.Method == http.MethodGet,
			r.URL.Path == "/v1/milestones/reorder":
			_ = json.NewEncoder(w).Encode([]any{milestone})
		case r.URL.Path == "/v1/milestones/mst_1/complete":
			_ = json.NewEncoder(w).Encode(map[string]any{"milestone": milestone, "carry_over_milestone_id": "mst_2", "carried_items": 3, "promoted_milestone_id": "mst_3"})
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(r.URL.Path, "/items") && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": "wi_a", "horizon": "active", "milestone_id": "mst_1", "title": "A"},
				{"id": "wi_b", "horizon": "planned", "milestone_id": "mst_2", "title": "B"},
			})
		case strings.HasSuffix(r.URL.Path, "/links"):
			_ = json.NewEncoder(w).Encode(map[string]any{"children": []any{milestone}, "parents": []any{}})
		case strings.HasPrefix(r.URL.Path, "/v1/milestones"):
			_ = json.NewEncoder(w).Encode(milestone)
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "wi_x", "current_step_id": "stp"})
		}
	}))
	defer srv.Close()
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("flk_cli_tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		t.Helper()
		root := newTestRoot(t, srv.URL, tokenFile)
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetArgs(args)
		if err := root.Execute(); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return out.String()
	}
	last := func() call { return calls[len(calls)-1] }
	wantBody := func(want map[string]any) {
		t.Helper()
		got, _ := json.Marshal(last().body)
		exp, _ := json.Marshal(want)
		if string(got) != string(exp) {
			t.Fatalf("%s %s body = %s, want %s", last().method, last().path, got, exp)
		}
	}

	run("milestones", "create", "m1", "--scope", "project", "--scope-id", "prj", "--active", "--target-date", "2027-01-31")
	wantBody(map[string]any{"key": "m1", "name": "m1", "scope_id": "prj", "scope_type": "project", "status": "active", "target_date": "2027-01-31T00:00:00Z"})
	run("milestones", "list", "--scope", "org", "--status", "active")
	if got := last().query; got != "scope_type=org&status=active" {
		t.Fatalf("list query = %q", got)
	}
	run("milestones", "activate", "mst_1", "--position", "2")
	wantBody(map[string]any{"position": 2})
	out := run("milestones", "complete", "mst_1", "--carry-over", "mst_2", "--no-promote")
	wantBody(map[string]any{"carry_over_milestone_id": "mst_2", "promote_next": false})
	if !strings.Contains(out, "carried 3 open item(s) to mst_2") || !strings.Contains(out, "promoted mst_3") {
		t.Fatalf("complete output = %q", out)
	}
	run("milestones", "reorder", "mst_2", "mst_1", "--scope", "team", "--scope-id", "t1", "--status", "active")
	wantBody(map[string]any{"milestone_ids": []string{"mst_2", "mst_1"}, "scope_id": "t1", "scope_type": "team", "status": "active"})
	run("milestones", "update", "mst_1", "--name", "New", "--clear-target-date")
	wantBody(map[string]any{"clear_target_date": true, "name": "New"})
	run("milestones", "delete", "mst_1")
	if c := last(); c.method != http.MethodDelete || c.path != "/v1/milestones/mst_1" {
		t.Fatalf("delete = %+v", c)
	}
	out = run("milestones", "items", "mst_1")
	if !strings.Contains(out, "-- active cutline --") {
		t.Fatalf("items output has no cutline: %q", out)
	}
	if got := last().query; got != "" {
		t.Fatalf("items query = %q, want none (linked items by default)", got)
	}
	run("milestones", "items", "mst_1", "--direct")
	if got := last().query; got != "include_linked=false" {
		t.Fatalf("items --direct query = %q", got)
	}
	out = run("milestones", "link", "mst_ga", "mst_1")
	if c := last(); c.method != http.MethodPost || c.path != "/v1/milestones/mst_ga/links" {
		t.Fatalf("link = %+v", c)
	}
	wantBody(map[string]any{"child_milestone_id": "mst_1"})
	if !strings.Contains(out, "linked mst_1 below mst_ga") {
		t.Fatalf("link output = %q", out)
	}
	run("milestones", "unlink", "mst_ga", "mst_1")
	if c := last(); c.method != http.MethodDelete || c.path != "/v1/milestones/mst_ga/links/mst_1" {
		t.Fatalf("unlink = %+v", c)
	}
	out = run("milestones", "links", "mst_ga")
	if c := last(); c.method != http.MethodGet || c.path != "/v1/milestones/mst_ga/links" {
		t.Fatalf("links = %+v", c)
	}
	if !strings.Contains(out, "Parents:\n  (none)") || !strings.Contains(out, "Children:") || !strings.Contains(out, "mst_1") {
		t.Fatalf("links output = %q", out)
	}

	out = run("items", "unlink", "wi_x", "--adapter", "flow", "--type", "blocked_by", "--external-id", "wi_a")
	if c := last(); c.method != http.MethodDelete || c.path != "/v1/items/wi_x/links" || c.query != "adapter=flow&external_id=wi_a&service_type=blocked_by" {
		t.Fatalf("items unlink = %+v", c)
	}
	if !strings.Contains(out, "unlinked flow/blocked_by wi_a from wi_x") {
		t.Fatalf("items unlink output = %q", out)
	}

	run("items", "create", "ins", "--title", "T", "--milestone", "mst_1", "--after", "wi_a")
	wantBody(map[string]any{"after_item_id": "wi_a", "milestone_id": "mst_1", "priority": "normal", "title": "T"})
	run("items", "create", "ins", "--title", "T", "--icebox")
	wantBody(map[string]any{"bucket": "icebox", "priority": "normal", "title": "T"})
	run("items", "update", "wi_x", "--clear-milestone", "--before", "wi_b")
	wantBody(map[string]any{"before_item_id": "wi_b", "milestone_id": ""})
	run("items", "update", "wi_x", "--unicebox")
	wantBody(map[string]any{"bucket": "backlog"})
	run("items", "update", "wi_x", "--bucket", "icebox")
	wantBody(map[string]any{"bucket": "icebox"})
	run("items", "list", "ins", "--active")
	if got := last().query; got != "horizon=active" {
		t.Fatalf("list query = %q", got)
	}
	run("items", "list", "ins", "--horizon", "planned", "--milestone", "mst_2", "--include-icebox", "--bucket", "backlog")
	q := map[string]bool{}
	for _, kv := range strings.Split(last().query, "&") {
		q[kv] = true
	}
	if !reflect.DeepEqual(q, map[string]bool{"horizon=planned": true, "milestone_id=mst_2": true, "include_icebox=true": true, "bucket=backlog": true}) {
		t.Fatalf("list query = %q", last().query)
	}

	for _, args := range [][]string{
		{"items", "update", "wi_x", "--icebox", "--unicebox"},
		{"items", "update", "wi_x", "--milestone", "m", "--clear-milestone"},
		{"items", "update", "wi_x", "--before", "a", "--after", "b"},
		{"items", "list", "ins", "--active", "--horizon", "planned"},
		{"milestones", "complete", "mst_1", "--promote-next", "--no-promote"},
	} {
		root := newTestRoot(t, srv.URL, tokenFile)
		root.SetOut(&bytes.Buffer{})
		root.SetArgs(args)
		if err := root.Execute(); err == nil {
			t.Errorf("%v: want an error", args)
		}
	}
}
