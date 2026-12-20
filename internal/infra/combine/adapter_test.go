// SPDX-License-Identifier: Apache-2.0
package combine

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestAdapter_PublishBranchAndIssuesPRs(t *testing.T) {
	var seenAuth []string
	var gotPath string
	var gotReq map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = append(seenAuth, r.Header.Get("Authorization"))
		gotPath = r.URL.Path
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/org/app/upstream/publish":
			_ = json.NewDecoder(r.Body).Decode(&gotReq)
			_ = json.NewEncoder(w).Encode(domain.PublishBranchResult{
				Branch:         "feat/x",
				Commit:         "abc1234",
				UpstreamBranch: "feat/x",
				UpstreamURL:    "https://github.com/org/app.git",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/org/app/issues":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(issuePayload{Number: 7, Title: "Test", Status: "open"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/org/app/pulls/12":
			_ = json.NewEncoder(w).Encode(prPayload{Number: 12, Title: "PR", SourceBranch: "feat/x", TargetBranch: "master", Status: "merged"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	tokFile := filepath.Join(t.TempDir(), "cbk")
	if err := os.WriteFile(tokFile, []byte("cbk_tok_1"), 0600); err != nil {
		t.Fatal(err)
	}

	ad, err := New(Config{BaseURL: srv.URL, TokenFile: tokFile})
	if err != nil {
		t.Fatal(err)
	}

	res, err := ad.PublishBranch(context.Background(), domain.PublishBranchInput{
		Repo: "org/app", Branch: "feat/x",
	})
	if err != nil {
		t.Fatalf("PublishBranch: %v", err)
	}
	if res.Commit != "abc1234" || gotPath != "/api/v1/repos/org/app/upstream/publish" || gotReq["branch"] != "feat/x" {
		t.Fatalf("unexpected publish res=%+v path=%s req=%+v", res, gotPath, gotReq)
	}

	if err := os.WriteFile(tokFile, []byte("cbk_tok_2"), 0600); err != nil {
		t.Fatal(err)
	}
	pr, err := ad.GetPullRequest(context.Background(), "org/app", 12)
	if err != nil {
		t.Fatalf("GetPullRequest: %v", err)
	}
	if !pr.Merged || pr.SourceBranch != "feat/x" {
		t.Fatalf("pr = %+v", pr)
	}
	if len(seenAuth) != 2 || seenAuth[0] != "Bearer cbk_tok_1" || seenAuth[1] != "Bearer cbk_tok_2" {
		t.Fatalf("seenAuth = %+v, want dynamic token reload", seenAuth)
	}
}

// TestAdapter_PublishBranchLease checks the JSON sent to Combine: the lease is
// called force_with_lease, and is left out when not set.
func TestAdapter_PublishBranchLease(t *testing.T) {
	var got []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		got = append(got, req)
		_ = json.NewEncoder(w).Encode(domain.PublishBranchResult{Branch: "feat/x", Commit: "abc"})
	}))
	defer srv.Close()
	ad, err := New(Config{BaseURL: srv.URL, Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	lease := strings.Repeat("a", 40)
	for _, in := range []domain.PublishBranchInput{
		{Repo: "org/app", Branch: "feat/x"},
		{Repo: "org/app", Branch: "feat/x", UpstreamBranch: "up", ForceWithLease: " " + lease + " "},
	} {
		if _, err := ad.PublishBranch(context.Background(), in); err != nil {
			t.Fatal(err)
		}
	}
	if len(got) != 2 {
		t.Fatalf("requests = %v", got)
	}
	if want := map[string]any{"branch": "feat/x", "dry_run": false}; !reflect.DeepEqual(got[0], want) {
		t.Errorf("without a lease sent %v, want %v", got[0], want)
	}
	if want := map[string]any{"branch": "feat/x", "upstream_branch": "up", "force_with_lease": lease, "dry_run": false}; !reflect.DeepEqual(got[1], want) {
		t.Errorf("with a lease sent %v, want %v", got[1], want)
	}
}
