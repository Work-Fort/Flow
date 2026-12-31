// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
)

func commandsHandler(t *testing.T, store domain.Store, policyJSON string) http.Handler {
	t.Helper()
	authz := NewAuthzService(store, nil)
	if policyJSON != "" {
		path := filepath.Join(t.TempDir(), "permissions.hujson")
		if err := os.WriteFile(path, []byte(policyJSON), 0o600); err != nil {
			t.Fatal(err)
		}
		pol, err := policy.NewReloader(context.Background(), path, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pol.Close)
		authz = NewAuthzService(store, pol)
	}
	mux := http.NewServeMux()
	registerCommandRoutes(humago.New(mux, huma.DefaultConfig("test", "1")), store, nil, authz)
	return mux
}

func getCommand(h http.Handler, username, target string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	if username != "" {
		req = req.WithContext(flowauth.ContextWithIdentity(req.Context(),
			flowauth.Identity{Subject: username, Username: username, AuthMethod: "oidc"}))
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func complete(t *testing.T, h http.Handler, username, path, query string) []*commonv1.SlashCommandCompletion {
	t.Helper()
	rec := getCommand(h, username, path+"?"+query)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s %s?%s: status=%d body=%s", username, path, query, rec.Code, rec.Body)
	}
	if ct, cc := rec.Header().Get("Content-Type"), rec.Header().Get("Cache-Control"); ct != "application/json" || cc != "no-store" {
		t.Errorf("Content-Type %q, Cache-Control %q", ct, cc)
	}
	var out commonv1.SlashCommandCompletionsResponse
	if err := wire.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %s: %v", rec.Body, err)
	}
	for _, it := range out.GetItems() {
		if !safeServicePath(it.GetRoute()) || strings.HasPrefix(it.GetRoute(), uiRoute+"/") {
			t.Errorf("route %q is not a safe path relative to %s", it.GetRoute(), uiRoute)
		}
	}
	return out.GetItems()
}

func completionIDs(items []*commonv1.SlashCommandCompletion) []string {
	out := []string{}
	for _, it := range items {
		out = append(out, it.GetId())
	}
	return out
}

// safeServicePath is a reader's check of a path, as command.proto describes it.
func safeServicePath(p string) bool {
	path, _, _ := strings.Cut(p, "?")
	decoded, err := url.PathUnescape(path)
	segs := strings.Split(decoded, "/")
	return err == nil && strings.HasPrefix(path, "/") && !strings.ContainsAny(decoded, `\#`) &&
		!strings.Contains(decoded, "//") && !slices.Contains(segs, ".") && !slices.Contains(segs, "..")
}

func TestUIHealth_Discovery(t *testing.T) {
	mux := http.NewServeMux()
	registerUIRoutes(mux, fstest.MapFS{}, "v1", nil, nil, nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/health", nil))
	for _, want := range []string{
		`"entity_prefixes":["wi_","stp_","trn_","ins_"]`, `"icon":"workflow"`, `"commands_path":"/v1/commands"`,
	} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("no %s in %s", want, rec.Body)
		}
	}
	m := assertManifestWire(t, rec.Body.Bytes(), false)
	if !regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`).MatchString(m.GetIcon()) {
		t.Errorf("icon = %q", m.GetIcon())
	}
	// Every advertised prefix is one POST /v1/refs resolves.
	r := newRefResolver(seedRefsStore(t), nil)
	for _, p := range m.GetEntityPrefixes() {
		if !regexp.MustCompile(`^[a-z][a-z0-9]{0,30}_$`).MatchString(p) {
			t.Errorf("prefix %q", p)
		}
		if _, err := r.resolve(context.Background(), p+"missing"); err == nil {
			t.Errorf("refs does not know the prefix %q", p)
		}
	}
}

func TestCommands_Manifest(t *testing.T) {
	h := commandsHandler(t, seedRefsStore(t), "")
	rec := getCommand(h, "alice", "/v1/commands")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("status=%d headers=%v", rec.Code, rec.Header())
	}
	var m commonv1.SlashCommandManifest
	if err := wire.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if m.GetVersion() != 1 || len(m.GetCommands()) != 2 {
		t.Fatalf("manifest = %v", &m)
	}
	for i, want := range []struct {
		name, description, route, endpoint string
		aliases                            []string
	}{
		{"workitem", "Open a work item", "/work-items/{arg}", "/v1/commands/workitem/completions", []string{"wi"}},
		{"milestone", "Open a milestone", "/milestones/{arg}", "/v1/commands/milestone/completions", []string{"ms", "mst"}},
	} {
		c := m.GetCommands()[i]
		if c.GetName() != want.name || !slices.Equal(c.GetAliases(), want.aliases) || c.GetCompletionsEndpoint() != want.endpoint ||
			c.GetAction().GetKind() != "navigate" || c.GetAction().GetRoute() != want.route ||
			!c.GetRequiresArg() || c.Shareable == nil || c.GetShareable() || c.GetDescription() != want.description {
			t.Errorf("command = %v", c)
		}
		if !safeServicePath(c.GetCompletionsEndpoint()) {
			t.Errorf("unsafe completions_endpoint %q", c.GetCompletionsEndpoint())
		}
		if rec := getCommand(h, "alice", c.GetCompletionsEndpoint()); rec.Code != http.StatusOK {
			t.Errorf("%s: status=%d", c.GetCompletionsEndpoint(), rec.Code)
		}
	}
}

func TestCompletions_Limits(t *testing.T) {
	store := seedSearchStore(t)
	ctx := context.Background()
	for i := range 20 {
		if err := store.CreateMilestone(ctx, &domain.Milestone{
			Key: fmt.Sprintf("m%d", i), Name: "many", ScopeType: domain.MilestoneScopeProject, ScopeID: "prj_alpha",
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateWorkItem(ctx, &domain.WorkItem{
			ID: fmt.Sprintf("wi_many%02d", i), InstanceID: "ins_alpha", Title: "many",
			CurrentStepID: "stp_df_triage", Priority: domain.PriorityNormal,
		}); err != nil {
			t.Fatal(err)
		}
	}
	h := commandsHandler(t, store, "")
	for _, path := range []string{workItemCompletionsPath, milestoneCompletionsPath} {
		for q, want := range map[string]int{
			"": 15, "limit=15": 15, "limit=1": 1, "q=many&limit=3": 3, "q=nothing-has-this": 0, "q=%00": 0,
			"q=" + strings.Repeat("a", 256):                  0,
			"q=" + strings.Repeat(url.QueryEscape("é"), 128): 0,
		} {
			if got := complete(t, h, "alice", path, q); len(got) != want {
				t.Errorf("%s?%s: %d items, want %d", path, q, len(got), want)
			}
		}
		for _, q := range []string{
			"limit=0", "limit=16", "limit=-1", "q=%ff",
			"q=" + strings.Repeat("a", 257), "q=" + strings.Repeat(url.QueryEscape("é"), 129),
		} {
			if rec := getCommand(h, "alice", path+"?"+q); rec.Code != http.StatusBadRequest {
				t.Errorf("%s?%s: status=%d, want 400", path, q, rec.Code)
			}
		}
	}
}

func TestCompletions_WorkItem(t *testing.T) {
	store := seedSearchStore(t)
	// Newer items that mention other items' IDs must not come before, or
	// instead of, the item itself.
	for i, title := range []string{"follow-up of wi_alpha", "follow-up of wi_beta", "two\nlines"} {
		if err := store.CreateWorkItem(context.Background(), &domain.WorkItem{
			ID: fmt.Sprintf("wi_x%d", i), InstanceID: "ins_alpha", Title: title,
			CurrentStepID: "stp_df_in_progress", Priority: domain.PriorityNormal, UpdatedAt: time.Now().Add(3 * time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
	}
	h := commandsHandler(t, store, searchPolicy)
	got := complete(t, h, "alice", workItemCompletionsPath, "q=wi_alpha&limit=1")
	if len(got) != 1 || got[0].GetId() != "wi_alpha" || got[0].GetLabel() != "alpha item" ||
		got[0].GetSubtitle() != "wi_alpha · alpha-sdlc" || got[0].GetBadge() != "In Progress / Combine Scratchpad" ||
		got[0].GetTone() != "info" || got[0].GetRoute() != "/work-items/wi_alpha?project_id=prj_alpha" {
		t.Errorf("exact ID = %v", got)
	}
	if got := complete(t, h, "alice", workItemCompletionsPath, "q=lines"); len(got) != 1 || got[0].GetLabel() != "two lines" {
		t.Errorf("label = %v", got)
	}
	for _, tc := range []struct {
		user, q string
		want    []string
	}{
		{"alice", "alpha", []string{"wi_alpha", "wi_x0"}},
		{"alice", "WI_ALPHA", []string{"wi_alpha"}},
		{"alice", " wi_alpha ", []string{"wi_alpha"}},
		// Not readable: neither the item nor one that mentions it.
		{"alice", "wi_beta", []string{}},
		{"alice", "beta newer", []string{}},
		{"bob", "wi_beta", []string{"wi_beta", "wi_beta4", "wi_beta3", "wi_beta2", "wi_beta1", "wi_beta0"}},
		{"bob", "wi_alpha", []string{}},
		{"root", "wi_free", []string{"wi_free"}},
		{"mallory", "", []string{}},
	} {
		if got := completionIDs(complete(t, h, tc.user, workItemCompletionsPath, "q="+url.QueryEscape(tc.q))); !slices.Equal(got, tc.want) {
			t.Errorf("%s %q: got %v, want %v", tc.user, tc.q, got, tc.want)
		}
	}
}

func TestCompletions_Milestone(t *testing.T) {
	store := seedSearchStore(t)
	for _, m := range []domain.Milestone{
		{ID: "mst_a1", Key: "ga", Name: "General availability", ScopeID: "prj_alpha", Status: domain.MilestoneStatusPlanned},
		{ID: "mst_a2", Key: "after-ga", Name: "After mst_a1", ScopeID: "prj_alpha", Status: domain.MilestoneStatusActive},
		{ID: "mst_a10", Key: "later", Name: "Later", ScopeID: "prj_alpha", Status: domain.MilestoneStatusActive},
		{ID: "mst_b1", Key: "ga", Name: "Beta GA", ScopeID: "prj_beta", Status: domain.MilestoneStatusActive},
	} {
		m.ScopeType = domain.MilestoneScopeProject
		if err := store.CreateMilestone(context.Background(), &m); err != nil {
			t.Fatal(err)
		}
	}
	h := commandsHandler(t, store, searchPolicy)
	got := complete(t, h, "alice", milestoneCompletionsPath, "q=mst_a1&limit=1")
	if len(got) != 1 || got[0].GetId() != "mst_a1" || got[0].GetLabel() != "General availability" || got[0].GetSubtitle() != "mst_a1 · ga" ||
		got[0].GetBadge() != "Planned" || got[0].GetTone() != "neutral" || got[0].GetRoute() != "/milestones/mst_a1" {
		t.Errorf("exact ID = %v", got)
	}
	for _, tc := range []struct {
		user, q string
		want    []string
	}{
		{"alice", "mst_a1", []string{"mst_a1", "mst_a10"}},
		{"alice", "A1", []string{"mst_a1", "mst_a10", "mst_a2"}},
		{"alice", "ga", []string{"mst_a1", "mst_a2"}},
		{"alice", "LATER", []string{"mst_a10"}},
		{"alice", "", []string{"mst_a2", "mst_a10", "mst_a1"}},
		{"alice", "mst_b1", []string{}},
		{"alice", "beta", []string{}},
		{"bob", "ga", []string{"mst_b1"}},
		{"mallory", "", []string{}},
	} {
		if got := completionIDs(complete(t, h, tc.user, milestoneCompletionsPath, "q="+url.QueryEscape(tc.q))); !slices.Equal(got, tc.want) {
			t.Errorf("%s %q: got %v, want %v", tc.user, tc.q, got, tc.want)
		}
	}
}

func TestCompletions_RequireIdentity(t *testing.T) {
	h := commandsHandler(t, seedSearchStore(t), searchPolicy)
	for _, path := range []string{workItemCompletionsPath, milestoneCompletionsPath} {
		if rec := getCommand(h, "", path); rec.Code != http.StatusForbidden {
			t.Errorf("%s: anonymous status = %d, want 403", path, rec.Code)
		}
	}
}

func TestCompletionRoute(t *testing.T) {
	for link, want := range map[string]string{
		workItemURL("wi_1", ""):         "/work-items/wi_1",
		workItemURL("wi_1", "prj_1"):    "/work-items/wi_1?project_id=prj_1",
		workItemURL("wi 1#x", ""):       "/work-items/wi%201%23x",
		milestoneURL("mst_1"):           "/milestones/mst_1",
		workItemURL("..", ""):           "",
		workItemURL("", ""):             "",
		workItemURL("a/../b", ""):       "",
		workItemURL(`a\b`, ""):          "",
		"/flowers/x":                    "",
		"//example.invalid/x":           "",
		"https://example.invalid/flow/": "",
		"/flow//example.invalid":        "",
	} {
		if got, ok := completionRoute(link); got != want || ok != (want != "") {
			t.Errorf("%q: %q, %v, want %q", link, got, ok, want)
		}
	}
}
