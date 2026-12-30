// SPDX-License-Identifier: Apache-2.0
package sharkfin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/log"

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
	var got []domain.WakeEvent
	err := a.StreamWakeEvents(context.Background(), func(ev domain.WakeEvent) error {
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
	err := New(srv.URL, "").StreamWakeEvents(context.Background(), func(domain.WakeEvent) error { n++; return stop })
	if !errors.Is(err, stop) || n != 1 {
		t.Fatalf("err=%v n=%d", err, n)
	}
}

func TestAdapter_StreamWakeEventsRefused(t *testing.T) {
	for code, want := range map[int]error{401: domain.ErrPermissionDenied, 403: domain.ErrPermissionDenied, 404: domain.ErrNotFound} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "wake policy closed", code)
		}))
		err := New(srv.URL, "").StreamWakeEvents(context.Background(), func(domain.WakeEvent) error { return nil })
		srv.Close()
		if !errors.Is(err, want) || !strings.Contains(err.Error(), "wake policy closed") {
			t.Errorf("HTTP %d: err = %v", code, err)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(502) }))
	defer srv.Close()
	err := New(srv.URL, "").StreamWakeEvents(context.Background(), func(domain.WakeEvent) error { return nil })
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
		done <- New(srv.URL, "").StreamWakeEvents(ctx, func(domain.WakeEvent) error { return nil })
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

func TestAdapter_StreamWakeEventsNumbersAndStrings(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// No event has a resolved_handle.
		fmt.Fprint(w, "event: offline_mention\ndata: {\"target\":\"a\",\"seq\":7,\"message_id\":9007199254740993}\n\n")
		fmt.Fprint(w, "event: offline_mention\ndata: {\"target\":\"a\",\"seq\":7,\"message_id\":\"9007199254740993\"}\n\n")
		fmt.Fprint(w, "event: offline_mention\ndata: {\"target\":\"a\",\"seq\":\"7\",\"message_id\":\"9007199254740993\"}\n\n")
		fmt.Fprint(w, "event: offline_mention\ndata: {\"target\":\"a\",\"seq\":\"7\",\"message_id\":null}\n\n")
		fmt.Fprint(w, "event: offline_mention\ndata: {\"target\":\"a\",\"seq\":\"7\"}\n\n")
	}))
	defer srv.Close()
	var got []domain.WakeEvent
	err := New(srv.URL, "").StreamWakeEvents(context.Background(), func(ev domain.WakeEvent) error {
		got = append(got, ev)
		return nil
	})
	if !errors.Is(err, io.EOF) {
		t.Fatalf("err = %v, want EOF", err)
	}
	want := []int64{9007199254740993, 9007199254740993, 9007199254740993, 0, 0}
	if len(got) != len(want) {
		t.Fatalf("got %d events, want %d: %+v", len(got), len(want), got)
	}
	for i, ev := range got {
		if ev.Target != "a" || ev.Seq != 7 || ev.MessageID != want[i] || ev.ResolvedHandle != "" {
			t.Errorf("event %d = %+v, want message_id %d", i, ev, want[i])
		}
	}
}

func TestAdapter_StreamWakeEventsLogsUnparsable(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for range 3 {
			fmt.Fprint(w, "event: offline_mention\ndata: {\"target\":\"a\",\"seq\":7,\"message_id\":\"msg_1\",\"body\":\"private words\"}\n\n")
		}
		fmt.Fprint(w, "event: offline_mention\ndata: {\"target\":\"b\",\"seq\":8}\n\n")
	}))
	defer srv.Close()
	a := New(srv.URL, "")
	stream := func() {
		t.Helper()
		var got []string
		err := a.StreamWakeEvents(context.Background(), func(ev domain.WakeEvent) error {
			got = append(got, ev.Target)
			return nil
		})
		if !errors.Is(err, io.EOF) || len(got) != 1 || got[0] != "b" {
			t.Fatalf("got %v, err = %v: the stream must go on after a bad event", got, err)
		}
	}
	const msg = "can't be parsed"

	stream()
	out := logs.String()
	if strings.Count(out, msg) != 1 {
		t.Fatalf("want one warning for three bad events, got:\n%s", out)
	}
	for _, want := range []string{"WARN", "event=offline_mention", "field messageId"} {
		if !strings.Contains(out, want) {
			t.Errorf("warning lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "private") {
		t.Errorf("warning quotes the message body:\n%s", out)
	}

	stream() // a reconnect does not reset the limit
	if n := strings.Count(logs.String(), msg); n != 1 {
		t.Fatalf("%d warnings after a reconnect, want 1", n)
	}

	a.wakeParse.last = time.Now().Add(-wakeParseWarnEvery)
	logs.Reset()
	stream()
	if out := logs.String(); strings.Count(out, msg) != 1 || !strings.Contains(out, "suppressed=5") {
		t.Fatalf("want one warning that counts 5 suppressed, got:\n%s", out)
	}
}

func TestParseWakeEventErrors(t *testing.T) {
	for data, want := range map[string]string{
		`{"message_id":"secret"}`:           "invalid value for int64 field messageId",
		`{"seq":1.5}`:                       "invalid value for int64 field seq",
		`{"body":5550100}`:                  "invalid value for string field body",
		`{"body":"a" secret}`:               "syntax error (line 1:",
		`{"body":"secret`:                   "invalid JSON",
		`secret`:                            "syntax error (line 1:1)",
		`{"sent_at":"secret","target":"a"}`: "sent_at is not an RFC 3339 time",
	} {
		_, err := parseWakeEvent(domain.WakeEventMention, []byte(data))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", data, err, want)
			continue
		}
		if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "5550100") {
			t.Errorf("%s: error quotes the input: %v", data, err)
		}
	}
}

func TestParseWakeEventAllFields(t *testing.T) {
	got, err := parseWakeEvent(domain.WakeEventMention, []byte(`{"event":"offline_mention","target":"a","target_id":"i","target_type":"agent","resolved_handle":"h","from":"kaz","from_type":"user","channel":"flow","channel_uuid":"u","channel_type":"public","seq":7,"message_id":9,"body":"hi","sent_at":"2026-12-18T10:00:00.5Z","new_field":1}`))
	want := domain.WakeEvent{
		Event: "offline_mention", Target: "a", TargetID: "i", TargetType: "agent", ResolvedHandle: "h", From: "kaz", FromType: "user",
		Channel: "flow", ChannelUUID: "u", ChannelType: "public", Seq: 7, MessageID: 9, Body: "hi",
		SentAt: time.Date(2026, 12, 18, 10, 0, 0, 500000000, time.UTC),
	}
	if err != nil || got != want {
		t.Fatalf("got %+v, %v\nwant %+v", got, err, want)
	}
}

func TestAdapter_CheckWakeTarget(t *testing.T) {
	const proof = "opaque-proof"
	ev := domain.WakeEvent{ChannelUUID: "uuid", TargetID: "id-a", Target: "a", MessageID: 1 << 60, TargetProof: proof}
	for _, tc := range []struct {
		status    int
		body      string
		want, err bool
	}{
		{200, `{"eligible":true}`, true, false},
		{200, `{"eligible":true,"later":1}`, true, false},
		{200, `{"eligible":false}`, false, false},
		{200, `{}`, false, false},
		{200, `{"eligible":null}`, false, false},
		{200, `{"eligible":"` + proof + `"}`, false, true},
		{200, ``, false, true},
		{201, `{"eligible":true}`, false, true},
		{204, ``, false, true},
		{400, `{"error":"bad ` + proof + `"}`, false, true},
		{401, `{"eligible":true}`, false, true},
		{403, proof, false, true},
		{404, ``, false, true},
		{503, `{"eligible":true}`, false, true},
	} {
		var got map[string]any
		var line string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			line = r.Method + " " + r.URL.String() + " " + r.Header.Get("Authorization")
			readJSON(t, r, &got)
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, tc.body)
		}))
		ok, err := New(srv.URL, "sfk_x").CheckWakeTarget(t.Context(), ev)
		srv.Close()
		if ok != tc.want || (err != nil) != tc.err {
			t.Errorf("%d %s: %v, %v", tc.status, tc.body, ok, err)
		}
		if err != nil && strings.Contains(err.Error(), proof) {
			t.Errorf("the error quotes the proof: %v", err)
		}
		want := map[string]any{"channel_uuid": "uuid", "target_id": "id-a", "target": "a", "message_id": "1152921504606846976", "target_proof": proof}
		if line != "POST /api/v1/wake/check-target Bearer sfk_x" || !reflect.DeepEqual(got, want) {
			t.Fatalf("request %s %v", line, got)
		}
	}
	srv := httptest.NewServer(nil)
	srv.Close()
	if ok, err := New(srv.URL, "").CheckWakeTarget(t.Context(), ev); ok || err == nil || strings.Contains(err.Error(), proof) {
		t.Errorf("no answer: %v, %v", ok, err)
	}
}
