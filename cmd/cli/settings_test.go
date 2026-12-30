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
		_, _ = io.WriteString(w, `{"settings":{"auto_switch":"AUTO_SWITCH_MODE_DRY_RUN","wake_controller":true},"saved_revision":"7",`+state+`,"initialized":true,"updated_at":"2026-12-30T08:00:00Z"}`)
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
		{[]string{"set"}, false, nil, true},
		{[]string{"set", "--auto-switch", "maybe"}, false, nil, true},
	} {
		requests, pending = nil, c.pending
		out, errOut, err := runCLI(t, srv.URL, tok, append([]string{"settings", "runtime"}, c.args...)...)
		if (err != nil) != c.fails || !slices.Equal(requests, c.want) {
			t.Errorf("%v: requests %q, want %q (err %v)", c.args, requests, c.want, err)
		}
		if c.want != nil && (!strings.Contains(out, "dry-run") || c.pending != strings.Contains(out+errOut, "no usage source")) {
			t.Errorf("%v: output %q %q", c.args, out, errOut)
		}
		if note := strings.Contains(errOut, "pool_reset"); note != slices.Contains(c.args, "dry-run") {
			t.Errorf("%v: note about pool_reset: %v", c.args, note)
		}
	}
}
