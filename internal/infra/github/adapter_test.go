// SPDX-License-Identifier: Apache-2.0
package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestAdapter_TokenReloadAndDistinctMergedState(t *testing.T) {
	var seenAuth []string
	var closedUnmerged bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = append(seenAuth, r.Header.Get("Authorization"))
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repos/Work-Fort/Flow/pulls":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number":   99,
				"title":    "feat: cli",
				"state":    "open",
				"merged":   false,
				"html_url": "https://github.com/Work-Fort/Flow/pull/99",
				"head":     map[string]any{"ref": "feat/cli", "sha": "deadbeef"},
				"base":     map[string]any{"ref": "master"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/Work-Fort/Flow/pulls/99":
			merged := !closedUnmerged
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number":   99,
				"title":    "feat: cli",
				"state":    "closed",
				"merged":   merged,
				"html_url": "https://github.com/Work-Fort/Flow/pull/99",
				"head":     map[string]any{"ref": "feat/cli", "sha": "deadbeef"},
				"base":     map[string]any{"ref": "master"},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	tokFile := filepath.Join(t.TempDir(), "gh_tok")
	if err := os.WriteFile(tokFile, []byte("ghp_one\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ad, err := New(Config{APIBaseURL: srv.URL, TokenFile: tokFile})
	if err != nil {
		t.Fatal(err)
	}

	pr, err := ad.CreatePullRequest(context.Background(), domain.CreatePullRequestInput{
		Repo: "Work-Fort/Flow", Title: "feat: cli", SourceBranch: "feat/cli", TargetBranch: "master",
	})
	if err != nil {
		t.Fatalf("CreatePullRequest: %v", err)
	}
	if pr.Number != 99 || pr.HeadSHA != "deadbeef" || pr.Merged {
		t.Fatalf("pr = %+v", pr)
	}

	// Token rotation on disk + unmerged close check.
	if err := os.WriteFile(tokFile, []byte("ghp_two\n"), 0600); err != nil {
		t.Fatal(err)
	}
	closedUnmerged = true
	gotClosed, err := ad.GetPullRequest(context.Background(), "Work-Fort/Flow", 99)
	if err != nil {
		t.Fatal(err)
	}
	if gotClosed.State != "closed" || gotClosed.Merged {
		t.Fatalf("expected closed & !Merged, got %+v", gotClosed)
	}

	closedUnmerged = false
	gotMerged, err := ad.GetPullRequest(context.Background(), "Work-Fort/Flow", 99)
	if err != nil {
		t.Fatal(err)
	}
	if !gotMerged.Merged {
		t.Fatalf("expected Merged=true, got %+v", gotMerged)
	}

	if len(seenAuth) != 3 || seenAuth[0] != "Bearer ghp_one" || seenAuth[1] != "Bearer ghp_two" {
		t.Fatalf("seenAuth = %+v", seenAuth)
	}
}
