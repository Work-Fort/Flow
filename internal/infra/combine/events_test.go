// SPDX-License-Identifier: Apache-2.0
package combine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestListUpstreamEvents_TolerantDecoding(t *testing.T) {
	body := `{"future":1,"feed_id":"f1","events":[
		{"seq":5,"id":"github:run:1:1:completed","type":"workflow_run","result":"failure","recorded_at":"2026-12-15T12:00:40Z","run_attempt":2,"head_repo":"eve/pub","new_field":{"x":1}},
		{"seq":6,"id":"e6","type":"issue","title":42,"number":7}],
		"next_after":6,"oldest_seq":3,"has_more":true}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/repos/flow/upstream/events" || r.URL.Query().Get("after") != "4" || r.URL.Query().Get("limit") != "50" {
			t.Errorf("request = %s", r.URL)
		}
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	a, err := New(Config{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	page, err := a.ListUpstreamEvents(context.Background(), "flow", 4, 50)
	if err != nil {
		t.Fatal(err)
	}
	if page.LatestSeq != nil || page.FeedID != "f1" || page.OldestSeq != 3 || page.NextAfter != 6 || !page.HasMore || len(page.Events) != 2 {
		t.Fatalf("page = %+v", page)
	}
	if e := page.Events[0]; e.Seq != 5 || e.RunAttempt != 2 || e.HeadRepo != "eve/pub" || e.RecordedAt.IsZero() || !e.OccurredAt.IsZero() {
		t.Fatalf("event = %+v", e)
	}
	if e := page.Events[1]; e.Title != "" || e.Number != 7 {
		t.Fatalf("mistyped field should be empty: %+v", e)
	}

	body = `{"events":[{"id":"no-seq"}],"latest_seq":9}`
	if _, err := a.ListUpstreamEvents(context.Background(), "flow", 4, 50); err == nil {
		t.Fatal("an event without seq must be an error, not skipped")
	}
}

// target_branch is read from the typed event and from the field-by-field
// fallback; it is empty when an older Combine doesn't send it.
func TestListUpstreamEvents_TargetBranch(t *testing.T) {
	_, a := listSample(t, []byte(`{"events":[
		{"seq":1,"id":"e1","type":"pull_request","action":"merged","branch":"fix","target_branch":"main"},
		{"seq":"2","id":"e2","type":"pull_request","action":"merged","branch":"fix","target_branch":"release/1"},
		{"seq":3,"id":"e3","type":"pull_request","action":"merged","title":42,"branch":"fix","target_branch":"main"},
		{"seq":4,"id":"e4","type":"pull_request","action":"merged","branch":"fix"}],"next_after":4}`))
	page, err := a.ListUpstreamEvents(context.Background(), "flow", 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"main", "release/1", "main", ""}
	if len(page.Events) != len(want) {
		t.Fatalf("page = %+v", page)
	}
	for i, e := range page.Events {
		if e.TargetBranch != want[i] || e.Branch != "fix" {
			t.Errorf("event %d: branch %q, target branch %q; want fix, %q", e.Seq, e.Branch, e.TargetBranch, want[i])
		}
	}
}
