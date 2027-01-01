// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCLI_SettingsRuntime(t *testing.T) {
	var requests []string
	pending := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests = append(requests, strings.TrimSpace(r.Method+" "+r.URL.Path+" "+string(body)))
		state := `"applied_revision":"7"`
		if pending {
			state = `"applied_revision":"6","apply_error":"auto_switch: no usage source"`
		}
		_, _ = io.WriteString(w, `{"settings":{"auto_switch":"AUTO_SWITCH_MODE_DRY_RUN","wake_controller":true,"worker_timeout_seconds":5400},"saved_revision":"7",`+state+`,"initialized":true,"updated_at":"2026-12-30T08:00:00Z"}`)
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tok, []byte("flk_x"), 0o600); err != nil {
		t.Fatal(err)
	}
	const get = "GET /v1/settings/runtime"
	for _, c := range []struct {
		args    []string
		pending bool
		want    []string
		fails   bool
	}{
		{[]string{"get"}, false, []string{get}, false},
		{[]string{"get"}, true, []string{get}, false},
		{[]string{"set", "--wake-controller=false"}, false, []string{get, `PATCH /v1/settings/runtime {"expected_revision":"7","wake_controller":false}`}, false},
		{[]string{"set", "--auto-switch", "dry-run", "--expected-revision", "3"}, false, []string{`PATCH /v1/settings/runtime {"expected_revision":"3","auto_switch":"AUTO_SWITCH_MODE_DRY_RUN"}`}, false},
		{[]string{"set", "--auto-switch", "on", "--expected-revision", "3"}, true, []string{`PATCH /v1/settings/runtime {"expected_revision":"3","auto_switch":"AUTO_SWITCH_MODE_ON"}`}, true},
		{[]string{"set", "--nexus-vm-image=", "--nexus-worker-shares=", "--nexus-urls=", "--scoped-nexus-jobs-url=", "--nexus-webhook-subscriptions=", "--default-nexus-jobs-url=", "--nexus-network=", "--expected-revision", "3"}, false,
			[]string{`PATCH /v1/settings/runtime {"expected_revision":"3","nexus_vm_image":"","nexus_network":"","nexus_worker_shares":{},"nexus_urls":{},"default_nexus_jobs_url":"","scoped_nexus_jobs_urls":{},"nexus_webhook_subscriptions":{}}`}, false},
		{[]string{"set", "--nexus-worker-shares", "a, p/*", "--scoped-nexus-jobs-url", "https://b.example=prj_1,ins_2", "--nexus-webhook-subscriptions", "wh_1", "--expected-revision", "3"}, false,
			[]string{`PATCH /v1/settings/runtime {"expected_revision":"3","nexus_worker_shares":{"shares":["a","p/*"]},"scoped_nexus_jobs_urls":{"destinations":[{"url":"https://b.example","scopes":["prj_1","ins_2"]}]},"nexus_webhook_subscriptions":{"subscriptions":[{"subscription_id":"wh_1"}]}}`}, false},
		{[]string{"set", "--worker-timeout", "90m", "--expected-revision", "3"}, false, []string{`PATCH /v1/settings/runtime {"expected_revision":"3","worker_timeout_seconds":5400}`}, false},
		{[]string{"set", "--worker-timeout", "unlimited", "--expected-revision", "3"}, false, []string{`PATCH /v1/settings/runtime {"expected_revision":"3","worker_timeout_seconds":0}`}, false},
		{[]string{"set", "--worker-timeout", "0", "--expected-revision", "3"}, false, []string{`PATCH /v1/settings/runtime {"expected_revision":"3","worker_timeout_seconds":0}`}, false},
		{[]string{"set", "--worker-timeout=-1h"}, false, nil, true},
		{[]string{"set", "--scoped-nexus-jobs-url", "https://b.example"}, false, nil, true},
		{[]string{"set"}, false, nil, true},
		{[]string{"set", "--auto-switch", "maybe"}, false, nil, true},
	} {
		requests, pending = nil, c.pending
		out, errOut, err := runCLI(t, srv.URL, tok, append([]string{"settings", "runtime"}, c.args...)...)
		if (err != nil) != c.fails || !slices.Equal(requests, c.want) {
			t.Errorf("%v: requests %q, want %q (err %v)", c.args, requests, c.want, err)
		}
		if c.want != nil && (!strings.Contains(out, "dry-run") || !strings.Contains(out, "1 hour 30 minutes") || c.pending != strings.Contains(out+errOut, "no usage source")) {
			t.Errorf("%v: output %q %q", c.args, out, errOut)
		}
		if note := strings.Contains(errOut, "pool_reset"); note != slices.Contains(c.args, "dry-run") {
			t.Errorf("%v: note about pool_reset: %v", c.args, note)
		}
	}
}

func TestCLI_SettingsNexusOrigins(t *testing.T) {
	var requests []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests = append(requests, strings.TrimSpace(r.Method+" "+r.URL.Path+" "+string(body)))
		_, _ = io.WriteString(w, `{"revision":"4","origins":[{"url":"https://a.example","credential":"NEXUS_CREDENTIAL_JOBS_KEY","purpose":"NEXUS_PURPOSE_JOBS"}],`+
			`"blocked":[{"url":"https://b.example","purpose":"NEXUS_PURPOSE_WORKERS","missing_approvals":["NEXUS_CREDENTIAL_WORKER_KEY"],"blocked_references":2}],`+
			`"credentials_in_use":[{"purpose":"NEXUS_PURPOSE_JOBS","credentials":["NEXUS_CREDENTIAL_JOBS_KEY"]}],"updated_at":"2026-12-30T08:00:00Z","updated_by":"kim"}`)
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tok, []byte("flk_x"), 0o600); err != nil {
		t.Fatal(err)
	}
	const get = "GET /v1/settings/nexus-origins"
	const one = `[{"url":"https://c.example","credential":"NEXUS_CREDENTIAL_WORKER_KEY","purpose":"NEXUS_PURPOSE_WORKERS"}]`
	for _, c := range []struct {
		args []string
		want []string
	}{
		{[]string{"get"}, []string{get}},
		{[]string{"list"}, []string{get}},
		{[]string{"revoke", "https://c.example", "--purpose", "replays", "--credential", "none", "--expected-revision", "4"},
			[]string{`PATCH /v1/settings/nexus-origins {"expected_revision":"4","remove":[{"url":"https://c.example","credential":"NEXUS_CREDENTIAL_NONE","purpose":"NEXUS_PURPOSE_WEBHOOK_REPLAY"}]}`}},
		{[]string{"approve", "--purpose", "workers", "--credential", "worker-key"}, nil},
		{[]string{"approve", "https://c.example", "--purpose", "workers", "--credential", "worker-key"}, []string{get, `PATCH /v1/settings/nexus-origins {"expected_revision":"4","add":` + one + `}`}},
		{[]string{"revoke", "https://c.example", "--purpose", "workers", "--credential", "worker-key", "--expected-revision", "2"}, []string{`PATCH /v1/settings/nexus-origins {"expected_revision":"2","remove":` + one + `}`}},
		{[]string{"approve", "https://c.example", "--purpose", "workers"}, nil},
		{[]string{"approve", "https://c.example", "--credential", "none"}, nil},
	} {
		requests = nil
		out, _, err := runCLI(t, srv.URL, tok, append([]string{"settings", "nexus-origins"}, c.args...)...)
		if (err != nil) != (c.want == nil) || !slices.Equal(requests, c.want) {
			t.Errorf("%v: requests %q, want %q (err %v)", c.args, requests, c.want, err)
		}
		if c.want == nil {
			continue
		}
		for _, want := range []string{"approved", "blocked, not approved (2 references)", "Flow sends for jobs: jobs-key", "Revision 4, changed 2026-12-30T08:00:00Z by kim"} {
			if !strings.Contains(out, want) {
				t.Errorf("%v: output %q lacks %q", c.args, out, want)
			}
		}
	}
}
