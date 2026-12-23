// SPDX-License-Identifier: Apache-2.0
package combine

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

const repoAPI = "/api/v1/repos/app"

// Combine's answers as it writes them today and as Proto's wire package does.
var combineForms = map[string]map[string]string{
	"today": {
		"GET " + repoAPI + "/issues/7": `{"number":7,"title":"T","body":"","status":"open","resolution":"","author":{"id":"u","username":"kaz"},"assignee":null,
			"labels":["bug"],"created_at":"2026-12-01T00:00:00Z","updated_at":"2026-12-01T00:00:00.5+01:00","closed_at":null}`,
		"POST " + repoAPI + "/issues/7/comments": `{"id":3,"author":{"id":"u","username":"kaz"},"body":"b"}`,
		"GET " + repoAPI + "/pulls/12":           `{"number":12,"title":"P","body":"","source_branch":"f","target_branch":"master","status":"merged","merge_method":null,"mergeable":null}`,
		"POST " + repoAPI + "/upstream/publish":  `{"repo":"app","branch":"f","upstream_branch":"f","commit":"abc","upstream_url":"https://example.com/app","dry_run":false,"pushed":true,"forced":false}`,
		"GET " + repoAPI + "/ci/checks":          `{"sha":"abc","pr":0,"summary":{"total":2},"checks":[{"name":"unit","state":"failure","run_id":9,"job_id":81,"html_url":"h"},{"name":"other","state":"pending","job_id":0}]}`,
		"GET " + repoAPI + "/ci/jobs/81/log":     `{"job":{"id":81,"run_id":9},"steps":null,"excerpt":["a"],"truncated":false}`,
		"GET " + repoAPI + "/upstream/prs":       `{"state":"open","pull_requests":[{"number":5,"state":"open","merged":false,"draft":false,"head_sha":"h"}]}`,
		"POST " + repoAPI + "/upstream/prs/5/review": `{"id":4000000000,"state":"APPROVED","body":"","head_sha":"h",
			"submitted_at":"2026-12-23T10:00:00Z","url":"u"}`,
		"POST " + repoAPI + "/upstream/prs/5/merge": `{"sha":"m","merged":true,"already_merged":false,"message":"","number":5,"base_synced":true,"local_pull_requests_merged":[12]}`,
	},
	"wire": {
		"GET " + repoAPI + "/issues/7":               `{"number":"7","title":"T","status":"open","author":{"id":"u","username":"kaz"},"labels":["bug"],"created_at":"2026-12-01T00:00:00Z"}`,
		"POST " + repoAPI + "/issues/7/comments":     `{"id":"3","body":"b"}`,
		"GET " + repoAPI + "/pulls/12":               `{"number":"12","title":"P","source_branch":"f","target_branch":"master","status":"merged"}`,
		"POST " + repoAPI + "/upstream/publish":      `{"repo":"app","branch":"f","upstream_branch":"f","commit":"abc","upstream_url":"https://example.com/app","pushed":true}`,
		"GET " + repoAPI + "/ci/checks":              `{"sha":"abc","summary":{"total":2},"checks":[{"name":"unit","state":"failure","run_id":"9","job_id":"81","html_url":"h"},{"name":"other","state":"pending"}]}`,
		"GET " + repoAPI + "/ci/jobs/81/log":         `{"job":{"id":"81","run_id":"9"},"excerpt":["a"]}`,
		"GET " + repoAPI + "/upstream/prs":           `{"state":"open","pull_requests":[{"number":"5","state":"open","head_sha":"h"}]}`,
		"POST " + repoAPI + "/upstream/prs/5/review": `{"id":"4000000000","state":"APPROVED","head_sha":"h","submitted_at":"2026-12-23T10:00:00Z","url":"u"}`,
		"POST " + repoAPI + "/upstream/prs/5/merge":  `{"sha":"m","merged":true,"number":"5","base_synced":true,"local_pull_requests_merged":["12"]}`,
	},
}

// TestCombine_BothForms reads every typed answer of the repository API in both
// forms and expects the same result.
func TestCombine_BothForms(t *testing.T) {
	results := map[string][]any{}
	for form, answers := range combineForms {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, ok := answers[r.Method+" "+r.URL.Path]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = io.WriteString(w, body)
		}))
		defer srv.Close()
		a, err := New(Config{BaseURL: srv.URL})
		if err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		add := func(v any, err error) {
			t.Helper()
			if err != nil {
				t.Errorf("%s: %v", form, err)
			}
			results[form] = append(results[form], v)
		}
		add(a.GetIssue(ctx, "app", 7))
		add(nil, a.AddComment(ctx, "app", 7, "b"))
		add(a.GetPullRequest(ctx, "app", 12))
		add(a.PublishBranch(ctx, domain.PublishBranchInput{Repo: "app", Branch: "f"}))
		add(a.ListCIChecks(ctx, "app", "abc"))
		add(a.CIJobExcerpt(ctx, "app", "81"))
		add(a.ListUpstreamPullRequests(ctx, "app", ""))
		add(a.ReviewUpstreamPullRequest(ctx, domain.ReviewUpstreamPullRequestInput{Repo: "app", Number: 5}))
		add(a.MergeUpstreamPullRequest(ctx, domain.MergeUpstreamPullRequestInput{Repo: "app", Number: 5}))
	}
	for i, today := range results["today"] {
		if !reflect.DeepEqual(today, results["wire"][i]) {
			t.Errorf("result %d differs:\ntoday %+v\nwire  %+v", i, today, results["wire"][i])
		}
	}
	wire := results["wire"]
	if is := wire[0].(*domain.ForgeIssue); is.Number != 7 || is.State != "open" || len(is.Labels) != 1 {
		t.Errorf("issue = %+v", is)
	}
	if pr := wire[2].(*domain.ForgePullRequest); pr.Number != 12 || !pr.Merged {
		t.Errorf("pull request = %+v", pr)
	}
	if c := wire[4].([]domain.CICheck); len(c) != 2 || c[0].JobID != "81" || c[1].JobID != "" {
		t.Errorf("checks = %+v", c)
	}
	if r := wire[7].(*domain.ReviewUpstreamPullRequestResult); r.ID != 4000000000 || r.SubmittedAt != "2026-12-23T10:00:00Z" {
		t.Errorf("review = %+v", r)
	}
}
