// SPDX-License-Identifier: Apache-2.0
package nexus

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestInspectWorker_DecodesPhase1Fields(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/vms/worker-wi-1" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, `{"id":"vm_9","name":"worker-wi-1","state":"Stopped",
			"started_at":"2026-12-14T05:00:00Z","stopped_at":"2026-12-14T05:10:00Z",
			"last_exit_code":137,"exit_reason":"oom"}`)
	}))
	defer srv.Close()
	d := New(Config{BaseURLs: []string{srv.URL}})

	st, err := d.InspectWorker(context.Background(), "wi_1", "")
	if err != nil {
		t.Fatal(err)
	}
	if st.VMID != "vm_9" || st.State != "stopped" || st.Node != srv.URL || st.WorkDrive != "wrk-wi-1" || st.SecretsDrive != "sec-wi-1" {
		t.Fatalf("status = %+v", st)
	}
	if st.LastExitCode == nil || *st.LastExitCode != 137 || st.ExitReason != "oom" {
		t.Fatalf("exit = %v %q", st.LastExitCode, st.ExitReason)
	}
	if st.StartedAt == nil || st.StoppedAt == nil || st.StoppedAt.Sub(*st.StartedAt) != 10*time.Minute {
		t.Fatalf("times = %v %v", st.StartedAt, st.StoppedAt)
	}
}

func TestInspectWorker_OlderNexusWithoutExitFields(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"id":"vm_9","state":"running","started_at":null}`)
	}))
	defer srv.Close()
	st, err := New(Config{BaseURLs: []string{srv.URL}}).InspectWorker(context.Background(), "wi_1", "")
	if err != nil || st.State != "running" || st.LastExitCode != nil || st.StartedAt != nil {
		t.Fatalf("status = %+v, %v", st, err)
	}
}

func TestInspectWorker_NotFoundOnlyWhenEveryNodeSaysSo(t *testing.T) {
	missing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer missing.Close()
	d := New(Config{BaseURLs: []string{missing.URL}})
	if _, err := d.InspectWorker(context.Background(), "wi_1", ""); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}

	// An unreachable node makes the answer unknown: never report "missing".
	down := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	downURL := down.URL
	down.Close()
	d = New(Config{BaseURLs: []string{missing.URL, downURL}})
	_, err := d.InspectWorker(context.Background(), "wi_1", "")
	if err == nil || errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("err = %v, want a non-NotFound error", err)
	}
}

func TestWorkerLogs_LiveAndUnsupported(t *testing.T) {
	var gotQuery string
	logsStatus := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/vms/worker-wi-1":
			_, _ = io.WriteString(w, `{"id":"vm_9","state":"running"}`)
		case "/v1/vms/vm_9/logs":
			gotQuery = r.URL.RawQuery
			if logsStatus != http.StatusOK {
				http.Error(w, "nope", logsStatus)
				return
			}
			_, _ = io.WriteString(w, "line1\nline2\n")
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer srv.Close()
	d := New(Config{BaseURLs: []string{srv.URL}})
	ctx := context.Background()

	rc, err := d.WorkerLogs(ctx, "wi_1", "", domain.WorkerLogsOpts{Tail: 50})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(body) != "line1\nline2\n" || gotQuery != "follow=false&tail=50" {
		t.Fatalf("body=%q query=%q", body, gotQuery)
	}

	for _, code := range []int{http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented} {
		logsStatus = code
		if _, err := d.WorkerLogs(ctx, "wi_1", "", domain.WorkerLogsOpts{}); !errors.Is(err, domain.ErrLogsUnavailable) {
			t.Fatalf("status %d: err = %v, want ErrLogsUnavailable", code, err)
		}
	}
	if _, err := d.WorkerLogs(ctx, "wi_gone", "", domain.WorkerLogsOpts{}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing vm: err = %v, want ErrNotFound", err)
	}
}

func TestWorkerLogs_FollowOutlivesClientTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/vms/worker-wi-1" {
			_, _ = io.WriteString(w, `{"id":"vm_9","state":"running"}`)
			return
		}
		_, _ = io.WriteString(w, "a\n")
		w.(http.Flusher).Flush()
		time.Sleep(150 * time.Millisecond)
		_, _ = io.WriteString(w, "b\n")
	}))
	defer srv.Close()
	d := New(Config{BaseURLs: []string{srv.URL}, HTTPClient: &http.Client{Timeout: 50 * time.Millisecond}})
	rc, err := d.WorkerLogs(context.Background(), "wi_1", "", domain.WorkerLogsOpts{Follow: true})
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	body, err := io.ReadAll(rc)
	if err != nil || string(body) != "a\nb\n" {
		t.Fatalf("body=%q err=%v", body, err)
	}
}

func TestWatchWorkerEvents_ParsesSSE(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/vms/events" || r.Header.Get("Accept") != "text/event-stream" {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, ": keepalive\n\n")
		_, _ = io.WriteString(w, "event: started\ndata: {\"vm_name\":\"worker-wi-1\"}\n\n")
		_, _ = io.WriteString(w, "event: exited\ndata: {\"vm_id\":\"vm_9\",\"vm_name\":\"worker-wi-1\",\"exit_code\":2,\"reason\":\"crash\",\"timestamp\":\"2026-12-14T05:00:00Z\"}\n\n")
		_, _ = io.WriteString(w, "event: exited\ndata: {\"vm_name\":\"lead\"}\n\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"vm.reaped\",\"name\":\"worker-wi-unknown\",\"reason\":\"idle_timeout\"}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	d := New(Config{BaseURLs: []string{srv.URL}})
	d.recordWorker("wi_1", "worker-wi-1", "vm_9")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := d.WatchWorkerEvents(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	ev := recvEvent(t, ch)
	if ev.Type != domain.WorkerEventExited || ev.WorkItemID != "wi_1" || ev.VMID != "vm_9" || ev.ExitCode == nil || *ev.ExitCode != 2 || ev.Reason != "crash" || ev.Node != srv.URL {
		t.Fatalf("event = %+v", ev)
	}
	if ev.Timestamp.Format(time.RFC3339) != "2026-12-14T05:00:00Z" {
		t.Fatalf("timestamp = %v", ev.Timestamp)
	}
	ev = recvEvent(t, ch)
	if ev.Type != domain.WorkerEventReaped || ev.WorkItemID != "" || ev.VMName != "worker-wi-unknown" || ev.Reason != "idle_timeout" {
		t.Fatalf("event = %+v", ev)
	}
	cancel()
	for range ch { // drains, then closes
	}
}

func TestWatchWorkerEvents_UnsupportedAndReconnect(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			http.Error(w, "not implemented", http.StatusNotImplemented)
			return
		}
		// Second connection: one event, then disconnect.
		_, _ = fmt.Fprintf(w, "event: reaped\ndata: {\"vm_name\":\"worker-wi-%d\"}\n\n", n)
	}))
	defer srv.Close()
	d := New(Config{BaseURLs: []string{srv.URL}})
	d.eventRetryMin, d.eventUnsupportedRetry = 10*time.Millisecond, 20*time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := d.WatchWorkerEvents(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if ev := recvEvent(t, ch); ev.VMName != "worker-wi-2" {
		t.Fatalf("event = %+v", ev)
	}
	if ev := recvEvent(t, ch); ev.VMName != "worker-wi-3" {
		t.Fatalf("event after reconnect = %+v", ev)
	}
	cancel()
	for range ch {
	}
}

func recvEvent(t *testing.T, ch <-chan domain.WorkerEvent) domain.WorkerEvent {
	t.Helper()
	select {
	case ev, ok := <-ch:
		if !ok {
			t.Fatal("event channel closed")
		}
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for worker event")
	}
	return domain.WorkerEvent{}
}

func TestTeardownExitedWorker_RemovesClonesOnly(t *testing.T) {
	n := newStatefulNexus(t, "flow-state", "flow-secrets")
	d := New(Config{BaseURLs: []string{n.srv.URL}})
	ctx := context.Background()
	if _, err := d.SpawnWorker(ctx, workerSpec("")); err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	n.vms["worker-wi-6a4d6f5f"].State = "stopped"
	n.mu.Unlock()
	st, err := d.InspectWorker(ctx, "wi_6a4d6f5f", "")
	if err != nil || !domain.WorkerStateDead(st.State) {
		t.Fatalf("inspect = %+v, %v", st, err)
	}
	if err := d.TeardownWorker(ctx, "wi_6a4d6f5f", ""); err != nil {
		t.Fatal(err)
	}
	for name := range n.drives {
		if strings.HasPrefix(name, "wrk-") || strings.HasPrefix(name, "sec-") {
			t.Fatalf("clone %s left behind", name)
		}
	}
	if n.drives["flow-state"] == nil || n.drives["flow-secrets"] == nil {
		t.Fatal("teardown must never touch the master drives")
	}
}

func TestHeartbeatWorker(t *testing.T) {
	status := http.StatusOK
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.Path)
		w.WriteHeader(status)
	}))
	defer srv.Close()
	d := New(Config{BaseURLs: []string{"http://127.0.0.1:1", srv.URL}})
	ctx := context.Background()
	st := domain.WorkerStatus{VMName: "worker-wi-1", VMID: "vm_9", Node: srv.URL}

	if err := d.HeartbeatWorker(ctx, st); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "POST /v1/vms/vm_9/heartbeat" {
		t.Fatalf("requests = %v", got)
	}
	for _, code := range []int{http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented} {
		status = code
		if err := d.HeartbeatWorker(ctx, st); !errors.Is(err, domain.ErrWorkerHeartbeatUnsupported) {
			t.Fatalf("status %d: err = %v, want ErrWorkerHeartbeatUnsupported", code, err)
		}
	}
	for _, code := range []int{http.StatusConflict, http.StatusForbidden, http.StatusInternalServerError} {
		status = code
		if err := d.HeartbeatWorker(ctx, st); err == nil || errors.Is(err, domain.ErrWorkerHeartbeatUnsupported) {
			t.Fatalf("status %d: err = %v, want a plain failure", code, err)
		}
	}
	// A node that is not configured is never contacted.
	st.Node = "http://elsewhere.invalid"
	if err := d.HeartbeatWorker(ctx, st); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("unknown node: err = %v", err)
	}
}
