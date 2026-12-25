// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestPreferences_NoticeMentions has a person choose which notices tag them,
// over the CLI and REST, and follows the notices of comments and hand-ins. The
// assigned agent is woken whatever they choose.
func TestPreferences_NoticeMentions(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)
	env.Hive.SetPrincipals(
		harness.HivePrincipal{Kind: "user", Principal: "usr-kaz", Username: "kaz"},
		harness.HivePrincipal{Kind: "agent", Principal: "app-dev", Username: "app-dev"},
	)
	base := env.Daemon.BaseURL()
	tok := env.Daemon.SignJWT("usr-kaz", "kaz", "Kaz", "user")
	kaz := harness.NewClient(base, tok)
	lead := harness.NewClient(base, env.Daemon.SignJWT("svc-lead", "app-lead", "Lead", "service"))

	var inst, item struct {
		ID string `json:"id"`
	}
	expect(t, lead, http.StatusCreated, "POST", "/v1/instances", map[string]any{
		"template_id": "tpl_builtin_human_action", "team_id": "t", "name": "asks",
	}, &inst)
	expect(t, lead, http.StatusCreated, "POST", "/v1/instances/"+inst.ID+"/items", map[string]any{
		"title": "Pick a name", "assigned_agent_id": "app-dev",
		"fields": map[string]any{"requester": "kaz", "sharkfin_channel": "app", "notify_channel": "app"},
	}, &item)

	comment := func(body, kind string, want ...string) {
		t.Helper()
		before := len(env.Sharkfin.Messages())
		expect(t, lead, http.StatusCreated, "POST", "/v1/items/"+item.ID+"/comments", map[string]any{"body": body, "kind": kind}, nil)
		msgs := env.Sharkfin.Messages()
		if len(msgs) != before+1 || !slices.Equal(msgs[before].Mentions, want) {
			t.Fatalf("notice of %q = %+v, want mentions %v", body, msgs[before:], want)
		}
	}
	tokFile := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tokFile, []byte(tok), 0o600); err != nil {
		t.Fatal(err)
	}
	cli := func(want string, args ...string) {
		t.Helper()
		dir := t.TempDir()
		code, out, errOut := runFlowCLI(t, env.Daemon.Binary(), dir, filepath.Join(dir, "xdg"), nil,
			append([]string{"me", "preferences", "--url", base, "--token-file", tokFile}, args...)...)
		if code != 0 || !strings.Contains(out, "notice-mentions: "+want) {
			t.Fatalf("flow me preferences %v: %d %q %q, want %q", args, code, out, errOut, want)
		}
	}

	cli("default")
	comment("Which one?", "comment", "app-dev")
	comment("Looks good", "review", "app-dev")
	comment("@kaz please decide", "comment", "app-dev", "kaz")

	cli("comments=on, status=on", "--notice-mentions", "comments=on,status=on")
	comment("Which one?", "comment", "app-dev", "kaz")
	comment("Looks good", "review", "app-dev")

	expect(t, kaz, http.StatusOK, "PATCH", "/v1/me/preferences", map[string]any{
		"preferences": map[string]any{"notice_mentions": map[string]any{"comments": false, "reviews": true}},
	}, nil)
	cli("comments=off, reviews=on, status=on")
	comment("Which one?", "comment", "app-dev")
	comment("Looks good", "review", "app-dev", "kaz")
	comment("@kaz please decide", "comment", "app-dev", "kaz")

	// The outcome is a status notice.
	before := len(env.Sharkfin.Messages())
	moveItem(t, lead, item.ID, "complete")
	eventually(t, "outcome notice", func() bool { return len(env.Sharkfin.Messages()) > before })
	if m := env.Sharkfin.Messages()[before]; !slices.Contains(m.Mentions, "kaz") {
		t.Fatalf("outcome notice = %+v, want it to tag kaz", m)
	}

	cli("default", "--clear-notice-mentions")
	comment("Looks good", "review", "app-dev")
}
