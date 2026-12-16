// SPDX-License-Identifier: Apache-2.0
package combine

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestAdapter_CILogs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/repos/app/ci/checks" && r.URL.Query().Get("sha") == "abc":
			_, _ = w.Write([]byte(`{"repo":"app","sha":"abc","summary":{"total":3,"failed":2},"checks":[
				{"name":"build","state":"failure","job_id":42,"html_url":"https://github.com/o/app/actions/runs/1/job/42"},
				{"name":"lint","state":"timed_out","job_id":"43"},
				{"name":"status","state":"failure","job_id":null}]}`))
		case r.URL.Path == "/api/v1/repos/app/ci/jobs/42/log" && r.Header.Get("Accept") == "application/json":
			_, _ = w.Write([]byte(`{"repo":"app","log":"full log","excerpt":["a","b"],"truncated":false}`))
		case r.URL.Path == "/api/v1/repos/app/ci/jobs/43/log":
			w.WriteHeader(http.StatusFailedDependency)
			_, _ = w.Write([]byte(`{"error":"token lacks actions:read"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	ad, err := New(Config{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	checks, err := ad.ListCIChecks(ctx, "app", "abc")
	if err != nil {
		t.Fatal(err)
	}
	want := []domain.CICheck{
		{Name: "build", State: "failure", JobID: "42", HTMLURL: "https://github.com/o/app/actions/runs/1/job/42"},
		{Name: "lint", State: "timed_out", JobID: "43"},
		{Name: "status", State: "failure"},
	}
	if !slices.Equal(checks, want) {
		t.Fatalf("checks = %+v, want %+v", checks, want)
	}
	if ex, err := ad.CIJobExcerpt(ctx, "app", "42"); err != nil || !slices.Equal(ex, []string{"a", "b"}) {
		t.Fatalf("excerpt = %q, %v", ex, err)
	}
	if _, err := ad.CIJobExcerpt(ctx, "app", "43"); !errors.Is(err, domain.ErrUpstreamPermission) {
		t.Fatalf("424 err = %v, want ErrUpstreamPermission", err)
	}
	if _, err := ad.CIJobExcerpt(ctx, "app", "44"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("404 err = %v, want ErrNotFound", err)
	}
}
