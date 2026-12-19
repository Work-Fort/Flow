// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestWakeRules_DualForgePresets covers the wake presets of a dual-forge
// instance end to end: a blocked_by link made through REST is kept both
// ways, and closing the blocker (the last active item) posts both the
// unblocked notice and the idle-backlog wake, listing the now-ready item.
func TestWakeRules_DualForgePresets(t *testing.T) {
	env := harness.NewEnv(t)
	t.Cleanup(func() { env.Cleanup(t) })
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))

	var inst struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "key": "wake", "name": "Wake",
		"integration_configs": []map[string]any{{"adapter_type": "chat", "config": map[string]any{"channel": "wake-chan"}}},
	}, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: status=%d body=%s err=%v", status, body, err)
	}
	type item struct {
		ID string `json:"id"`
	}
	newItem := func(title string) string {
		t.Helper()
		var it item
		if status, body, err := c.PostJSON("/v1/instances/"+inst.ID+"/items", map[string]any{"title": title}, &it); err != nil || status != http.StatusCreated {
			t.Fatalf("create item: status=%d body=%s err=%v", status, body, err)
		}
		return it.ID
	}
	blocker, blocked := newItem("Blocker"), newItem("Blocked")
	if status, body, err := c.PostJSON("/v1/items/"+blocked+"/links", map[string]any{
		"adapter": "flow", "service_type": "blocked_by", "external_id": blocker,
	}, nil); err != nil || status != http.StatusOK {
		t.Fatalf("link: status=%d body=%s err=%v", status, body, err)
	}
	var links []struct {
		ServiceType string `json:"service_type"`
		ExternalID  string `json:"external_id"`
	}
	if status, body, err := c.GetJSON("/v1/items/"+blocker+"/links", &links); err != nil || status != http.StatusOK {
		t.Fatalf("links: status=%d body=%s err=%v", status, body, err)
	}
	if len(links) != 1 || links[0].ServiceType != "blocks" || links[0].ExternalID != blocked {
		t.Fatalf("blocker links = %+v, want blocks %s", links, blocked)
	}
	if status, body, err := c.PostJSON("/v1/items/"+blocked+"/links", map[string]any{
		"adapter": "flow", "service_type": "blocks", "external_id": "wi_missing",
	}, nil); err != nil || status != http.StatusNotFound {
		t.Fatalf("link to a missing item: status=%d body=%s err=%v", status, body, err)
	}

	move := func(id, tr string) {
		t.Helper()
		if status, body, err := c.PostJSON("/v1/items/"+id+"/transition", map[string]any{"transition_id": tr, "actor_agent_id": "usr-dev", "reason": "superseded"}, nil); err != nil || status != http.StatusOK {
			t.Fatalf("transition %s %s: status=%d body=%s err=%v", id, tr, status, body, err)
		}
	}
	move(blocker, "trn_df_triage_close")

	posts := func(substr string) []harness.SharkfinMessage {
		var out []harness.SharkfinMessage
		for _, m := range env.Sharkfin.Messages() {
			if m.Channel == "wake-chan" && strings.Contains(m.Body, substr) {
				out = append(out, m)
			}
		}
		return out
	}
	eventually(t, "unblocked and idle posts", func() bool {
		return len(posts("is now unblocked")) == 1 && len(posts("has no active work")) == 1
	})
	if p := posts("is now unblocked")[0]; !strings.Contains(p.Body, blocked) || !strings.Contains(p.Body, blocker) {
		t.Errorf("unblocked post = %q", p.Body)
	}
	if p := posts("has no active work")[0]; !strings.Contains(p.Body, "(1)") || !strings.Contains(p.Body, blocked) {
		t.Errorf("idle post = %q, want 1 ready item: %s", p.Body, blocked)
	}
}
