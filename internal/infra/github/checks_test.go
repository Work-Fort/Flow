// SPDX-License-Identifier: Apache-2.0
package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

type obj = map[string]any

func wfRun(id, workflow, suite int, name, status, conclusion, started string) obj {
	return obj{"id": id, "workflow_id": workflow, "check_suite_id": suite, "name": name, "status": status, "conclusion": conclusion, "run_started_at": "2026-12-15T" + started + ":00Z"}
}

func forEvent(event string, run obj) obj {
	run["event"] = event
	return run
}

func job(suite int, name, status string, conclusion any) obj {
	return obj{"name": name, "status": status, "conclusion": conclusion, "check_suite": obj{"id": suite}}
}

// checksServer serves the three lists in pages. fail maps a list to a status.
func checksServer(t *testing.T, runs, jobs, statuses []obj, fail map[string]int) *Adapter {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		var key string
		var list []obj
		switch r.URL.Path {
		case "/repos/org/app/actions/runs":
			key, list = "workflow_runs", runs
			if q.Get("head_sha") != "abc" {
				t.Errorf("query = %v", q)
			}
		case "/repos/org/app/commits/abc/check-runs":
			key, list = "check_runs", jobs
			if q.Get("filter") != "latest" {
				t.Errorf("query = %v", q)
			}
		case "/repos/org/app/commits/abc/status":
			key, list = "statuses", statuses
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if code := fail[key]; code != 0 {
			w.WriteHeader(code)
			return
		}
		size, _ := strconv.Atoi(q.Get("per_page"))
		page, _ := strconv.Atoi(q.Get("page"))
		from := min((page-1)*size, len(list))
		_ = json.NewEncoder(w).Encode(obj{"total_count": len(list), key: list[from:min(from+size, len(list))]})
	}))
	t.Cleanup(srv.Close)
	a, err := New(Config{APIBaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestListCommitChecks(t *testing.T) {
	cases := []struct {
		name                 string
		runs, jobs, statuses []obj
		want                 []string
	}{
		{"no checks", nil, nil, nil, nil},
		{"jobs, other apps and statuses",
			[]obj{wfRun(1, 1, 10, "CI", "completed", "failure", "10:00")},
			[]obj{job(10, "ci", "completed", "success"), job(10, "visual", "completed", "timed_out"), job(99, "scan", "queued", nil)},
			[]obj{{"context": "legacy", "state": "pending"}},
			[]string{"ci=success", "legacy=pending", "scan=queued", "visual=timed_out"}},
		{"cancelled run replaced by a newer one",
			[]obj{wfRun(2, 1, 20, "CI", "completed", "success", "11:00"), wfRun(1, 1, 10, "CI", "completed", "cancelled", "10:00")},
			[]obj{job(10, "visual", "completed", "cancelled"), job(20, "visual", "completed", "success")}, nil,
			[]string{"visual=success"}},
		{"older run re-run after the newer one",
			[]obj{wfRun(2, 1, 20, "CI", "completed", "success", "11:00"), wfRun(1, 1, 10, "CI", "completed", "failure", "12:00")},
			[]obj{job(10, "visual", "completed", "failure"), job(20, "visual", "completed", "success")}, nil,
			[]string{"visual=failure"}},
		{"push and pull request runs of one workflow both count",
			[]obj{forEvent("pull_request", wfRun(1, 1, 10, "CI", "completed", "failure", "10:00")), forEvent("push", wfRun(2, 1, 20, "CI", "completed", "success", "11:00"))},
			[]obj{job(10, "build", "completed", "failure"), job(20, "build", "completed", "success")}, nil,
			[]string{"build=failure", "build=success"}},
		{"same job name in another workflow is kept",
			[]obj{wfRun(1, 1, 10, "CI", "completed", "cancelled", "10:00"), wfRun(2, 2, 20, "Docs", "completed", "success", "11:00")},
			[]obj{job(10, "build", "completed", "cancelled"), job(20, "build", "completed", "success")}, nil,
			[]string{"build=cancelled", "build=success"}},
		{"between jobs",
			[]obj{wfRun(1, 1, 10, "CI", "in_progress", "", "10:00")},
			[]obj{job(10, "build", "completed", "success")}, nil,
			[]string{"CI=in_progress", "build=success"}},
		{"running job speaks for its workflow",
			[]obj{wfRun(1, 1, 10, "CI", "in_progress", "", "10:00")},
			[]obj{job(10, "build", "in_progress", nil)}, nil,
			[]string{"build=in_progress"}},
		{"failed or cancelled without a job that says so",
			[]obj{wfRun(1, 1, 10, "Broken", "completed", "startup_failure", "10:00"), wfRun(2, 2, 20, "CI", "completed", "cancelled", "10:00")},
			[]obj{job(20, "build", "completed", "success")}, nil,
			[]string{"Broken=startup_failure", "CI=cancelled", "build=success"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			list, err := checksServer(t, c.runs, c.jobs, c.statuses, nil).ListCommitChecks(context.Background(), "org/app", "abc")
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, x := range list {
				got = append(got, x.Name+"="+x.State)
			}
			slices.Sort(got)
			if !slices.Equal(got, c.want) {
				t.Fatalf("got %v, want %v", got, c.want)
			}
		})
	}
}

func TestListCommitChecks_ReadsEveryPage(t *testing.T) {
	var jobs, statuses []obj
	for i := range 250 {
		jobs = append(jobs, job(1, fmt.Sprint("job ", i), "completed", "success"))
	}
	for i := range 100 {
		statuses = append(statuses, obj{"context": fmt.Sprint("ctx ", i), "state": "success"})
	}
	list, err := checksServer(t, nil, jobs, statuses, nil).ListCommitChecks(context.Background(), "org/app", "abc")
	if err != nil || len(list) != 350 {
		t.Fatalf("got %d checks, err %v", len(list), err)
	}
}

func TestListCommitChecks_AnyUnreadableListIsAnError(t *testing.T) {
	for key, permission := range map[string]string{"workflow_runs": `"Actions"`, "check_runs": `"Checks"`, "statuses": `"Commit statuses"`} {
		a := checksServer(t, nil, nil, nil, map[string]int{key: http.StatusForbidden})
		if _, err := a.ListCommitChecks(context.Background(), "org/app", "abc"); !errors.Is(err, domain.ErrPermissionDenied) || !strings.Contains(err.Error(), permission) {
			t.Errorf("%s: err = %v", key, err)
		}
		a = checksServer(t, nil, nil, nil, map[string]int{key: http.StatusBadGateway})
		if _, err := a.ListCommitChecks(context.Background(), "org/app", "abc"); err == nil || strings.Contains(err.Error(), "permission") {
			t.Errorf("%s: err = %v", key, err)
		}
	}
}
