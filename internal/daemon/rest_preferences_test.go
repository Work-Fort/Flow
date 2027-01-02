// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
)

func sameJSON(got []byte, want string) bool {
	var g, w any
	return json.Unmarshal(got, &g) == nil && json.Unmarshal([]byte(want), &w) == nil && reflect.DeepEqual(g, w)
}

func TestMyPreferences(t *testing.T) {
	e := newActionEnv(t, nil)
	const path = "/v1/me/preferences"
	const unset, day = `{"preferences":{}}`, `{"preferences":{"badge_due_within":"86400s"}}`
	const tags = `{"preferences":{"notice_mentions":{"comments":false,"reviews":true,"status":false,"gate_cards":true}}}`
	const ui = `{"preferences":{"quick_view_discussion_hidden":false,"workspace_views":{"ins_2":"list"},"workspace_scopes":{"ins_1":"all","ins_2":"active"}}}`
	// They fit only in an empty map.
	entries := map[string]string{}
	for i := range domain.MaxWorkspacePreferences {
		entries[fmt.Sprint("ins_x", i)] = "list"
	}
	raw, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	tooMany := string(raw)
	upper := flowauth.Identity{Subject: "sub-ann", Username: "Ann", AuthMethod: "key"}
	for _, c := range []struct {
		who          *flowauth.Identity
		method, body string
		status       int
		want         string
	}{
		{nil, "GET", "", 403, ""},
		{nil, "PATCH", day, 403, ""},
		{&annIdentity, "GET", "", 200, unset},
		{&annIdentity, "PATCH", day, 200, day},
		{&annIdentity, "PATCH", `{}`, 200, day},
		{&annIdentity, "PATCH", `{"preferences":{}}`, 200, day},
		{&annIdentity, "PATCH", `{"preferences":{"badge_due_within":"1s"},"clear_badge_due_within":true}`, 422, ""},
		{&annIdentity, "PATCH", `{"preferences":{"badge_due_within":"-1s"}}`, 422, ""},
		{&annIdentity, "PATCH", `{"preferences":{"badge_due_within":"315576000000s"}}`, 422, ""},
		{&annIdentity, "PATCH", `{"preferences":{"badge_due_within":"24h"}}`, 400, ""},
		{&annIdentity, "PATCH", `nope`, 400, ""},
		{&upper, "GET", "", 200, day},
		{&leadIdentity, "GET", "", 200, unset},
		{&annIdentity, "PATCH", `{"preferences":{"badge_due_within":"0s"}}`, 200, `{"preferences":{"badge_due_within":"0s"}}`},
		{&annIdentity, "PATCH", `{"clear_badge_due_within":true}`, 200, unset},
		{&annIdentity, "GET", "", 200, unset},
		// Each kind of notice is on, off or not set, and keeps its value.
		{&annIdentity, "PATCH", `{"preferences":{"notice_mentions":{"comments":true,"status":false}}}`, 200, `{"preferences":{"notice_mentions":{"comments":true,"status":false}}}`},
		{&annIdentity, "PATCH", `{"preferences":{"notice_mentions":{"comments":false,"reviews":true,"gate_cards":true}}}`, 200, tags},
		{&upper, "PATCH", `{"preferences":{"notice_mentions":{}}}`, 200, tags},
		{&annIdentity, "PATCH", `{"preferences":{"badge_due_within":"5s","notice_mentions":{"status":true}},"clear_notice_mentions":true}`, 422, ""},
		{&annIdentity, "PATCH", `{"preferences":{"badge_due_within":"-1s","notice_mentions":{"status":true}}}`, 422, ""},
		{&annIdentity, "PATCH", `{"preferences":{"notice_mentions":{"comments":"on"}}}`, 400, ""},
		{&annIdentity, "GET", "", 200, tags},
		{&leadIdentity, "GET", "", 200, unset},
		{&annIdentity, "PATCH", `{"preferences":{"badge_due_within":"86400s"},"clear_notice_mentions":true}`, 200, day},
		{&annIdentity, "PATCH", `{"clear_badge_due_within":true}`, 200, unset},
		// How the web UI is set up. The maps are merged by key.
		{&annIdentity, "PATCH", `{"preferences":{"quick_view_discussion_hidden":true}}`, 200, `{"preferences":{"quick_view_discussion_hidden":true}}`},
		{&annIdentity, "PATCH", `{"preferences":{"quick_view_discussion_hidden":false}}`, 200, `{"preferences":{"quick_view_discussion_hidden":false}}`},
		{&annIdentity, "PATCH", `{"preferences":{"workspace_views":{"ins_1":"list","ins_2":"kanban"},"workspace_scopes":{"ins_1":"all"}}}`, 200,
			`{"preferences":{"quick_view_discussion_hidden":false,"workspace_views":{"ins_1":"list","ins_2":"kanban"},"workspace_scopes":{"ins_1":"all"}}}`},
		{&upper, "PATCH", `{"preferences":{"workspace_views":{"ins_1":"","ins_2":"list"},"workspace_scopes":{"ins_2":"active"}}}`, 200, ui},
		// A refused change stores nothing, also not its valid parts.
		{&annIdentity, "PATCH", `{"preferences":{"workspace_views":{"ins_3":"list"},"workspace_scopes":{"ins_3":"some"}}}`, 422, ""},
		{&annIdentity, "PATCH", `{"preferences":{"workspace_views":{"":"list"}}}`, 422, ""},
		{&annIdentity, "PATCH", `{"preferences":{"workspace_views":{"` + strings.Repeat("k", 129) + `":"list"}}}`, 422, ""},
		{&annIdentity, "PATCH", `{"preferences":{"workspace_views":{"ins_3":"` + strings.Repeat("v", 65) + `"}}}`, 422, ""},
		{&annIdentity, "PATCH", `{"preferences":{"workspace_views":{"ins_3":"a\u0000"}}}`, 422, ""},
		{&annIdentity, "PATCH", `{"preferences":{"quick_view_discussion_hidden":true,"workspace_views":` + tooMany + `}}`, 422, ""},
		{&annIdentity, "PATCH", `{"preferences":{"badge_due_within":"-1s","workspace_views":{"ins_3":"list"}}}`, 422, ""},
		{&annIdentity, "PATCH", `{"preferences":{"workspace_views":{"ins_3":1}}}`, 400, ""},
		{&annIdentity, "GET", "", 200, ui},
		{&leadIdentity, "GET", "", 200, unset},
	} {
		status, body := e.do(c.who, c.method, path, c.body)
		if status != c.status || c.want != "" && !sameJSON(body, c.want) {
			t.Errorf("%s %s = %d %s, want %d %s", c.method, c.body, status, body, c.status, c.want)
		}
	}
}

// Ann's inbox is wi_ha_mine, wi_rev and wi_rev_both; the last two have no
// due_at.
func TestActionSummary_DueSoon(t *testing.T) {
	e := newActionEnv(t, nil)
	ctx := context.Background()
	at := func(d time.Duration) string {
		return fmt.Sprintf(`{"due_at":%q}`, time.Now().Add(d).Format(time.RFC3339Nano))
	}
	window := func(d time.Duration) *time.Duration { return &d }
	for _, c := range []struct {
		name   string
		window *time.Duration
		fields string
		want   string
	}{
		{"no window", nil, at(time.Hour), ""},
		{"outside", window(24 * time.Hour), at(25 * time.Hour), `,"due_soon_count":2`},
		{"inside", window(24 * time.Hour), at(23 * time.Hour), `,"due_soon_count":3`},
		{"overdue", window(24 * time.Hour), at(-72 * time.Hour), `,"due_soon_count":3`},
		{"zero window, not due", window(0), at(time.Hour), `,"due_soon_count":2`},
		{"zero window, overdue", window(0), at(-time.Second), `,"due_soon_count":3`},
		{"unreadable due_at", window(time.Hour), `{"due_at":"someday"}`, `,"due_soon_count":3`},
		{"longest window", window(1<<63 - 2), at(24 * time.Hour), `,"due_soon_count":3`},
	} {
		if err := e.store.SetBadgeDueWithin(ctx, "ann", c.window); err != nil {
			t.Fatal(err)
		}
		if _, err := e.store.PatchWorkItem(ctx, "wi_ha_mine", &domain.WorkItemPatch{Fields: json.RawMessage(c.fields)}); err != nil {
			t.Fatal(err)
		}
		status, body := e.do(&annIdentity, http.MethodGet, "/v1/me/action-summary", "")
		if want := `{"assigned_count":2,"approval_count":2,"total_count":3` + c.want + `,"ceremony_count":0}`; status != http.StatusOK || !sameJSON(body, want) {
			t.Errorf("%s: %d %s, want %s", c.name, status, body, want)
		}
		if _, total := e.search(annIdentity, "needs_my_action=true"); total != 3 {
			t.Errorf("%s: the list has %d items, want all 3", c.name, total)
		}
	}
	// A caller with a window and no items still gets the count.
	nobody := flowauth.Identity{Subject: "nobody", Username: "nobody", AuthMethod: "oidc"}
	if err := e.store.SetBadgeDueWithin(ctx, "nobody", window(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if status, body := e.do(&nobody, http.MethodGet, "/v1/me/action-summary", ""); status != http.StatusOK ||
		!sameJSON(body, `{"assigned_count":0,"approval_count":0,"total_count":0,"due_soon_count":0,"ceremony_count":0}`) {
		t.Errorf("empty summary = %d %s", status, body)
	}
}

// due_within keeps overdue items and items without a due time, and its total
// follows the other filters. Ann's wi_rev and wi_rev_both have no due_at.
func TestSearchWorkItems_DueWithin(t *testing.T) {
	e := newActionEnv(t, nil)
	now := time.Now()
	for _, w := range []struct{ id, title, due string }{
		{"wi_due_over", "Alpha overdue", now.Add(-48 * time.Hour).Format(time.RFC3339)},
		{"wi_due_soon", "Alpha soon", now.Add(20 * time.Hour).Format(time.RFC3339)},
		// Later than wi_due_soon, though its text sorts before.
		{"wi_due_zone", "Beta other zone", now.Add(22 * time.Hour).In(time.FixedZone("", -12*3600)).Format(time.RFC3339)},
		{"wi_due_later", "Alpha later", now.Add(5 * 24 * time.Hour).Format(time.RFC3339)},
		{"wi_due_bad", "Alpha unreadable", "0 someday"},
	} {
		if err := e.store.CreateWorkItem(context.Background(), &domain.WorkItem{
			ID: w.id, InstanceID: "ins_ha", Title: w.title, CurrentStepID: "stp_ha_open", AssignedAgentID: "ann",
			Priority: domain.PriorityLow, Fields: json.RawMessage(fmt.Sprintf(`{"due_at":%q}`, w.due)),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.store.PatchWorkItem(context.Background(), "wi_ha_mine", &domain.WorkItemPatch{Fields: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	undated := []string{"wi_due_bad", "wi_ha_mine", "wi_rev", "wi_rev_both"}
	for _, c := range []struct {
		query string
		want  []string
	}{
		{"", append([]string{"wi_due_later", "wi_due_over", "wi_due_soon", "wi_due_zone"}, undated...)},
		{"&due_within=168h", append([]string{"wi_due_later", "wi_due_over", "wi_due_soon", "wi_due_zone"}, undated...)},
		{"&due_within=86400s", append([]string{"wi_due_over", "wi_due_soon", "wi_due_zone"}, undated...)},
		{"&due_within=21h", append([]string{"wi_due_over", "wi_due_soon"}, undated...)},
		{"&due_within=0s", append([]string{"wi_due_over"}, undated...)},
		{"&due_within=24h&q=alpha", []string{"wi_due_bad", "wi_due_over", "wi_due_soon"}},
		{"&due_within=168h&q=alpha", []string{"wi_due_bad", "wi_due_later", "wi_due_over", "wi_due_soon"}},
		{"&due_within=24h&priority=low", []string{"wi_due_bad", "wi_due_over", "wi_due_soon", "wi_due_zone"}},
		{"&due_within=24h&action_kind=approval", []string{"wi_rev", "wi_rev_both"}},
	} {
		items, total := e.search(annIdentity, "needs_my_action=true&limit=50"+c.query)
		want := slices.Sorted(slices.Values(c.want))
		if got := sortedIDs(items); !slices.Equal(got, want) || total != len(want) {
			t.Errorf("%q: %v (total %d), want %v", c.query, got, total, want)
		}
	}
	// The total counts the window, not the page.
	if items, total := e.search(annIdentity, "action_kind=assigned&due_within=24h&limit=1"); len(items) != 1 || total != 6 {
		t.Errorf("one row of the window: %d rows, total %d, want 1 of 6", len(items), total)
	}
	items, _ := e.search(annIdentity, "needs_my_action=true&priority=low&sort=due_asc&limit=50")
	if got, want := entryIDs(items), []string{"wi_due_over", "wi_due_soon", "wi_due_zone", "wi_due_later", "wi_due_bad"}; !slices.Equal(got, want) {
		t.Errorf("due_asc = %v, want %v", got, want)
	}
	for _, q := range []string{"due_within=24h", "needs_my_action=true&due_within=-1h", "needs_my_action=true&due_within=3d"} {
		if status, body := e.do(&annIdentity, http.MethodGet, "/v1/items?"+q, ""); status != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %s, want 422", q, status, body)
		}
	}
}

// The badge follows the due window, the items' due times and the clock.
func TestNotificationStreamDueWindow(t *testing.T) {
	e := newNotifyEnv(t)
	ctx := context.Background()
	due := func(value string) {
		t.Helper()
		if _, err := e.ns.PatchWorkItem(ctx, "wi_ha_mine", &domain.WorkItemPatch{
			FieldsPatch: map[string]json.RawMessage{"due_at": json.RawMessage(value)},
		}); err != nil {
			t.Fatal(err)
		}
	}
	in := func(d time.Duration) string { return time.Now().Add(d).Format(`"` + time.RFC3339Nano + `"`) }
	within := func(who string, d *time.Duration) {
		t.Helper()
		if err := e.ns.SetBadgeDueWithin(ctx, who, d); err != nil {
			t.Fatal(err)
		}
	}
	hour := time.Hour
	due(in(10 * hour))
	ann := e.dial("ann", "since=0")
	for f := ann.next(); f["type"] != "badge"; f = ann.next() {
	}
	n := e.badgeOf(annIdentity)

	within("flow-lead", &hour) // someone else's window
	due(in(11 * hour))         // no window yet
	ann.quiet(100 * time.Millisecond)
	within("ann", &hour)
	expectBadge(t, ann.next(), n-1)
	due(in(12 * hour))
	ann.quiet(100 * time.Millisecond)
	due(`null`)
	expectBadge(t, ann.next(), n)

	// The item enters the window without any change.
	due(in(hour + 1500*time.Millisecond))
	expectBadge(t, ann.next(), n-1)
	ann.quiet(200 * time.Millisecond)
	expectBadge(t, ann.next(), n)

	due(in(12 * hour))
	expectBadge(t, ann.next(), n-1)
	fresh := e.dial("ann", "since=1000000")
	expectBadge(t, fresh.next(), n-1)
	within("ann", nil)
	expectBadge(t, ann.next(), n)
	expectBadge(t, fresh.next(), n)
}
