// SPDX-License-Identifier: Apache-2.0
package hive

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

func TestWakeSpecClient(t *testing.T) {
	answers := map[string]struct {
		code int
		body string
	}{
		"/v1/agents/a1/wake-spec": {200, `{"agent_id":"a1","cores":2,"memory_gib":4,"env":{"ROLE":"x"},"state_drive":"st",
			"secrets_drive_read_only":true,"shares":["s"],"restart_policy":"always","runs_as":"bot","max_idle_minutes":3,
			"tags":["agent"],"root_size":"10G","created_at":"2026-12-19T00:00:00Z","future":{"x":1}}`},
		"/v1/agents/none/wake-spec": {404, `{"detail":"no wake spec"}`},
		"/v1/agents/null/wake-spec": {200, `null`},
		"/v1/agents/down/wake-spec": {503, `{"detail":"down"}`},
		"/v1/agents/nope/wake-spec": {403, `{"detail":"forbidden"}`},
		"/v1/agents/bad/wake-spec":  {200, `{"cores":"many"}`},
	}
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		a, ok := answers[r.URL.Path]
		if !ok || r.Method != http.MethodGet {
			w.WriteHeader(500)
			return
		}
		w.WriteHeader(a.code)
		_, _ = io.WriteString(w, a.body)
	}))
	defer srv.Close()
	c, err := NewWakeSpecClient(svcclient.Config{BaseURL: srv.URL, Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	spec, err := c.GetAgentWakeSpec(ctx, "a1")
	if err != nil || spec == nil {
		t.Fatalf("spec %v err %v", spec, err)
	}
	if spec.Cores != 2 || spec.MemoryGiB != 4 || spec.Env["ROLE"] != "x" || spec.StateDrive != "st" || !spec.SecretsDriveReadOnly ||
		len(spec.Shares) != 1 || spec.RestartPolicy != "always" || spec.RunsAs != "bot" || spec.MaxIdleMinutes != 3 || auth != "Bearer tok" {
		t.Errorf("spec = %+v, auth %q", spec, auth)
	}
	for _, id := range []string{"none", "null"} {
		if spec, err := c.GetAgentWakeSpec(ctx, id); spec != nil || err != nil {
			t.Errorf("%s: %v %v", id, spec, err)
		}
	}
	if _, err := c.GetAgentWakeSpec(ctx, "down"); !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Errorf("down: %v", err)
	}
	if _, err := c.GetAgentWakeSpec(ctx, "nope"); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Errorf("forbidden: %v", err)
	}
	if _, err := c.GetAgentWakeSpec(ctx, "bad"); err == nil {
		t.Error("bad spec accepted")
	}
	if _, err := c.GetAgentWakeSpec(ctx, ""); !errors.Is(err, domain.ErrValidation) {
		t.Errorf("empty ID: %v", err)
	}
}

func TestWakeSpecClient_HasAgentVM(t *testing.T) {
	answers := map[string]struct {
		code int
		body string
		want bool
		err  error // errAny: any error
	}{
		"today":   {200, `{"ID":"today","Name":"lead","NexusVMID":"vm-1","roles":[]}`, true, nil},
		"wire":    {200, `{"id":"wire","name":"lead","nexus_vm_id":"vm-1"}`, true, nil},
		"empty":   {200, `{"ID":"empty","NexusVMID":""}`, false, nil},
		"blank":   {200, `{"ID":"blank","NexusVMID":"  "}`, false, nil},
		"without": {200, `{"ID":"without"}`, false, nil},
		"unknown": {404, `{"error":"agent not found"}`, false, nil},
		"broken":  {500, `{"error":"broken"}`, false, errAny},
		"down":    {503, `{"error":"down"}`, false, domain.ErrRuntimeUnavailable},
		"nope":    {403, `{"error":"forbidden"}`, false, domain.ErrPermissionDenied},
		"bad":     {200, `{"NexusVMID":7}`, false, errAny},
		"cut":     {200, `{"NexusVMID":"vm-1"`, false, errAny},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a, ok := answers[strings.TrimPrefix(r.URL.Path, "/v1/agents/")]
		if !ok || r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(a.code)
		_, _ = io.WriteString(w, a.body)
	}))
	c, err := NewWakeSpecClient(svcclient.Config{BaseURL: srv.URL, Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	for id, tc := range answers {
		got, err := c.HasAgentVM(t.Context(), id)
		if got != tc.want || (err != nil) != (tc.err != nil) || (tc.err != errAny && !errors.Is(err, tc.err)) {
			t.Errorf("%s: %v, %v", id, got, err)
		}
	}
	if _, err := c.HasAgentVM(t.Context(), ""); !errors.Is(err, domain.ErrValidation) {
		t.Errorf("empty ID: %v", err)
	}
	srv.Close()
	if got, err := c.HasAgentVM(t.Context(), "today"); got || err == nil {
		t.Errorf("Hive unreachable: %v, %v", got, err)
	}
}

var errAny = errors.New("any error")
