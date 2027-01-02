// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestPreferences_BadgeDueWindow sets a due window through REST and the CLI
// and follows the action badge: over the window rule, a changed due_at, and an
// item that enters the window only because time passes.
func TestPreferences_BadgeDueWindow(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)
	base := env.Daemon.BaseURL()
	tok := env.Daemon.SignJWT("usr-kaz", "kaz", "Kaz", "user")
	kaz := harness.NewClient(base, tok)
	agent := harness.NewClient(base, env.Daemon.SignJWT("svc-req", "requester-agent", "Requester", "service"))

	type prefs struct {
		Preferences *struct {
			BadgeDueWithin *string `json:"badge_due_within"`
		} `json:"preferences"`
	}
	wantPrefs := func(c *harness.Client, want string) {
		t.Helper()
		var p prefs
		expect(t, c, http.StatusOK, "GET", "/v1/me/preferences", nil, &p)
		if p.Preferences == nil || (p.Preferences.BadgeDueWithin == nil) != (want == "") ||
			want != "" && *p.Preferences.BadgeDueWithin != want {
			t.Fatalf("preferences = %+v, want badge_due_within %q", p.Preferences, want)
		}
	}
	wantSummary := func(total, dueSoon int) { // dueSoon -1: not set
		t.Helper()
		var sum struct {
			Total   int  `json:"total_count"`
			DueSoon *int `json:"due_soon_count"`
		}
		expect(t, kaz, http.StatusOK, "GET", "/v1/me/action-summary", nil, &sum)
		if sum.Total != total || (sum.DueSoon == nil) != (dueSoon < 0) || sum.DueSoon != nil && *sum.DueSoon != dueSoon {
			t.Fatalf("summary = %+v (due soon %v), want %d, %d", sum, sum.DueSoon, total, dueSoon)
		}
	}

	var inst struct {
		ID string `json:"id"`
	}
	expect(t, agent, http.StatusCreated, "POST", "/v1/instances", map[string]any{
		"template_id": "tpl_builtin_human_action", "team_id": "t", "name": "asks",
	}, &inst)
	create := func(title string, fields map[string]any) string {
		t.Helper()
		var item struct {
			ID string `json:"id"`
		}
		expect(t, agent, http.StatusCreated, "POST", "/v1/instances/"+inst.ID+"/items", map[string]any{
			"title": title, "assigned_agent_id": "kaz", "fields": fields,
		}, &item)
		return item.ID
	}
	in := func(d time.Duration) string { return time.Now().Add(d).UTC().Format(time.RFC3339Nano) }
	create("no due time", nil)
	create("unreadable due time", map[string]any{"due_at": "soon"})
	create("overdue", map[string]any{"due_at": in(-time.Hour)})
	later := create("later", map[string]any{"due_at": in(6 * 24 * time.Hour)})

	wantPrefs(kaz, "")
	wantSummary(4, -1)
	ws, _, err := harness.DialWS(base, "/v1/notifications/subscribe?since=1000000", tok, nil)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer ws.Close()
	wantBadge(t, readFrame(t, ws), 4)

	// Refused requests change nothing.
	for _, body := range []map[string]any{
		{"preferences": map[string]any{"badge_due_within": "-1s"}},
		{"preferences": map[string]any{"badge_due_within": "1s"}, "clear_badge_due_within": true},
	} {
		expect(t, kaz, http.StatusUnprocessableEntity, "PATCH", "/v1/me/preferences", body, nil)
	}
	wantPrefs(kaz, "")

	expect(t, kaz, http.StatusOK, "PATCH", "/v1/me/preferences", map[string]any{"preferences": map[string]any{"badge_due_within": "86400s"}}, nil)
	wantBadge(t, readFrame(t, ws), 3)
	wantSummary(4, 3)
	wantPrefs(kaz, "86400s")
	wantPrefs(agent, "")
	if res := searchItems(t, kaz, "needs_my_action=true"); res.GetTotal() != 4 {
		t.Fatalf("the inbox lists %d items, want all 4", res.GetTotal())
	}

	// due_within narrows the list itself, and total counts each window under
	// the other filters, whatever the caller's own window is.
	for _, c := range []struct {
		query string
		total int32
	}{
		{"needs_my_action=true&due_within=24h", 3},
		{"needs_my_action=true&due_within=168h", 4},
		{"needs_my_action=true&due_within=0s", 3},
		{"needs_my_action=true&due_within=24h&q=later", 0},
		{"needs_my_action=true&due_within=168h&q=later", 1},
		{"needs_my_action=true&due_within=24h&q=due+time", 2},
	} {
		if res := searchItems(t, kaz, c.query+"&limit=1"); res.GetTotal() != c.total {
			t.Errorf("%s: total %d, want %d", c.query, res.GetTotal(), c.total)
		}
	}
	for _, it := range searchItems(t, kaz, "needs_my_action=true&due_within=24h").GetItems() {
		if it.GetId() == later {
			t.Error("due_within=24h lists an item due in 6 days")
		}
	}
	expect(t, kaz, http.StatusUnprocessableEntity, "GET", "/v1/items?due_within=24h", nil, nil)

	mcp := harness.NewMCPClient(base+"/mcp", tok)
	if err := mcp.Initialize(); err != nil {
		t.Fatalf("mcp initialize: %v", err)
	}
	if text, err := mcp.Call("get_my_preferences", map[string]any{}); err != nil || !strings.Contains(text, `"badge_due_within":"86400s"`) {
		t.Fatalf("get_my_preferences = %s, %v", text, err)
	}

	setDue := func(due string) {
		t.Helper()
		expect(t, agent, http.StatusOK, "PATCH", "/v1/items/"+later, map[string]any{"fields_patch": map[string]any{"due_at": due}}, nil)
	}
	setDue(in(time.Hour))
	wantBadge(t, readFrame(t, ws), 4)

	// Nothing but time moves the item into the window.
	enters := time.Now().Add(3 * time.Second)
	setDue(enters.Add(24 * time.Hour).UTC().Format(time.RFC3339Nano))
	wantBadge(t, readFrame(t, ws), 3)
	wantBadge(t, readFrame(t, ws), 4)
	if now := time.Now(); now.Before(enters) {
		t.Fatalf("badge counted the item %s early", enters.Sub(now))
	}
	wantSummary(4, 4)

	setDue(in(6 * 24 * time.Hour))
	wantBadge(t, readFrame(t, ws), 3)

	dir := t.TempDir()
	tokFile := filepath.Join(dir, "tok")
	if err := os.WriteFile(tokFile, []byte(tok), 0o600); err != nil {
		t.Fatal(err)
	}
	cli := func(want string, args ...string) {
		t.Helper()
		code, out, errOut := runFlowCLI(t, env.Daemon.Binary(), dir, filepath.Join(dir, "xdg"), nil,
			append([]string{"me", "preferences", "--url", base, "--token-file", tokFile}, args...)...)
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("flow me preferences %v: %d %q %q, want %q", args, code, out, errOut, want)
		}
	}
	cli("24h0m0s")
	if code, out, errOut := runFlowCLI(t, env.Daemon.Binary(), dir, filepath.Join(dir, "xdg"), nil,
		"items", "inbox", "--due-within", "24h", "--url", base, "--token-file", tokFile); code != 0 || !strings.Contains(out, "3 of 3 items") {
		t.Fatalf("flow items inbox --due-within: %d %q %q", code, out, errOut)
	}
	cli("off", "--clear-badge-due-within")
	wantBadge(t, readFrame(t, ws), 4)
	wantSummary(4, -1)
	cli("0s", "--badge-due-within", "0s")
	wantBadge(t, readFrame(t, ws), 3)
	wantPrefs(kaz, "0s")
}

// TestPreferences_UI stores how the web UI is set up, for one user in every
// client, and merges the changes.
func TestPreferences_UI(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)
	base := env.Daemon.BaseURL()
	kaz := harness.NewClient(base, env.Daemon.SignJWT("usr-kaz", "kaz", "Kaz", "user"))
	other := harness.NewClient(base, env.Daemon.SignJWT("usr-kaz", "kaz", "Kaz", "user"))
	ann := harness.NewClient(base, env.Daemon.SignJWT("usr-ann", "ann", "Ann", "user"))

	type ui struct {
		Hidden *bool             `json:"quick_view_discussion_hidden"`
		Views  map[string]string `json:"workspace_views"`
		Scopes map[string]string `json:"workspace_scopes"`
	}
	type body struct {
		Preferences ui `json:"preferences"`
	}
	patch := func(status int, preferences map[string]any) {
		t.Helper()
		expect(t, kaz, status, "PATCH", "/v1/me/preferences", map[string]any{"preferences": preferences}, nil)
	}
	type m = map[string]string
	patch(http.StatusOK, map[string]any{"quick_view_discussion_hidden": true, "workspace_views": m{"ins_1": "list", "ins_2": "kanban"}})
	patch(http.StatusOK, map[string]any{"workspace_views": m{"ins_2": ""}, "workspace_scopes": m{"ins_1": "all"}})
	patch(http.StatusUnprocessableEntity, map[string]any{"workspace_views": m{"ins_1": "kanban"}, "workspace_scopes": m{"ins_1": "none"}})

	var got, none body
	expect(t, other, http.StatusOK, "GET", "/v1/me/preferences", nil, &got)
	if p := got.Preferences; p.Hidden == nil || !*p.Hidden || !maps.Equal(p.Views, m{"ins_1": "list"}) || !maps.Equal(p.Scopes, m{"ins_1": "all"}) {
		t.Errorf("UI preferences = %+v", p)
	}
	expect(t, ann, http.StatusOK, "GET", "/v1/me/preferences", nil, &none)
	if p := none.Preferences; p.Hidden != nil || len(p.Views)+len(p.Scopes) > 0 {
		t.Errorf("another user's UI preferences = %+v, want none", p)
	}
}
