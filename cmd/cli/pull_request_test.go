// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLI_ItemsUpdateAndClosePR(t *testing.T) {
	var gotPath string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.Method + " " + r.URL.Path
		gotBody = nil
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"repo": "org/app", "number": 5, "changed": true,
			"old": map[string]any{"title": "Old title", "body": "Old body"},
			"new": map[string]any{"title": "New title", "body": "New body"},
		})
	}))
	defer srv.Close()
	tokFile := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tokFile, []byte("flk_cli_tok\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		root := newTestRoot(t, srv.URL, tokFile)
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetArgs(args)
		err := root.Execute()
		return out.String(), err
	}

	out, err := run("items", "update-pr", "wi_1", "--dry-run")
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "POST /v1/items/wi_1/update-pr" || gotBody["dry_run"] != true {
		t.Fatalf("request = %s %v", gotPath, gotBody)
	}
	for _, want := range []string{"would update org/app#5", "Old title", "Old body", "New title", "New body"} {
		if !strings.Contains(out, want) {
			t.Errorf("dry-run output lacks %q: %s", want, out)
		}
	}

	if out, err = run("items", "update-pr", "wi_1"); err != nil || out != "updated org/app#5\n" || gotBody["dry_run"] != false {
		t.Fatalf("out=%q err=%v body=%v", out, err, gotBody)
	}

	if out, err = run("items", "close-pr", "wi_1", "--comment", "Superseded"); err != nil || out != "closed org/app#5\n" {
		t.Fatalf("out=%q err=%v", out, err)
	}
	if gotPath != "POST /v1/items/wi_1/close-pr" || gotBody["comment"] != "Superseded" {
		t.Fatalf("request = %s %v", gotPath, gotBody)
	}

	if _, err = run("items", "close-pr", "wi_1"); err == nil {
		t.Fatal("close-pr without --comment must fail")
	}
}

func TestCLI_ApproveCommit(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody = nil
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "wi_1", "current_step_id": "pr_open", "approved_commit": gotBody["commit"]})
	}))
	defer srv.Close()
	tokFile := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tokFile, []byte("flk_cli_tok\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args   []string
		commit any
		out    string
	}{
		{[]string{"--commit", "abc"}, "abc", "approved commit abc for wi_1 (still at pr_open)\n"},
		{[]string{"--commit", ""}, "", "approved commit  for wi_1 (still at pr_open)\n"}, // the server refuses it
		{nil, nil, "approved wi_1 -> pr_open\n"},
	} {
		root := newTestRoot(t, srv.URL, tokFile)
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetArgs(append([]string{"approve", "wi_1"}, tc.args...))
		if err := root.Execute(); err != nil {
			t.Fatal(err)
		}
		if gotBody["commit"] != tc.commit || out.String() != tc.out {
			t.Errorf("%v: body=%v out=%q", tc.args, gotBody, out.String())
		}
	}
}

func TestCLI_ItemsAdoptPR(t *testing.T) {
	var gotPath string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.Method + " " + r.URL.Path
		gotBody = nil
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"already_adopted": false,
			"work_item": map[string]any{
				"id": "wi_ad", "current_step_id": "stp_df_github_pr_open",
				"fields": map[string]any{"github_pr_url": "https://github.com/org/app/pull/42", "github_pr_head_sha": "abc123"},
			},
		})
	}))
	defer srv.Close()
	tokFile := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tokFile, []byte("flk_cli_tok\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		root := newTestRoot(t, srv.URL, tokFile)
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetArgs(args)
		err := root.Execute()
		return out.String(), err
	}

	out, err := run("items", "adopt-pr", "ins_1", "42", "--title", "Bump lib", "--priority", "high")
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "POST /v1/instances/ins_1/adopt-pr" || gotBody["pr_number"] != float64(42) || gotBody["title"] != "Bump lib" || gotBody["priority"] != "high" {
		t.Fatalf("request = %s %v", gotPath, gotBody)
	}
	if _, ok := gotBody["description"]; ok {
		t.Fatalf("empty description sent: %v", gotBody)
	}
	for _, want := range []string{"adopted as wi_ad", "stp_df_github_pr_open", "https://github.com/org/app/pull/42", "flow approve wi_ad --commit abc123"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q: %s", want, out)
		}
	}
	if _, err := run("items", "adopt-pr", "ins_1", "zero"); err == nil {
		t.Fatal("non-numeric pr number must fail")
	}
}
