// SPDX-License-Identifier: Apache-2.0
package hive

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

func TestWakeClient_Statuses(t *testing.T) {
	cases := []struct {
		code int
		body string
		want domain.WakeAgentResult
	}{
		{202, `{"status":"waking","agent_id":"a1","nexus_vm_id":"vm1","recreated":true}`,
			domain.WakeAgentResult{Status: domain.WakeStatusWaking, AgentID: "a1", NexusVMID: "vm1", Recreated: true, HTTPStatus: 202}},
		{200, `{"status":"already_running","agent_id":"a1","nexus_vm_id":"vm1","recreated":false}`,
			domain.WakeAgentResult{Status: domain.WakeStatusAlreadyRunning, AgentID: "a1", NexusVMID: "vm1", HTTPStatus: 200}},
		{409, `{"status":"disabled","error":"off"}`,
			domain.WakeAgentResult{Status: domain.WakeStatusDisabled, AgentID: "a/1", Error: "off", HTTPStatus: 409}},
		{409, `{"status":"locked","error":"busy"}`,
			domain.WakeAgentResult{Status: domain.WakeStatusLocked, AgentID: "a/1", Error: "busy", HTTPStatus: 409}},
		{404, `{"status":"not_wakeable","error":"no such agent"}`,
			domain.WakeAgentResult{Status: domain.WakeStatusNotWakeable, AgentID: "a/1", Error: "no such agent", HTTPStatus: 404}},
		{422, `{"status":"not_wakeable","error":"pooled"}`,
			domain.WakeAgentResult{Status: domain.WakeStatusNotWakeable, AgentID: "a/1", Error: "pooled", HTTPStatus: 422}},
		{503, `{"status":"capacity_exceeded","retry_after_seconds":42,"error":"full"}`,
			domain.WakeAgentResult{Status: domain.WakeStatusCapacityExceeded, AgentID: "a/1", RetryAfter: 42 * time.Second, Error: "full", HTTPStatus: 503}},
		{502, `{"status":"nexus_unavailable","error":"down"}`,
			domain.WakeAgentResult{Status: domain.WakeStatusNexusUnavailable, AgentID: "a/1", Error: "down", HTTPStatus: 502}},
		{503, `{"status":"nexus_unavailable","error":"down"}`,
			domain.WakeAgentResult{Status: domain.WakeStatusNexusUnavailable, AgentID: "a/1", Error: "down", HTTPStatus: 503}},
		{502, `{"status":"drive_attached","error":"elsewhere"}`,
			domain.WakeAgentResult{Status: domain.WakeStatusDriveAttached, AgentID: "a/1", Error: "elsewhere", HTTPStatus: 502}},
		{503, `{"status":"drive_attached","error":"elsewhere"}`,
			domain.WakeAgentResult{Status: domain.WakeStatusDriveAttached, AgentID: "a/1", Error: "elsewhere", HTTPStatus: 503}},
	}
	for _, tc := range cases {
		var gotPath, gotAuth string
		var gotBody map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath, gotAuth = r.URL.EscapedPath(), r.Header.Get("Authorization")
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &gotBody)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(tc.code)
			_, _ = io.WriteString(w, tc.body)
		}))
		c, err := NewWakeClient(svcclient.Config{BaseURL: srv.URL, Token: "tok"})
		if err != nil {
			t.Fatal(err)
		}
		got, err := c.WakeAgent(context.Background(), domain.WakeAgentRequest{
			AgentID: "a/1", Reason: domain.WakeReasonMention, Channel: "flow", MessageID: 9, RequestedBy: "kaz"})
		srv.Close()
		if err != nil {
			t.Errorf("%d %s: err %v", tc.code, tc.body, err)
			continue
		}
		if got != tc.want {
			t.Errorf("%d %s:\n got %+v\nwant %+v", tc.code, tc.body, got, tc.want)
		}
		if gotPath != "/v1/agents/a%2F1/wake" || gotAuth != "Bearer tok" {
			t.Errorf("path %s auth %q", gotPath, gotAuth)
		}
		if gotBody["reason"] != "mention" || gotBody["channel"] != "flow" || gotBody["message_id"] != float64(9) || gotBody["requested_by"] != "kaz" {
			t.Errorf("body = %v", gotBody)
		}
	}
}

func TestWakeClient_OmitsZeroFields(t *testing.T) {
	var raw string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		raw = string(b)
		w.WriteHeader(202)
		_, _ = io.WriteString(w, `{"status":"waking"}`)
	}))
	defer srv.Close()
	c, _ := NewWakeClient(svcclient.Config{BaseURL: srv.URL})
	got, err := c.WakeAgent(context.Background(), domain.WakeAgentRequest{AgentID: "a"})
	if err != nil || got.AgentID != "a" || raw != "{}" {
		t.Fatalf("got %+v err %v body %q", got, err, raw)
	}
	if _, err := c.WakeAgent(context.Background(), domain.WakeAgentRequest{}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("empty agent: %v", err)
	}
}

func TestWakeClient_Errors(t *testing.T) {
	cases := []struct {
		code int
		body string
		want error
	}{
		{500, `{"status":"nexus_unavailable"}`, domain.ErrRuntimeUnavailable},
		{503, `<html>bad gateway</html>`, domain.ErrRuntimeUnavailable},
		{401, `{"error":"no"}`, domain.ErrPermissionDenied},
		{403, `{"status":"disabled"}`, domain.ErrPermissionDenied},
		{404, `not found`, domain.ErrNotFound},
		{409, `{"status":"waking"}`, nil},
		{200, `{}`, nil},
	}
	for _, tc := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.code)
			_, _ = io.WriteString(w, tc.body)
		}))
		c, _ := NewWakeClient(svcclient.Config{BaseURL: srv.URL})
		res, err := c.WakeAgent(context.Background(), domain.WakeAgentRequest{AgentID: "a"})
		srv.Close()
		if err == nil {
			t.Errorf("%d %s: no error (res %+v)", tc.code, tc.body, res)
			continue
		}
		if tc.want != nil && !errors.Is(err, tc.want) {
			t.Errorf("%d %s: err %v, want %v", tc.code, tc.body, err, tc.want)
		}
		if res.HTTPStatus != tc.code {
			t.Errorf("%d: HTTPStatus %d", tc.code, res.HTTPStatus)
		}
	}

	// Transport failure.
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	c, _ := NewWakeClient(svcclient.Config{BaseURL: url})
	if _, err := c.WakeAgent(context.Background(), domain.WakeAgentRequest{AgentID: "a"}); !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Fatalf("transport: %v", err)
	}
}
