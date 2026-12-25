// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLI_MePreferences(t *testing.T) {
	last, answer := "", ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		last = strings.TrimSpace(r.Method + " " + r.URL.RequestURI() + " " + string(body))
		_, _ = io.WriteString(w, answer)
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tok, []byte("flk_x"), 0o600); err != nil {
		t.Fatal(err)
	}
	const unset, day = `{"preferences":{}}`, `{"preferences":{"badge_due_within":"86400s"}}`
	const tags = `{"preferences":{"notice_mentions":{"comments":true,"gate_cards":false}}}`
	for _, tc := range []struct{ args, answer, request, out string }{
		{"", unset, "GET /v1/me/preferences", "badge-due-within: off"},
		{"", day, "GET /v1/me/preferences", "badge-due-within: 24h0m0s"},
		{"--json", day, "GET /v1/me/preferences", `"badge_due_within": "86400s"`},
		{"--badge-due-within 24h", day, `PATCH /v1/me/preferences ` + day, "24h0m0s"},
		{"--badge-due-within 0s", `{"preferences":{"badge_due_within":"0s"}}`, `PATCH /v1/me/preferences {"preferences":{"badge_due_within":"0s"}}`, "badge-due-within: 0s"},
		{"", unset, "GET /v1/me/preferences", "notice-mentions: default"},
		{"--notice-mentions comments=on,gate-cards=off", tags, `PATCH /v1/me/preferences ` + tags, "notice-mentions: comments=on, gate_cards=off"},
		{"--badge-due-within 24h --notice-mentions status=off", unset, `PATCH /v1/me/preferences {"preferences":{"badge_due_within":"86400s","notice_mentions":{"status":false}}}`, "off"},
		{"--clear-notice-mentions", unset, `PATCH /v1/me/preferences {"clear_notice_mentions":true}`, "default"},
		{"--clear-badge-due-within", unset, `PATCH /v1/me/preferences {"clear_badge_due_within":true}`, "off"},
	} {
		answer = tc.answer
		out, _, err := runCLI(t, srv.URL, tok, append([]string{"me", "preferences"}, strings.Fields(tc.args)...)...)
		if err != nil || last != tc.request || !strings.Contains(out, tc.out) {
			t.Errorf("%q: request %q, output %q, err %v; want %q, %q", tc.args, last, out, err, tc.request, tc.out)
		}
	}
	last = ""
	for _, args := range []string{"--badge-due-within -1h", "--badge-due-within 1d", "--badge-due-within 1h --clear-badge-due-within",
		"--notice-mentions chatter=on", "--notice-mentions status=yes", "--notice-mentions status", "--notice-mentions status=on --clear-notice-mentions"} {
		if _, _, err := runCLI(t, srv.URL, tok, append([]string{"me", "preferences"}, strings.Fields(args)...)...); err == nil || last != "" {
			t.Errorf("%s: err = %v, request = %q", args, err, last)
		}
	}
}
