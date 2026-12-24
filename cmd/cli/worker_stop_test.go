// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCLI_WorkerStopReportsSavedWork(t *testing.T) {
	poll := workerStopPoll
	workerStopPoll = time.Millisecond
	t.Cleanup(func() { workerStopPoll = poll })
	pending := map[string]any{"work_item_id": "wi_1", "pending_teardown": true, "work_save": map[string]any{"stop_id": "earlier", "pushed": true, "branch": "wip/wi_1", "commit": "0ld"}}
	done := func(save map[string]any) map[string]any {
		save["stop_id"], save["branch"] = "s1", "wip/wi_1"
		return map[string]any{"work_item_id": "wi_1", "work_save": save}
	}
	for name, tc := range map[string]struct {
		args    []string
		answers []any // of inspect; the last one repeats, nil is an error
		want    string
		saved   bool
	}{
		"pushed":           {answers: []any{pending, nil, pending, done(map[string]any{"pushed": true, "commit": "abc"})}, want: "work saved to wip/wi_1 at abc", saved: true},
		"not pushed":       {answers: []any{done(map[string]any{})}, want: "no push to wip/wi_1"},
		"earlier push":     {answers: []any{done(map[string]any{"commit": "0ld"})}, want: "no new push to wip/wi_1, which is still at 0ld"},
		"unknown":          {answers: []any{done(map[string]any{"error": "combine is down"})}, want: "could not confirm a push to wip/wi_1: combine is down"},
		"no worker":        {answers: []any{map[string]any{"work_item_id": "wi_1"}}, want: "no running worker to stop"},
		"cannot inspect":   {answers: []any{nil}, want: "its outcome could not be read"},
		"without waiting":  {args: []string{"--no-wait"}, answers: []any{nil}},
		"json, pushed":     {args: []string{"--json"}, answers: []any{done(map[string]any{"pushed": true, "commit": "abc"})}, want: `"commit": "abc"`},
		"json, not waited": {args: []string{"--json", "--no-wait"}, answers: []any{nil}, want: `"stop_id": "s1"`},
	} {
		t.Run(name, func(t *testing.T) {
			reads := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					_ = json.NewEncoder(w).Encode(map[string]any{"work_item_id": "wi_1", "action": "stop", "queued": true, "stop_id": "s1", "wip_branch": "wip/wi_1", "stop_grace_sec": 90})
					return
				}
				a := tc.answers[min(reads, len(tc.answers)-1)]
				reads++
				if a == nil {
					http.Error(w, `{"detail":"forbidden"}`, http.StatusForbidden)
					return
				}
				_ = json.NewEncoder(w).Encode(a)
			}))
			t.Cleanup(srv.Close)
			tok := filepath.Join(t.TempDir(), "tok")
			if err := os.WriteFile(tok, []byte("t\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			out, _, err := runCLI(t, srv.URL, tok, append([]string{"items", "worker", "stop", "wi_1"}, tc.args...)...)
			if err != nil || !strings.Contains(out, tc.want) || strings.Contains(out, "work saved") != tc.saved {
				t.Fatalf("stop = %q, %v", out, err)
			}
			if tc.want == "" && (reads != 0 || out != "worker stop queued for wi_1\n") {
				t.Fatalf("stop = %q after %d reads", out, reads)
			}
		})
	}
}
