// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestReleaseHook_QueuesInfrastructureItem covers the release hook from
// Combine's feed to the infrastructure queue: one update item and one mention
// per matching ready release, nothing for history, failed releases or other
// tags, no second item after a restart, and one Sharkfin notice when the item
// cannot be queued.
func TestReleaseHook_QueuesInfrastructureItem(t *testing.T) {
	combine := &harness.FakeCombine{Repo: "demo"}
	combine.Append(map[string]any{"type": "release", "action": "ready", "tag": "v0.9.0"}) // read before priming
	combineURL, stopCombine := combine.Start()
	t.Cleanup(stopCombine)

	env := harness.NewEnv(t, harness.WithEnvExtraArgs("--combine-url", combineURL, "--github-events-interval", "50ms"))
	t.Cleanup(func() { env.Cleanup(t) })
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))

	type instance struct {
		ID string `json:"id"`
	}
	createInstance := func(name string, configs []map[string]any) string {
		t.Helper()
		var inst instance
		if status, body, err := c.PostJSON("/v1/instances", map[string]any{
			"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": name,
			"integration_configs": configs,
		}, &inst); err != nil || status != http.StatusCreated {
			t.Fatalf("create instance %s: status=%d body=%s err=%v", name, status, body, err)
		}
		return inst.ID
	}
	infra := createInstance("infra-queue", nil)
	src := createInstance("release-hook", []map[string]any{
		{"adapter_type": "combine", "config": map[string]any{"repo": "demo"}},
		{"adapter_type": "github", "config": map[string]any{"repo": "acme/demo", "default_base": "master", "events": true}},
		{"adapter_type": "release_hook", "config": map[string]any{
			"tool": "demo", "tag_pattern": "cli-v*", "strip_prefix": "cli-", "target_instance": infra,
			"notify_channel": "infrastructure", "notify_mentions": []string{"infrastructure"}}},
	})
	// A second instance of the same repository queues plain v* tags into an
	// instance that does not exist, so queueing fails.
	broken := createInstance("release-hook-broken", []map[string]any{
		{"adapter_type": "combine", "config": map[string]any{"repo": "demo"}},
		{"adapter_type": "github", "config": map[string]any{"repo": "acme/demo", "default_base": "master", "events": true}},
		{"adapter_type": "release_hook", "config": map[string]any{
			"tool": "demo", "target_instance": "ins_missing", "notify_channel": "infrastructure"}},
	})

	type item struct {
		ID     string            `json:"id"`
		Title  string            `json:"title"`
		Fields map[string]string `json:"fields"`
	}
	queued := func() []item {
		var out []item
		if status, body, err := c.GetJSON("/v1/instances/"+infra+"/items", &out); err != nil || status != http.StatusOK {
			t.Fatalf("list items: status=%d body=%s err=%v", status, body, err)
		}
		return out
	}
	mentions := func() []harness.SharkfinMessage {
		var out []harness.SharkfinMessage
		for _, m := range env.Sharkfin.Messages() {
			if m.Channel == "infrastructure" {
				out = append(out, m)
			}
		}
		return out
	}

	eventually(t, "first sync", combine.CaughtUp)
	combine.Append(map[string]any{"type": "release", "action": "ready", "tag": "cli-v0.8.0", "backfill": true})
	combine.Append(map[string]any{"type": "release", "action": "failed", "tag": "cli-v1.0.0-rc1"})
	combine.Append(map[string]any{"type": "release", "action": "ready", "tag": "client/go/v1.0.0"})
	combine.Append(map[string]any{"type": "release", "action": "ready", "tag": "cli-v1.0.0", "commit_sha": "abc1234def",
		"url": "https://github.com/acme/demo/releases/tag/cli-v1.0.0"})
	eventually(t, "update item", func() bool { return len(queued()) == 1 && len(mentions()) == 1 })

	it := queued()[0]
	if it.Title != "Update demo to v1.0.0" || it.Fields["tool"] != "demo" || it.Fields["repo"] != "acme/demo" ||
		it.Fields["tag"] != "v1.0.0" || it.Fields["source_tag"] != "cli-v1.0.0" || it.Fields["commit"] != "abc1234def" ||
		it.Fields["release_url"] != "https://github.com/acme/demo/releases/tag/cli-v1.0.0" ||
		it.Fields["event_id"] == "" || it.Fields["source_instance"] != src {
		t.Fatalf("item = %+v", it)
	}
	m := mentions()[0]
	if !slices.Equal(m.Mentions, []string{"infrastructure"}) || !strings.Contains(m.Body, it.ID) || !strings.Contains(m.Body, "`demo` `v1.0.0`") {
		t.Fatalf("mention = %+v", m)
	}

	// A restart reads the feed again from the saved cursor; no second item.
	env.Daemon.Restart(t)
	eventually(t, "feed handled after restart", combine.CaughtUp)
	time.Sleep(300 * time.Millisecond) // a few more polls
	if n := len(queued()); n != 1 {
		t.Fatalf("queued items after restart = %d, want 1", n)
	}
	if n := len(mentions()); n != 1 {
		t.Fatalf("mentions after restart = %d, want 1", n)
	}

	// v2.0.0 matches only the broken hook: one failure notice in its
	// project channel and no item.
	combine.Append(map[string]any{"type": "release", "action": "ready", "tag": "v2.0.0"})
	failure := func() []harness.SharkfinMessage {
		var out []harness.SharkfinMessage
		for _, m := range env.Sharkfin.Messages() {
			if strings.Contains(m.Body, "Couldn't queue") {
				out = append(out, m)
			}
		}
		return out
	}
	eventually(t, "failure notice", func() bool { return len(failure()) > 0 })
	time.Sleep(300 * time.Millisecond)
	msgs := failure()
	if len(msgs) != 1 || !strings.Contains(msgs[0].Body, "⚠️ Couldn't queue the `demo` `v2.0.0` update: target instance `ins_missing` not found.") ||
		msgs[0].Channel == "infrastructure" || len(queued()) != 1 || len(mentions()) != 1 {
		t.Fatalf("failure notices = %+v", msgs)
	}

	auditCounts := func(id string) map[string]int {
		var audit struct {
			Events []struct {
				Type string `json:"type"`
			} `json:"events"`
		}
		if status, body, err := c.GetJSON("/v1/audit/_diag/by-workflow/"+id, &audit); err != nil || status != http.StatusOK {
			t.Fatalf("audit: status=%d body=%s err=%v", status, body, err)
		}
		counts := map[string]int{}
		for _, e := range audit.Events {
			counts[e.Type]++
		}
		return counts
	}
	if got := auditCounts(src); got["release_hook_queued"] != 1 || got["release_hook_failed"] != 0 {
		t.Fatalf("audit counts = %v", got)
	}
	if got := auditCounts(broken); got["release_hook_queued"] != 0 || got["release_hook_failed"] != 1 {
		t.Fatalf("broken audit counts = %v", got)
	}
}
