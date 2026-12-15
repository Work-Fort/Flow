// SPDX-License-Identifier: Apache-2.0
package github

import (
	"context"
	"encoding/json"
	"errors"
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

func TestAdapter_MergeHeadChanged(t *testing.T) {
	status, body := http.StatusConflict, `{"message":"Head branch was modified. Review and try the merge again."}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	ad, err := New(Config{APIBaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	in := domain.MergePullRequestInput{Repo: "o/r", Number: 1, SHA: "abc"}
	if _, err := ad.MergePullRequest(context.Background(), in); !errors.Is(err, domain.ErrPullRequestChanged) || !errors.Is(err, domain.ErrInvalidState) {
		t.Fatalf("409: err = %v", err)
	}
	status, body = http.StatusMethodNotAllowed, `{"message":"Pull Request is not mergeable"}`
	if _, err := ad.MergePullRequest(context.Background(), in); errors.Is(err, domain.ErrPullRequestChanged) || !errors.Is(err, domain.ErrInvalidState) {
		t.Fatalf("405: err = %v", err)
	}
}

func TestAdapter_ListCommitsBetween(t *testing.T) {
	status := "ahead"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r/compare/aaa...ccc" || r.URL.Query().Get("per_page") != "2" {
			t.Errorf("request = %s", r.URL)
		}
		_, _ = w.Write([]byte(`{"status":"` + status + `","total_commits":3,"commits":[
			{"sha":"b1","commit":{"message":"First\n\nBody"}},{"sha":"b2","commit":{"message":"Second"}},{"sha":"ccc","commit":{"message":"Third"}}]}`))
	}))
	defer srv.Close()
	ad, err := New(Config{APIBaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	got, total, err := ad.ListCommitsBetween(context.Background(), "o/r", "aaa", "ccc", 2)
	if err != nil || total != 3 || len(got) != 2 || got[0] != (domain.ForgeCommit{SHA: "b1", Subject: "First"}) {
		t.Fatalf("got %+v total=%d err=%v", got, total, err)
	}
	for _, status = range []string{"diverged", "behind"} {
		if _, _, err := ad.ListCommitsBetween(context.Background(), "o/r", "aaa", "ccc", 2); !errors.Is(err, domain.ErrInvalidState) {
			t.Fatalf("%s: err = %v", status, err)
		}
	}
}
