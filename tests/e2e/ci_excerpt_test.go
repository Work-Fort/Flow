// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestCIExcerpt_FailedCheckLogsInNotice covers the ❌ CI message carrying the
// log excerpts of failed checks from Combine, and going out without them when
// Combine's upstream token lacks a permission.
func TestCIExcerpt_FailedCheckLogsInNotice(t *testing.T) {
	combine := &harness.FakeCombine{Repo: "demo"}
	// The first sync is silent; an event before it shows when it is done.
	combine.Append(map[string]any{"type": "release", "action": "ready", "tag": "v0.1.0", "backfill": true})
	combine.SetCIChecks("aaa1111", []map[string]any{
		{"name": "build", "state": "failure", "job_id": 101, "html_url": "https://github.com/acme/demo/actions/runs/1/job/101"},
		{"name": "lint", "state": "failure", "job_id": 102},
		{"name": "unit", "state": "success", "job_id": 103},
	})
	combine.SetJobLog("101", http.StatusOK, map[string]any{
		"repo": "demo", "log": "the whole log", "excerpt": []string{"--- FAIL: TestX", "    x_test.go:9: boom @all"}, "truncated": false,
	})
	combine.SetJobLog("102", http.StatusFailedDependency, map[string]any{"error": "the upstream token cannot read Actions"})
	combine.SetCIChecks("bbb2222", []map[string]any{{"name": "build", "state": "failure", "job_id": 201}})
	combine.SetJobLog("201", http.StatusFailedDependency, map[string]any{"error": "the upstream token cannot read Actions"})
	combineURL, stopCombine := combine.Start()
	t.Cleanup(stopCombine)
	github := httptest.NewServer(http.NotFoundHandler()) // GitHub's own check list cannot be read
	t.Cleanup(github.Close)

	env := harness.NewEnv(t, harness.WithEnvExtraArgs(
		"--combine-url", combineURL, "--github-api-url", github.URL, "--github-events-interval", "50ms"))
	t.Cleanup(func() { env.Cleanup(t) })
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))
	if status, body, err := c.PostJSON("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": "ci-excerpt",
		"integration_configs": []map[string]any{
			{"adapter_type": "combine", "config": map[string]any{"repo": "demo"}},
			{"adapter_type": "github", "config": map[string]any{"repo": "acme/demo", "default_base": "master", "events": true}},
		},
	}, nil); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: status=%d body=%s err=%v", status, body, err)
	}
	eventually(t, "first sync", combine.CaughtUp)

	for _, sha := range []string{"aaa1111", "bbb2222"} {
		combine.Append(map[string]any{"type": "ci", "action": "completed", "result": "failure", "commit_sha": sha, "branch": "master", "run_attempt": 1})
	}
	eventually(t, "CI notices", func() bool { return len(env.Sharkfin.Messages()) == 2 })

	msgs := env.Sharkfin.Messages()
	want := "`build` ([log](https://github.com/acme/demo/actions/runs/1/job/101)):\n```text\n--- FAIL: TestX\n    x_test.go:9: boom @all\n```"
	if m := msgs[0].Body; !strings.Contains(m, "❌ CI did not pass for [acme/demo@aaa1111]") || !strings.Contains(m, want) ||
		strings.Contains(m, "the whole log") || strings.Contains(m, "`lint`:") || strings.Contains(m, "`lint` ([log]") {
		t.Fatalf("first notice = %q, want build's excerpt only", m)
	}
	if m := msgs[1].Body; !strings.Contains(m, "❌ CI did not pass for [acme/demo@bbb2222]") || strings.Contains(m, "```") {
		t.Fatalf("second notice = %q, want it without excerpts", m)
	}
}
