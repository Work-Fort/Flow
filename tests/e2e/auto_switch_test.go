// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// The auto switch moves three agents to an account that has reset. It wakes the
// one with an item under way and the one whose account was exhausted, not the
// idle one that had a working account.
func TestAutoSwitch_WakesOnlyAgentsThatNeedIt(t *testing.T) {
	hour := time.Hour.Milliseconds()
	now := time.Now().UnixMilli()
	answer := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	// Until ready, no account can take agents.
	var ready, switched atomic.Bool
	allot := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		pool := func(account string, left float64) map[string]any {
			return map[string]any{"provider": "claude", "account": account, "fresh": true, "headroom": left, "updatedAt": now,
				"windows": []map[string]any{{"primary": true, "remaining": left, "resetsAt": now + 5*hour}}}
		}
		work := 0.0
		if ready.Load() {
			work = 100
		}
		answer(w, http.StatusOK, map[string]any{"pools": []any{pool("work", work), pool("personal", 40), pool("empty", 0)}})
	}))
	t.Cleanup(allot.Close)

	hive := harness.NewFakeHive()
	hiveURL, stopHive := hive.Start()
	t.Cleanup(stopHive)
	target, err := url.Parse(hiveURL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/auto-switch/agents":
			agent := func(id, account string) map[string]any {
				if switched.Load() {
					account = "work"
				}
				return map[string]any{"id": id, "name": id, "account": account, "accounts": []any{map[string]any{"account": "work", "usable": true}}}
			}
			answer(w, http.StatusOK, map[string]any{"agents": []any{agent("busy", "personal"), agent("idle", "personal"), agent("cutoff", "empty")}})
		case r.URL.Path == "/v1/auto-switch" && r.Method == http.MethodPost:
			switched.Store(true)
			answer(w, http.StatusCreated, map[string]any{"id": "rol_1"})
		case strings.HasPrefix(r.URL.Path, "/v1/account-rollouts/"):
			answer(w, http.StatusOK, map[string]any{"id": "rol_1", "state": "done"})
		default:
			proxy.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(front.Close)

	env := harness.NewEnv(t, harness.WithEnvExtraArgs("--hive-url", front.URL, "--allot-url", allot.URL,
		"--auto-switch", "on", "--auto-switch-interval", "100ms", "--wake-keepalive", "500ms"))
	t.Cleanup(func() { env.Cleanup(t) })
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))
	streams, tokens := map[string]<-chan wakeFrame{}, map[string]string{}
	for _, id := range []string{"busy", "idle", "cutoff"} {
		tokens[id] = env.Daemon.SignJWT(id, id, id, "agent")
		streams[id] = openWakeStream(t, env.Daemon.BaseURL(), tokens[id], "/v1/agents/me/wakes/stream", "")
	}

	var inst, item struct {
		ID string `json:"id"`
	}
	expect(t, c, http.StatusCreated, "POST", "/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": "switching"}, &inst)
	expect(t, c, http.StatusCreated, "POST", "/v1/instances/"+inst.ID+"/items", map[string]any{"title": "Work", "assigned_agent_id": "busy"}, &item)
	assigned := nextWake(t, streams["busy"], 10*time.Second)
	expect(t, harness.NewClient(env.Daemon.BaseURL(), tokens["busy"]), http.StatusNoContent, "POST", "/v1/wakes/"+assigned.Data.WakeID+"/ack", nil, nil)
	expect(t, c, http.StatusOK, "POST", "/v1/items/"+item.ID+"/transition", map[string]any{"transition_id": "trn_df_start", "actor_agent_id": "usr-dev"}, nil)

	ready.Store(true)
	for _, id := range []string{"busy", "cutoff"} {
		if w := nextWake(t, streams[id], 10*time.Second); w.Data.Reason != "auto_switch" || w.Data.AgentID != id {
			t.Errorf("wake of %s = %+v", id, w)
		}
	}
	select {
	case w := <-streams["idle"]:
		t.Errorf("the idle agent was woken: %+v", w)
	case <-time.After(time.Second):
	}
}
