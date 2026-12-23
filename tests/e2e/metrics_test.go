// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

var metricsLine = regexp.MustCompile(`(?m)^Flow metrics listening on (\S+)$`)

// TestMetricsAndDegradedHealth follows a worker that crashes while Sharkfin
// refuses messages through /metrics, and then takes Nexus and Sharkfin down:
// Flow reports 218 with both checks failing, and keeps serving.
func TestMetricsAndDegradedHealth(t *testing.T) {
	nexus := &vmNexus{vms: map[string]string{}}
	srv := httptest.NewServer(nexus)
	t.Cleanup(srv.Close)
	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+srv.URL, "FLOW_METRICS_LISTEN=127.0.0.1:0"),
		harness.WithEnvExtraArgs("--worker-liveness-interval", "100ms", "--worker-spawn-grace", "0s",
			"--health-check-interval", "100ms", "--stale-sweep-interval", "100ms", "--github-events-interval", "0"))
	t.Cleanup(func() { env.Cleanup(t) })
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))

	m := metricsLine.FindSubmatch(env.Daemon.Stdout())
	if m == nil {
		t.Fatalf("no metrics listener in stdout: %s", env.Daemon.Stdout())
	}
	scrape := func() string {
		t.Helper()
		resp, err := http.Get("http://" + string(m[1]) + "/metrics")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("scrape: %d %v %s", resp.StatusCode, err, body)
		}
		return "\n" + string(body)
	}
	has := func(lines ...string) func() bool {
		return func() bool {
			body := scrape()
			for _, l := range lines {
				if !strings.Contains(body, "\n"+l+"\n") {
					return false
				}
			}
			return true
		}
	}
	if resp, err := http.Get(env.Daemon.BaseURL() + "/metrics"); err != nil {
		t.Fatal(err)
	} else if resp.Body.Close(); resp.StatusCode == http.StatusOK {
		t.Error("the API listener serves /metrics")
	}

	type report struct {
		Status string `json:"status"`
		Checks []struct {
			Name, Severity, Message string
			AgeSeconds              *int `json:"age_seconds"`
		} `json:"checks"`
	}
	health := func() (int, map[string]string, string) {
		t.Helper()
		status, body, err := harness.NewClientNoAuth(env.Daemon.BaseURL()).GetJSON("/v1/health", nil)
		if err != nil {
			t.Fatal(err)
		}
		var rep report
		if err := json.Unmarshal(body, &rep); err != nil {
			t.Fatalf("health body %s: %v", body, err)
		}
		checks := map[string]string{}
		for _, chk := range rep.Checks {
			checks[chk.Name] = chk.Severity
			if chk.AgeSeconds == nil && !strings.HasPrefix(chk.Name, "loop:") {
				checks[chk.Name] = "pending"
			}
		}
		return status, checks, string(body)
	}
	eventually(t, "healthy", func() bool {
		status, checks, _ := health()
		return status == http.StatusOK && checks["db"] == "ok" && checks["sharkfin"] == "ok" && checks["nexus"] == "ok" &&
			checks["loop:schedules"] == "ok" && checks["loop:stale-sweep"] == "ok" && checks["loop:github-events"] == "ok"
	})

	var inst, item struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "key": "app", "name": "Secret name",
		"integration_configs": []map[string]any{
			{"adapter_type": "runtime", "config": map[string]any{"keep_resources_in_scope": false, "master_drive": "repo-state", "secrets_drive": "repo-secrets", "notify_channel": "ops"}},
		},
	}, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: status=%d body=%s err=%v", status, body, err)
	}
	if status, body, err := c.PostJSON("/v1/instances/"+inst.ID+"/items", map[string]any{"title": "Secret title"}, &item); err != nil || status != http.StatusCreated {
		t.Fatalf("create item: status=%d body=%s err=%v", status, body, err)
	}
	if !has("flow_up 1", "flow_database_up 1", `flow_items{instance="app",step="triage"} 1`, `flow_items{instance="app",step="in_progress"} 0`,
		`flow_workers_running{instance="app"} 0`, `flow_worker_exits_total{instance="app",reason="exit_255"} 0`)() {
		t.Fatalf("metrics before the worker: %s", scrape())
	}
	moveItem(t, c, item.ID, "trn_df_start")
	eventually(t, "a running worker", has(`flow_items{instance="app",step="triage"} 0`, `flow_items{instance="app",step="in_progress"} 1`,
		`flow_workers_running{instance="app"} 1`))

	env.Sharkfin.SetFault(func(string) harness.NoticeFault { return harness.NoticeRefused })
	nexus.with(func() {
		for name := range nexus.vms {
			nexus.vms[name] = "stopped"
		}
		nexus.exitCode = 255
	})
	eventually(t, "a counted crash", has(`flow_worker_exits_total{instance="app",reason="exit_255"} 1`, `flow_workers_running{instance="app"} 0`))
	failed := regexp.MustCompile(`\nflow_notifications_failed_total\{adapter="sharkfin"\} [1-9]`)
	eventually(t, "a counted failed notice", func() bool { return failed.MatchString(scrape()) })
	ticked := regexp.MustCompile(`\nflow_loop_last_tick_timestamp_seconds\{loop="stale-sweep"\} [1-9]`)
	eventually(t, "a stale sweep", func() bool { return ticked.MatchString(scrape()) })
	body := scrape()
	if strings.Contains(body, "Secret") || strings.Contains(body, `loop="github-events"`) {
		t.Errorf("metrics = %s", body)
	}

	srv.Close()
	env.StopSharkfin()
	eventually(t, "degraded health", func() bool {
		status, checks, _ := health()
		return status == 218 && checks["db"] == "ok" && checks["sharkfin"] == "warning" && checks["nexus"] == "warning"
	})
	if _, _, raw := health(); strings.Contains(raw, "127.0.0.1") || strings.Contains(raw, "http") {
		t.Errorf("the health report names an address: %s", raw)
	}
	if status, _, err := c.GetJSON("/v1/items/"+item.ID, nil); err != nil || status != http.StatusOK {
		t.Errorf("Flow does not serve while degraded: %d %v", status, err)
	}
}
