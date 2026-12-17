// SPDX-License-Identifier: Apache-2.0
package combine

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

type recordedRequest struct {
	method string
	path   string
	query  string
	actor  string
	body   map[string]any
}

func upstreamServer(t *testing.T, status int, resp any) (*Adapter, *recordedRequest) {
	t.Helper()
	rec := &recordedRequest{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.method, rec.path, rec.query = r.Method, r.URL.Path, r.URL.RawQuery
		rec.actor = r.Header.Get(actorHeader)
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&rec.body)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)
	ad, err := New(Config{BaseURL: srv.URL, Token: "cbk_test"})
	if err != nil {
		t.Fatal(err)
	}
	return ad, rec
}

var samplePR = map[string]any{
	"number": 42, "title": "Bump x", "body": "raw", "state": "open", "merged": false, "draft": true,
	"author": "dependabot[bot]", "author_association": "NONE", "source_branch": "dependabot/x",
	"target_branch": "master", "head_sha": "aaa", "base_sha": "bbb", "merge_sha": "",
	"url": "https://github.com/org/app/pull/42", "head_repo": "org/app", "mergeable": true, "mergeable_state": "clean",
}

func TestUpstreamPR_Get(t *testing.T) {
	ad, rec := upstreamServer(t, http.StatusOK, samplePR)
	pr, err := ad.GetUpstreamPullRequest(context.Background(), "app", 42)
	if err != nil {
		t.Fatal(err)
	}
	if rec.method != http.MethodGet || rec.path != "/api/v1/repos/app/upstream/prs/42" {
		t.Fatalf("request = %s %s", rec.method, rec.path)
	}
	if pr.Number != 42 || pr.State != "open" || pr.Merged || !pr.Draft || pr.Author != "dependabot[bot]" ||
		pr.AuthorAssociation != "NONE" || pr.SourceBranch != "dependabot/x" || pr.TargetBranch != "master" ||
		pr.HeadSHA != "aaa" || pr.BaseSHA != "bbb" || pr.HeadRepo != "org/app" || pr.URL == "" {
		t.Fatalf("pr = %+v", pr)
	}
}

func TestUpstreamPR_List(t *testing.T) {
	ad, rec := upstreamServer(t, http.StatusOK, map[string]any{
		"repo": "app", "upstream": "org/app", "state": "all", "pull_requests": []any{samplePR, samplePR},
	})
	prs, err := ad.ListUpstreamPullRequests(context.Background(), "app", "all")
	if err != nil {
		t.Fatal(err)
	}
	if rec.path != "/api/v1/repos/app/upstream/prs" || rec.query != "state=all" {
		t.Fatalf("request = %s?%s", rec.path, rec.query)
	}
	if len(prs) != 2 || prs[0].Number != 42 {
		t.Fatalf("prs = %+v", prs)
	}
}

func TestUpstreamPR_Review(t *testing.T) {
	ad, rec := upstreamServer(t, http.StatusOK, map[string]any{
		"id": 9, "state": "APPROVED", "body": "lgtm", "head_sha": "aaa", "submitted_at": "2026-12-17T00:00:00Z", "url": "u",
	})
	res, err := ad.ReviewUpstreamPullRequest(context.Background(), domain.ReviewUpstreamPullRequestInput{
		Repo: "app", Number: 42, Event: "APPROVE", Body: "lgtm", HeadSHA: "aaa", OnBehalfOf: "flow-lead",
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.path != "/api/v1/repos/app/upstream/prs/42/review" || rec.actor != "flow-lead" ||
		rec.body["on_behalf_of"] != "flow-lead" || rec.body["event"] != "APPROVE" || rec.body["body"] != "lgtm" || rec.body["head_sha"] != "aaa" {
		t.Fatalf("request = %+v", rec)
	}
	if res.ID != 9 || res.State != "APPROVED" {
		t.Fatalf("res = %+v", res)
	}
}

func TestUpstreamPR_Merge(t *testing.T) {
	ad, rec := upstreamServer(t, http.StatusOK, map[string]any{
		"sha": "mmm", "merged": true, "already_merged": false, "message": "ok", "repo": "app", "upstream": "org/app",
		"number": 42, "merge_method": "squash", "target_branch": "master", "base_synced": true,
		"branch_deleted": false, "branch_delete_warning": "protected branch",
	})
	res, err := ad.MergeUpstreamPullRequest(context.Background(), domain.MergeUpstreamPullRequestInput{
		Repo: "app", Number: 42, HeadSHA: "aaa", Method: "squash", CommitTitle: "Bump x (#42)", OnBehalfOf: "flow-lead",
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.path != "/api/v1/repos/app/upstream/prs/42/merge" || rec.actor != "flow-lead" || rec.body["on_behalf_of"] != "flow-lead" ||
		rec.body["head_sha"] != "aaa" || rec.body["merge_method"] != "squash" || rec.body["commit_title"] != "Bump x (#42)" ||
		rec.body["delete_branch"] != false {
		t.Fatalf("request = %+v", rec)
	}
	if _, ok := rec.body["commit_message"]; ok {
		t.Fatalf("empty commit_message sent: %+v", rec.body)
	}
	if !res.Merged || res.SHA != "mmm" || !res.BaseSynced || res.BranchDeleted || res.BranchDeleteWarning != "protected branch" {
		t.Fatalf("res = %+v", res)
	}
}

func TestUpstreamPR_MergeAlreadyMerged(t *testing.T) {
	ad, _ := upstreamServer(t, http.StatusOK, map[string]any{"sha": "mmm", "merged": true, "already_merged": true})
	res, err := ad.MergeUpstreamPullRequest(context.Background(), domain.MergeUpstreamPullRequestInput{Repo: "app", Number: 42, HeadSHA: "aaa"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.AlreadyMerged || res.SHA != "mmm" {
		t.Fatalf("res = %+v", res)
	}
}

func TestUpstreamPR_NoActor(t *testing.T) {
	ad, rec := upstreamServer(t, http.StatusOK, samplePR)
	if _, err := ad.CloseUpstreamPullRequest(context.Background(), domain.CloseUpstreamPullRequestInput{Repo: "app", Number: 42, Comment: "no"}); err != nil {
		t.Fatal(err)
	}
	if rec.actor != "" {
		t.Fatalf("actor header = %q", rec.actor)
	}
	if _, ok := rec.body["on_behalf_of"]; ok {
		t.Fatalf("on_behalf_of sent without an actor: %+v", rec.body)
	}
}

func TestUpstreamPR_Close(t *testing.T) {
	closed := map[string]any{}
	for k, v := range samplePR {
		closed[k] = v
	}
	closed["state"] = "closed"
	ad, rec := upstreamServer(t, http.StatusOK, closed)
	pr, err := ad.CloseUpstreamPullRequest(context.Background(), domain.CloseUpstreamPullRequestInput{
		Repo: "app", Number: 42, Comment: "superseded", OnBehalfOf: "flow-lead",
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.method != http.MethodPost || rec.path != "/api/v1/repos/app/upstream/prs/42/close" || rec.actor != "flow-lead" ||
		rec.body["comment"] != "superseded" || rec.body["on_behalf_of"] != "flow-lead" {
		t.Fatalf("request = %+v", rec)
	}
	if pr.State != "closed" {
		t.Fatalf("pr = %+v", pr)
	}
}

func TestUpstreamPR_ErrorCodes(t *testing.T) {
	cases := []struct {
		status int
		body   map[string]any
		want   []error
		text   string
	}{
		{http.StatusConflict, map[string]any{"code": "head_sha_mismatch", "error": "head moved", "head_sha": "ccc"}, []error{domain.ErrPullRequestChanged, domain.ErrInvalidState}, "ccc"},
		{http.StatusConflict, map[string]any{"code": "already_merged", "error": "merged", "merge_sha": "ddd"}, []error{domain.ErrInvalidState}, "ddd"},
		{http.StatusConflict, map[string]any{"code": "not_mergeable", "error": "conflicts"}, []error{domain.ErrInvalidState}, "conflicts"},
		{http.StatusBadRequest, map[string]any{"code": "merge_method_not_allowed", "error": "no squash"}, []error{domain.ErrValidation}, "no squash"},
		{http.StatusBadRequest, map[string]any{"code": "invalid_request", "error": "bad"}, []error{domain.ErrValidation}, "bad"},
		{http.StatusForbidden, map[string]any{"code": "forbidden", "error": "nope"}, []error{domain.ErrPermissionDenied}, "nope"},
		{http.StatusNotFound, map[string]any{"code": "not_found", "error": "missing"}, []error{domain.ErrNotFound}, "missing"},
		{http.StatusFailedDependency, map[string]any{"code": "forge_access_denied", "error": "token"}, []error{domain.ErrUpstreamPermission}, "token"},
		{http.StatusConflict, map[string]any{"error": "uncoded"}, []error{domain.ErrInvalidState}, "uncoded"},
	}
	for _, tc := range cases {
		code, _ := tc.body["code"].(string)
		t.Run(code, func(t *testing.T) {
			ad, _ := upstreamServer(t, tc.status, tc.body)
			_, err := ad.MergeUpstreamPullRequest(context.Background(), domain.MergeUpstreamPullRequestInput{Repo: "app", Number: 42, HeadSHA: "aaa"})
			if err == nil {
				t.Fatal("want error")
			}
			for _, w := range tc.want {
				if !errors.Is(err, w) {
					t.Errorf("err = %v, want %v", err, w)
				}
			}
			if !strings.Contains(err.Error(), tc.text) {
				t.Errorf("err = %v, want it to contain %q", err, tc.text)
			}
			if code != "head_sha_mismatch" && errors.Is(err, domain.ErrPullRequestChanged) {
				t.Errorf("err = %v must not be ErrPullRequestChanged", err)
			}
		})
	}
}
