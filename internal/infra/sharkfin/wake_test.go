// SPDX-License-Identifier: Apache-2.0
package sharkfin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestAdapter_AddReaction(t *testing.T) {
	var path, auth string
	var body map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth = r.URL.EscapedPath(), r.Header.Get("Authorization")
		if r.Method != http.MethodPost {
			t.Errorf("method = %s", r.Method)
		}
		readJSON(t, r, &body)
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	a := New(srv.URL, "sfk_x")
	if err := a.AddReaction(context.Background(), "a/b", 42, "⏳"); err != nil {
		t.Fatal(err)
	}
	if path != "/api/v1/channels/a%2Fb/messages/42/reactions" || auth != "Bearer sfk_x" || body["emoji"] != "⏳" {
		t.Fatalf("path=%s auth=%q body=%v", path, auth, body)
	}
}

func TestAdapter_AddReactionError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	if err := New(srv.URL, "").AddReaction(context.Background(), "c", 1, "⏳"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestAdapter_StreamWakeEvents(t *testing.T) {
	big := strings.Repeat("x", 200<<10) // beyond bufio.Scanner's 64 KiB
	var gotAccept, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAccept, gotAuth = r.Header.Get("Accept"), r.Header.Get("Authorization")
		if r.URL.Path != WakeEventsPath {
			t.Errorf("path = %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, ": connected\n\n")
		fmt.Fprint(w, ": keepalive\n\n")
		fmt.Fprint(w, "event: other\ndata: {\"target\":\"nope\"}\n\n")
		fmt.Fprint(w, "event: offline_mention\ndata: {\"event\":\"offline_mention\",\"target\":\"agent-a\",\n")
		fmt.Fprint(w, "data: \"target_type\":\"agent\",\"channel\":\"flow\",\"seq\":7,\"from\":\"kaz\",\"sent_at\":\"2026-12-18T10:00:00Z\"}\r\n\r\n")
		fmt.Fprint(w, "event: offline_mention\ndata: not json\n\n")
		fmt.Fprintf(w, "event: offline_mention\ndata: {\"target\":\"agent-b\",\"channel\":\"c\",\"seq\":8,\"body\":%q}\n\n", big)
		fmt.Fprint(w, "event: offline_mention\ndata: {\"target\":\"partial\"}\n") // no blank line: dropped
	}))
	defer srv.Close()
	a := New(srv.URL, "wf-svc_k")
	if a.client.http.Timeout == 0 {
		t.Fatal("REST client must keep its timeout")
	}
	if a.client.streamHTTP().Timeout != 0 || a.client.streamHTTP().Transport != a.client.http.Transport {
		t.Fatal("stream client must have no timeout and share the transport")
	}
	var got []domain.OfflineMentionEvent
	err := a.StreamWakeEvents(context.Background(), func(ev domain.OfflineMentionEvent) error {
		got = append(got, ev)
		return nil
	})
	if !errors.Is(err, io.EOF) {
		t.Fatalf("err = %v, want EOF", err)
	}
	if gotAccept != "text/event-stream" || gotAuth != "ApiKey-v1 wf-svc_k" {
		t.Fatalf("accept=%q auth=%q", gotAccept, gotAuth)
	}
	if len(got) != 2 {
		t.Fatalf("got %d events: %+v", len(got), got)
	}
	e := got[0]
	if e.Target != "agent-a" || e.TargetType != "agent" || e.Channel != "flow" || e.Seq != 7 || e.From != "kaz" ||
		!e.SentAt.Equal(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("event = %+v", e)
	}
	if got[1].Target != "agent-b" || len(got[1].Body) != len(big) || got[1].Event != "offline_mention" {
		t.Fatalf("big event: target %q body %d", got[1].Target, len(got[1].Body))
	}
}

func TestAdapter_StreamWakeEventsCallbackError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "event: offline_mention\ndata: {\"target\":\"a\"}\n\nevent: offline_mention\ndata: {\"target\":\"b\"}\n\n")
	}))
	defer srv.Close()
	stop := errors.New("stop")
	n := 0
	err := New(srv.URL, "").StreamWakeEvents(context.Background(), func(domain.OfflineMentionEvent) error { n++; return stop })
	if !errors.Is(err, stop) || n != 1 {
		t.Fatalf("err=%v n=%d", err, n)
	}
}

func TestAdapter_StreamWakeEventsRefused(t *testing.T) {
	for code, want := range map[int]error{401: domain.ErrPermissionDenied, 403: domain.ErrPermissionDenied, 404: domain.ErrNotFound} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "wake policy closed", code)
		}))
		err := New(srv.URL, "").StreamWakeEvents(context.Background(), func(domain.OfflineMentionEvent) error { return nil })
		srv.Close()
		if !errors.Is(err, want) || !strings.Contains(err.Error(), "wake policy closed") {
			t.Errorf("HTTP %d: err = %v", code, err)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(502) }))
	defer srv.Close()
	err := New(srv.URL, "").StreamWakeEvents(context.Background(), func(domain.OfflineMentionEvent) error { return nil })
	if err == nil || errors.Is(err, domain.ErrPermissionDenied) {
		t.Fatalf("502: err = %v", err)
	}
}

func TestAdapter_StreamWakeEventsContextCancel(t *testing.T) {
	connected := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, ": connected\n\n")
		w.(http.Flusher).Flush()
		close(connected)
		<-r.Context().Done()
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- New(srv.URL, "").StreamWakeEvents(ctx, func(domain.OfflineMentionEvent) error { return nil })
	}()
	<-connected
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stream did not end on cancel")
	}
}
