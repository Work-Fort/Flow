// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

type runtimeSettingsBody struct {
	Settings struct {
		AutoSwitch     string `json:"auto_switch"`
		WakeController bool   `json:"wake_controller"`
		Advertise      bool   `json:"advertise_notification_path"`
	} `json:"settings"`
	Saved     string `json:"saved_revision"`
	Applied   string `json:"applied_revision"`
	Error     string `json:"apply_error"`
	UpdatedBy string `json:"updated_by"`
}

// The flags seed the runtime settings once. From then on they change over the API,
// without a restart, and a restart with other flags keeps them.
func TestRuntimeSettings_SeedChangeRestart(t *testing.T) {
	env := harness.NewEnv(t, harness.WithEnvPolicyFile(writePolicy(t, `{"flow": [
		{"project": "*", "principals": ["settings-admin"], "capabilities": ["settings:read", "settings:write"]},
		{"project": "*", "principals": ["settings-reader"], "capabilities": ["settings:read"]},
		{"project": "*", "principals": ["policy-admin"], "capabilities": ["policy:operate"]},
		{"project": "*", "principals": ["root"], "capabilities": ["policy:super_admin"]}]}`)),
		harness.WithEnvExtraArgs("--advertise-notification-path", "--wake-controller=false"))
	t.Cleanup(func() { env.Cleanup(t) })
	const path = "/v1/settings/runtime"
	client := func(name string) *harness.Client {
		return harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT(name, name, name, "user"))
	}
	admin := client("settings-admin")
	get := func() (out runtimeSettingsBody) {
		t.Helper()
		if code, body, err := client("settings-reader").GetJSON(path, &out); err != nil || code != http.StatusOK {
			t.Fatalf("get: %d %s %v", code, body, err)
		}
		return out
	}
	patch := func(c *harness.Client, body map[string]any, want int) (out runtimeSettingsBody) {
		t.Helper()
		if code, raw, err := c.PatchJSON(path, body, &out); code != want {
			t.Fatalf("patch %v: %d %s %v, want %d", body, code, raw, err, want)
		}
		return out
	}
	advertised := func() bool {
		t.Helper()
		_, body, err := harness.NewClientNoAuth(env.Daemon.BaseURL()).GetJSON("/ui/health", nil)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Contains(string(body), `"notification_path"`)
	}

	if s := get(); s.Saved != "1" || s.Applied != "1" || s.Settings.AutoSwitch != "AUTO_SWITCH_MODE_OFF" || s.Settings.WakeController || !s.Settings.Advertise || !advertised() {
		t.Fatalf("seed = %+v", s)
	}
	off := map[string]any{"expected_revision": "1", "advertise_notification_path": false}
	patch(client("settings-reader"), off, http.StatusForbidden)
	for _, name := range []string{"policy-admin", "root"} {
		if code, body, err := client(name).GetJSON(path, nil); err != nil || code != http.StatusOK {
			t.Errorf("%s reads the settings: %d %s %v", name, code, body, err)
		}
	}
	if s := patch(admin, off, http.StatusOK); s.Saved != "2" || s.Applied != "2" || s.UpdatedBy != "settings-admin" || advertised() {
		t.Fatalf("switched off: %+v", s)
	}
	patch(admin, off, http.StatusConflict)
	patch(admin, map[string]any{"advertise_notification_path": true}, http.StatusConflict)

	// Everything is off now, which is not the same as never seeded.
	env.Daemon.Restart(t, "--advertise-notification-path", "--auto-switch=on")
	if s := get(); s.Saved != "2" || s.Applied != "2" || s.Settings.Advertise || s.Settings.AutoSwitch != "AUTO_SWITCH_MODE_OFF" || advertised() {
		t.Fatalf("after a restart: %+v", s)
	}

	// No Allot is configured here: saved, not in effect, and Flow goes on.
	if s := patch(admin, map[string]any{"expected_revision": "2", "auto_switch": "AUTO_SWITCH_MODE_ON"}, http.StatusOK); s.Saved != "3" || s.Applied != "2" || !strings.Contains(s.Error, "auto_switch") {
		t.Fatalf("without Allot: %+v", s)
	}
	if s := patch(admin, map[string]any{"expected_revision": "3", "auto_switch": "AUTO_SWITCH_MODE_OFF"}, http.StatusOK); s.Applied != "4" || s.Error != "" {
		t.Fatalf("off again: %+v", s)
	}
}

// policy:operate alone is enough for the runtime settings, which no rule names,
// but not for deciding who is a super admin.
func TestRuntimeSettings_PolicyOperate(t *testing.T) {
	env := harness.NewEnv(t, harness.WithEnvPolicyFile(writePolicy(t, `{"flow": [
		{"id": "r-ops", "project": "*", "principals": ["ops"], "capabilities": ["policy:operate"]},
		{"id": "r-root", "project": "*", "principals": ["root"], "capabilities": ["policy:super_admin"]}]}`)))
	t.Cleanup(func() { env.Cleanup(t) })
	ops := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("ops", "ops", "ops", "user"))
	const path = "/v1/settings/runtime"

	var s struct {
		Saved    string `json:"saved_revision"`
		Settings struct {
			WorkerTimeout *uint32 `json:"worker_timeout_seconds"`
		} `json:"settings"`
	}
	if code, body, err := ops.GetJSON(path, &s); err != nil || code != http.StatusOK {
		t.Fatalf("get: %d %s %v", code, body, err)
	}
	if code, body, err := ops.PatchJSON(path, map[string]any{"expected_revision": s.Saved, "worker_timeout_seconds": 0}, &s); err != nil || code != http.StatusOK {
		t.Fatalf("patch: %d %s %v", code, body, err)
	}
	if s.Settings.WorkerTimeout == nil || *s.Settings.WorkerTimeout != 0 {
		t.Errorf("after the change: %+v", s)
	}

	superRule := map[string]any{"project": "*", "principals": []string{"ops"}, "capabilities": []string{"policy:super_admin"}}
	if code, body, _ := ops.PostJSON("/v1/policy/rules", superRule, nil); code != http.StatusForbidden {
		t.Errorf("grant super admin: %d %s", code, body)
	}
	if code, body, _ := ops.DeleteJSON("/v1/policy/rules/r-root"); code != http.StatusForbidden {
		t.Errorf("revoke super admin: %d %s", code, body)
	}
}
