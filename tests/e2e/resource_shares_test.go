// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// A share starts a sleeping agent once, and nothing else about it does.
func TestResourceShares(t *testing.T) {
	env := harness.NewEnv(t, harness.WithEnvExtraArgs("--schedule-tick-interval=100ms", "--wake-keepalive=500ms"))
	defer env.Cleanup(t)
	var directory []harness.HivePrincipal
	for _, id := range []string{"app-lead", "quiet-lead", "app-dev"} {
		env.Hive.AddSleepingAgent(id)
		directory = append(directory, harness.HivePrincipal{Kind: "agent", Principal: id, Username: id, AgentAccessState: harness.AgentActive})
	}
	env.Hive.SetPrincipals(directory...)
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev", "user"))
	expect(t, c, http.StatusCreated, "POST", "/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": "workers",
		"integration_configs": []map[string]any{{"adapter_type": "runtime", "config": map[string]any{"worker_identity": "app-dev"}}},
	}, nil)
	key := func(principal string) string {
		var out struct {
			Key string `json:"plaintext_api_key"`
		}
		expect(t, c, http.StatusCreated, "POST", "/v1/keys", map[string]any{"name": principal, "principal": principal}, &out)
		return out.Key
	}
	nexus := harness.NewClient(env.Daemon.BaseURL(), key("service-nexus"))

	event := func(action, recipient, version string) map[string]any {
		return map[string]any{"action": action, "resource_kind": "browser", "resource_id": "rdev_1", "recipient_agent_id": recipient,
			"sharer": "sam", "scope": "session", "version": version}
	}
	send := func(body map[string]any, want string) {
		t.Helper()
		var got struct {
			Status string `json:"status"`
			WakeID string `json:"wake_id"`
		}
		expect(t, nexus, http.StatusOK, "POST", "/v1/resource-share-events", body, &got)
		if got.Status != want || (got.WakeID != "") != (want == "queued" || want == "delivered") {
			t.Fatalf("%v: %+v, want %s", body, got, want)
		}
	}

	expect(t, c, http.StatusForbidden, "POST", "/v1/resource-share-events", event("shared", "app-lead", "g1"), nil)
	printer := event("shared", "app-lead", "g1")
	printer["resource_kind"] = "printer"
	expect(t, nexus, http.StatusForbidden, "POST", "/v1/resource-share-events", printer, nil)
	expect(t, nexus, http.StatusBadRequest, "POST", "/v1/resource-share-events", event("shared", "nobody", "g1"), nil)

	send(event("shared", "app-lead", "g1"), "queued")
	send(event("shared", "app-lead", "g1"), "coalesced")
	eventually(t, "Hive to be asked to start the lead", func() bool { return env.Hive.WakeCalls("app-lead") == 1 })
	stream := openWakeStream(t, env.Daemon.BaseURL(), key("app-lead"), "/v1/agents/me/wakes/stream", "")
	if w := nextWake(t, stream, 10*time.Second); w.Data.Reason != "resource_share" || !strings.Contains(w.Data.Prompt, "- Resource ID: rdev_1\n") {
		t.Fatalf("wake = %+v", w)
	}
	send(event("shared", "app-lead", "g1"), "coalesced")
	send(event("revoked", "app-lead", "g1"), "delivered")
	if w := nextWake(t, stream, 10*time.Second); !strings.HasPrefix(w.Data.Prompt, "Notice: your access to a resource was revoked.") {
		t.Fatalf("wake = %+v", w)
	}

	send(event("revoked", "quiet-lead", "g1"), "ignored_offline")
	send(event("shared", "quiet-lead", "g1"), "suppressed")
	send(event("shared", "app-dev", "g1"), "suppressed")
	time.Sleep(time.Second)
	for id, want := range map[string]int{"app-lead": 1, "quiet-lead": 0, "app-dev": 0} {
		if n := env.Hive.WakeCalls(id); n != want {
			t.Errorf("%s: %d wake calls, want %d", id, n, want)
		}
	}
}
