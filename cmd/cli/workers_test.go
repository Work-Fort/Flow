// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newWorkersTestServer(t *testing.T) (*httptest.Server, string, *[]string) {
	t.Helper()
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer flk_cli_tok" {
			http.Error(w, `{"detail":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		seen = append(seen, r.Method+" "+r.URL.RequestURI())
		exit := 137
		worker := map[string]any{
			"work_item_id": "wi_1", "instance_id": "ins_1", "title": "Fix the thing", "step_key": "in_progress",
			"allow_root": true, "allow_root_reason": "drops to 999",
			"in_worker_steps": true, "state": "exited", "last_event": "worker_torn_down",
			"last_exit_code": exit, "exit_reason": "oom", "saved_log": map[string]any{"available": true, "worker_ended": "crashed", "saved_at": "2026-12-15T10:25:00Z"},
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/workers" && r.URL.Query().Get("instance_id") != "ins_wait" && r.URL.Query().Get("instance_id") != "ins_noprov" && r.URL.Query().Get("instance_id") != "ins_signin":
			_ = json.NewEncoder(w).Encode([]any{worker})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/items/wi_1/worker":
			_ = json.NewEncoder(w).Encode(worker)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/items/wi_rework/worker":
			_ = json.NewEncoder(w).Encode(map[string]any{"work_item_id": "wi_rework", "state": "exited", "runs": testRuns})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/items/wi_1/worker/logs":
			w.Header().Set("X-Flow-Log-Source", "snapshot")
			w.Header().Set("X-Flow-Log-Saved-At", "2026-12-15T10:25:00Z")
			_, _ = io.WriteString(w, "panic: boom\n")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/items/wi_ok/worker/logs":
			w.Header().Set("X-Flow-Log-Source", "snapshot")
			w.Header().Set("X-Flow-Log-Saved-At", "2026-12-15T10:25:00Z")
			w.Header().Set("X-Flow-Log-Worker-Ended", "normal")
			_, _ = io.WriteString(w, "pushed\n")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/items/wi_empty/worker/logs":
			w.Header().Set("X-Flow-Log-Source", "live")
		case r.Method == http.MethodGet && (r.URL.RequestURI() == "/v1/workers?instance_id=ins_wait" || r.URL.Path == "/v1/items/wi_wait/worker"):
			waiting := map[string]any{
				"work_item_id": "wi_wait", "state": "waiting_for_slot", "last_exit_code": exit,
				"spawn_queue": map[string]any{"queued_at": "2026-12-15T01:02:03Z", "attempts": 3, "position": 2, "waiting": 5, "reason": "1 ahead in the queue", "next_retry_at": "2026-12-15T01:07:03Z", "last_error": "vm count quota exceeded (17 > 16)"},
			}
			if r.URL.Path == "/v1/workers" {
				_ = json.NewEncoder(w).Encode([]any{waiting})
			} else {
				_ = json.NewEncoder(w).Encode(waiting)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/v1/items/wi_share/worker":
			_ = json.NewEncoder(w).Encode(map[string]any{"work_item_id": "wi_share", "state": "waiting_for_slot",
				"spawn_queue": map[string]any{"queued_at": "2026-12-15T01:02:03Z", "position": 3, "waiting": 34, "slot_priority": 30, "slot_share": 4,
					"reason": "team is using its 4 of 4 shared slots"}})
		case r.Method == http.MethodGet && r.URL.RequestURI() == "/v1/workers?instance_id=ins_noprov":
			_ = json.NewEncoder(w).Encode([]any{map[string]any{"work_item_id": "wi_p", "state": "waiting_for_provider",
				"spawn_queue": map[string]any{"queued_at": "2026-12-15T01:02:03Z", "last_error": "no agent provider is set up"}}})
		case r.Method == http.MethodGet && r.URL.RequestURI() == "/v1/workers?instance_id=ins_signin":
			_ = json.NewEncoder(w).Encode([]any{map[string]any{"work_item_id": "wi_s", "state": "waiting_for_sign_in", "last_exit_code": exit,
				"spawn_queue": map[string]any{"queued_at": "2026-12-15T01:02:03Z", "last_error": "account `a` needs a sign-in"}}})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/items/wi_none/worker":
			worker["work_item_id"] = "wi_none"
			worker["saved_log"] = map[string]any{"available": false, "worker_ended": "normal", "error": "the runtime returned an empty log"}
			_ = json.NewEncoder(w).Encode(worker)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/items/wi_none/worker/logs":
			http.Error(w, `{"detail":"no live or snapshotted logs (the runtime returned an empty log)"}`, http.StatusNotFound)
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/items/wi_1/worker/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"work_item_id": "wi_1", "action": strings.TrimPrefix(r.URL.Path, "/v1/items/wi_1/worker/"), "queued": true})
		default:
			http.Error(w, `{"detail":"not found"}`, http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	tokFile := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tokFile, []byte("flk_cli_tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return srv, tokFile, &seen
}

func runCLI(t *testing.T, srvURL, tokFile string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	root := newTestRoot(t, srvURL, tokFile)
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetArgs(args)
	err = root.Execute()
	return out.String(), errOut.String(), err
}

func TestCLI_WorkersList(t *testing.T) {
	srv, tok, seen := newWorkersTestServer(t)
	out, _, err := runCLI(t, srv.URL, tok, "workers", "list", "--instance", "ins_1")
	if err != nil {
		t.Fatal(err)
	}
	if (*seen)[0] != "GET /v1/workers?instance_id=ins_1" {
		t.Fatalf("request = %v", *seen)
	}
	if !strings.Contains(out, "ITEM") || !strings.Contains(out, "wi_1") || !strings.Contains(out, "exited") || !strings.Contains(out, "exit 137; oom") {
		t.Fatalf("output:\n%s", out)
	}

	out, _, err = runCLI(t, srv.URL, tok, "workers", "list", "--json")
	var got []map[string]any
	if err != nil || json.Unmarshal([]byte(out), &got) != nil || len(got) != 1 || got[0]["state"] != "exited" {
		t.Fatalf("json output %q err=%v", out, err)
	}
}

func TestCLI_ItemsWorker(t *testing.T) {
	srv, tok, seen := newWorkersTestServer(t)

	out, _, err := runCLI(t, srv.URL, tok, "items", "worker", "inspect", "wi_1")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"STATE", "exited", "EXIT_CODE", "137", "EXIT_REASON", "oom", "saved 2026-12-15", "SAVED_LOG_WORKER  crashed", "true: drops to 999", "flow items worker logs wi_1"} {
		if !strings.Contains(out, want) {
			t.Fatalf("inspect output missing %q:\n%s", want, out)
		}
	}
	out, _, err = runCLI(t, srv.URL, tok, "items", "worker", "inspect", "wi_1", "--json")
	if err != nil || !strings.Contains(out, `"worker_ended": "crashed"`) {
		t.Fatalf("inspect --json = %q, %v", out, err)
	}

	out, errOut, err := runCLI(t, srv.URL, tok, "items", "worker", "logs", "wi_1", "--tail", "50", "--follow")
	if err != nil || out != "panic: boom\n" || !strings.Contains(errOut, "worker crashed; showing the end of its log, saved by Flow at 2026-12-15T10:25:00Z") {
		t.Fatalf("logs = %q / %q, %v", out, errOut, err)
	}
	if last := (*seen)[len(*seen)-1]; last != "GET /v1/items/wi_1/worker/logs?follow=true&tail=50" {
		t.Fatalf("logs request = %s", last)
	}
	out, errOut, err = runCLI(t, srv.URL, tok, "items", "worker", "logs", "wi_ok")
	if err != nil || out != "pushed\n" || !strings.Contains(errOut, "worker ended normally;") {
		t.Fatalf("logs of a finished worker = %q / %q, %v", out, errOut, err)
	}
	if _, _, err := runCLI(t, srv.URL, tok, "items", "worker", "logs", "wi_none"); err == nil || !strings.Contains(err.Error(), "404") || !strings.Contains(err.Error(), "returned an empty log") {
		t.Fatalf("missing logs err = %v", err)
	}
	out, errOut, err = runCLI(t, srv.URL, tok, "items", "worker", "logs", "wi_empty")
	if err != nil || out != "" || !strings.Contains(errOut, "no logs were returned by the server") {
		t.Fatalf("empty logs = %q / %q, %v", out, errOut, err)
	}
	out, _, err = runCLI(t, srv.URL, tok, "items", "worker", "inspect", "wi_none")
	if err != nil || !strings.Contains(out, "none: the runtime returned an empty log") || !strings.Contains(out, "ended normally") || strings.Contains(out, "flow items worker logs") {
		t.Fatalf("inspect without crash log = %q, %v", out, err)
	}

	out, _, err = runCLI(t, srv.URL, tok, "items", "worker", "restart", "wi_1")
	if err != nil || out != "worker restart queued for wi_1\n" {
		t.Fatalf("restart = %q, %v", out, err)
	}
	out, _, err = runCLI(t, srv.URL, tok, "items", "worker", "stop", "wi_1", "--json")
	if err != nil || !strings.Contains(out, `"action": "stop"`) {
		t.Fatalf("stop --json = %q, %v", out, err)
	}
}

func TestCLI_WorkerStoppedBy(t *testing.T) {
	for name, tc := range map[string]struct {
		extra      map[string]any
		list       string
		inspect    []string
		notInspect string
	}{
		"named": {extra: map[string]any{"stopped_by": "voidable-lead", "stopped_at": "2026-12-15T10:25:00Z"},
			list: "stopped by voidable-lead at 2026-12-15T10:25:00Z", inspect: []string{"STOPPED_BY", "voidable-lead", "STOPPED_AT", "2026-12-15T10:25:00Z"}},
		"older daemon": {list: "stopped by operator", inspect: []string{"OPERATOR_STOPPED"}, notInspect: "STOPPED_BY"},
	} {
		t.Run(name, func(t *testing.T) {
			worker := map[string]any{"work_item_id": "wi_1", "state": "stopped", "operator_stopped": true}
			maps.Copy(worker, tc.extra)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/workers" {
					_ = json.NewEncoder(w).Encode([]any{worker})
					return
				}
				_ = json.NewEncoder(w).Encode(worker)
			}))
			t.Cleanup(srv.Close)
			tok := filepath.Join(t.TempDir(), "tok")
			if err := os.WriteFile(tok, []byte("t\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if out, _, err := runCLI(t, srv.URL, tok, "workers", "list"); err != nil || !strings.Contains(out, tc.list) {
				t.Fatalf("list = %q, %v", out, err)
			}
			out, _, err := runCLI(t, srv.URL, tok, "items", "worker", "inspect", "wi_1")
			if err != nil || tc.notInspect != "" && strings.Contains(out, tc.notInspect) {
				t.Fatalf("inspect = %q, %v", out, err)
			}
			for _, want := range tc.inspect {
				if !strings.Contains(out, want) {
					t.Errorf("inspect output lacks %q:\n%s", want, out)
				}
			}
		})
	}
}

func TestCLI_WorkerWaitingForSlot(t *testing.T) {
	srv, tok, _ := newWorkersTestServer(t)
	out, _, err := runCLI(t, srv.URL, tok, "workers", "list", "--instance", "ins_wait")
	if err != nil || !strings.Contains(out, "waiting_for_slot") || !strings.Contains(out, "2 of 5") || !strings.Contains(out, "1 ahead in the queue; host at its VM limit; 3 attempts") || strings.Contains(out, "exit 137") {
		t.Fatalf("list err=%v output:\n%s", err, out)
	}
	out, _, err = runCLI(t, srv.URL, tok, "items", "worker", "inspect", "wi_wait")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"waiting_for_slot", "2026-12-15T01:02:03Z", "2026-12-15T01:07:03Z", "vm count quota exceeded (17 > 16)"} {
		if !strings.Contains(out, want) {
			t.Errorf("inspect output lacks %q:\n%s", want, out)
		}
	}
}

func TestCLI_WorkerQueuePlace(t *testing.T) {
	srv, tok, _ := newWorkersTestServer(t)
	out, _, err := runCLI(t, srv.URL, tok, "items", "worker", "inspect", "wi_share")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"3 of 34: team is using its 4 of 4 shared slots", "SLOT_PRIORITY", "30", "SLOT_SHARE"} {
		if !strings.Contains(out, want) {
			t.Errorf("inspect output lacks %q:\n%s", want, out)
		}
	}
}

func TestCLI_WorkerWaitsForProvider(t *testing.T) {
	srv, tok, _ := newWorkersTestServer(t)
	out, _, err := runCLI(t, srv.URL, tok, "workers", "list", "--instance", "ins_noprov")
	if err != nil || !strings.Contains(out, "waiting_for_provider") || !strings.Contains(out, "no agent provider is set up") || strings.Contains(out, "VM limit") {
		t.Fatalf("list = %q, %v", out, err)
	}
}

func TestCLI_WorkerWaitsForSignIn(t *testing.T) {
	srv, tok, _ := newWorkersTestServer(t)
	out, _, err := runCLI(t, srv.URL, tok, "workers", "list", "--instance", "ins_signin")
	if err != nil || !strings.Contains(out, "account `a` needs a sign-in") || strings.Contains(out, "exit 137") {
		t.Fatalf("list = %q, %v", out, err)
	}
}

var testRuns = []map[string]any{
	{"id": "ae_1", "spawned_at": "2026-12-15T10:00:00Z", "ended_at": "2026-12-15T10:41:05Z", "model": "claude-opus-5-6", "outcome": "handed_in"},
	{"id": "ae_2", "spawned_at": "2026-12-15T11:00:00Z", "ended_at": "2026-12-15T11:02:00Z", "outcome": "crashed", "exit_code": 137, "reason": "oom"},
	{"id": "ae_3", "spawned_at": "2026-12-15T12:00:00Z", "ended_at": "2026-12-15T12:01:00Z", "outcome": "stopped", "ended_by": "alice", "reason": "restarted"},
}

func TestWorkerRunsCLI(t *testing.T) {
	srv, tok, _ := newWorkersTestServer(t)
	want := [][]string{
		{"RUN", "SPAWNED", "ENDED", "DURATION", "MODEL", "OUTCOME", "DETAIL"},
		{"1", "2026-12-15T10:00:00Z", "2026-12-15T10:41:05Z", "41m5s", "claude-opus-5-6", "handed_in", "-"},
		{"2", "2026-12-15T11:00:00Z", "2026-12-15T11:02:00Z", "2m0s", "-", "crashed", "exit 137; oom"},
		{"3", "2026-12-15T12:00:00Z", "2026-12-15T12:01:00Z", "1m0s", "-", "stopped", "by alice; restarted"},
	}
	for _, sub := range []string{"runs", "inspect"} {
		out, _, err := runCLI(t, srv.URL, tok, "items", "worker", sub, "wi_rework")
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(out), "\n")
		if len(lines) < len(want) {
			t.Fatalf("%s:\n%s", sub, out)
		}
		for i, line := range lines[len(lines)-len(want):] {
			if got := strings.Join(strings.Fields(line), " "); got != strings.Join(want[i], " ") {
				t.Errorf("%s: line %q, want %q", sub, got, want[i])
			}
		}
	}
	out, _, err := runCLI(t, srv.URL, tok, "items", "worker", "runs", "wi_rework", "--json")
	var runs []map[string]any
	if err != nil || json.Unmarshal([]byte(out), &runs) != nil || len(runs) != 3 {
		t.Fatalf("runs --json = %q, %v", out, err)
	}
	if out, _, err = runCLI(t, srv.URL, tok, "items", "worker", "runs", "wi_1", "--json"); err != nil || strings.TrimSpace(out) != "[]" {
		t.Fatalf("runs --json without runs = %q, %v", out, err)
	}
}
