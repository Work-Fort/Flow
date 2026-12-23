// SPDX-License-Identifier: Apache-2.0
package hive

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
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
