// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/mark3labs/mcp-go/mcp"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

func seedRefsStore(t *testing.T) domain.Store {
	t.Helper()
	ctx := context.Background()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := workflow.SeedBuiltinTemplates(ctx, store); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc_test", Name: "test"}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"alpha", "beta"} {
		if err := store.CreateProject(ctx, &domain.Project{ID: "prj_" + name, Name: name, ChannelName: "#" + name, VocabularyID: "voc_test"}); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateInstance(ctx, &domain.WorkflowInstance{
			ID: "ins_" + name, TemplateID: workflow.BuiltinDualForgeSDLCTemplateID, TemplateVersion: 1,
			TeamID: "tm_1", ProjectID: "prj_" + name, Name: name + "-sdlc", Status: domain.InstanceStatusActive,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateWorkItem(ctx, &domain.WorkItem{
			ID: "wi_" + name, InstanceID: "ins_" + name, Title: name + " item",
			CurrentStepID: "stp_df_in_progress", Priority: domain.PriorityNormal,
		}); err != nil {
			t.Fatal(err)
		}
	}
	return store
}

// postRefs calls the route as username, with policyJSON governing access when
// non-empty.
func postRefs(t *testing.T, store domain.Store, policyJSON, username string, body any) (int, map[string]refEntry) {
	t.Helper()
	var authz *AuthzService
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
	registerRefRoutes(humago.New(mux, huma.DefaultConfig("test", "1")), store, authz)

	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/refs", strings.NewReader(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(flowauth.ContextWithIdentity(req.Context(),
		flowauth.Identity{Subject: username, Username: username, AuthMethod: "oidc"}))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	var out struct {
		Refs map[string]refEntry `json:"refs"`
	}
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode %s: %v", rec.Body, err)
		}
		if out.Refs == nil {
			t.Fatalf("refs missing from %s", rec.Body)
		}
	}
	return rec.Code, out.Refs
}

func TestResolveRefs_AllKinds(t *testing.T) {
	store := seedRefsStore(t)
	status, refs := postRefs(t, store, "", "alice", map[string]any{"ids": []string{
		" wi_alpha ", "wi_alpha", "stp_df_publish_gate", "trn_df_rework",
		"wi_missing", "stp_missing", "trn_missing", "prj_alpha", "", "wi_\x00",
	}})
	if status != http.StatusOK || len(refs) != 3 {
		t.Fatalf("status=%d refs=%+v", status, refs)
	}

	wi := refs["wi_alpha"]
	want := refEntry{
		ID: "wi_alpha", Kind: "work_item", Title: "alpha item", Subtitle: "alpha-sdlc",
		Status: "In Progress / Combine Scratchpad", Tone: "info",
		URL: "/flow/work-items/wi_alpha?project_id=prj_alpha", Diagram: wi.Diagram,
	}
	if wi != want {
		t.Errorf("work item = %+v, want %+v", wi, want)
	}
	if !strings.HasPrefix(wi.Diagram, `flowchart LR; s0["Triage / GitHub Issue"]; s1[["In Progress / Combine Scratchpad"]]; `) ||
		!strings.Contains(wi.Diagram, `s3{"Publish Gate"}`) || !strings.Contains(wi.Diagram, "s0 --> s1") ||
		strings.Contains(wi.Diagram, "==>") || strings.ContainsAny(wi.Diagram, "\r\n") {
		t.Errorf("work item diagram = %q", wi.Diagram)
	}
	// Parallel transitions between the same steps draw one edge.
	if n := strings.Count(wi.Diagram, "s4 --> s5"); n != 1 {
		t.Errorf("parallel edge count = %d in %q", n, wi.Diagram)
	}

	stp := refs["stp_df_publish_gate"]
	if stp.Kind != "step" || stp.Title != "Publish Gate" || stp.Subtitle != "dual-forge-sdlc" ||
		stp.Status != "gate" || stp.Tone != "warning" || stp.URL != "" ||
		!strings.Contains(stp.Diagram, `s3[["Publish Gate"]]`) {
		t.Errorf("step = %+v", stp)
	}

	trn := refs["trn_df_rework"]
	if trn.Kind != "transition" || trn.Title != "Send Back to Combine" || trn.Subtitle != "dual-forge-sdlc" ||
		trn.Status != "Publish Gate -> In Progress / Combine Scratchpad" || trn.Tone != "warning" || trn.URL != "" ||
		!strings.Contains(trn.Diagram, "s3 ==> s1") || strings.Count(trn.Diagram, "==>") != 1 {
		t.Errorf("transition = %+v", trn)
	}
}

func TestResolveRefs_Tones(t *testing.T) {
	store := seedRefsStore(t)
	_, refs := postRefs(t, store, "", "alice", map[string]any{"ids": []string{
		"stp_ar_requested", "stp_ar_approval", "stp_ar_approved", "stp_ar_denied", "stp_ar_revoked",
		"stp_df_done", "trn_ar_approve", "trn_ar_deny",
	}})
	for id, want := range map[string]string{
		"stp_ar_requested": "neutral",
		"stp_ar_approval":  "warning",
		"stp_ar_approved":  "info", // still has a revoke transition
		"stp_ar_denied":    "danger",
		"stp_ar_revoked":   "danger",
		"stp_df_done":      "success",
		"trn_ar_approve":   "info",
		"trn_ar_deny":      "danger",
	} {
		if got := refs[id].Tone; got != want {
			t.Errorf("%s tone = %q, want %q", id, got, want)
		}
	}
}

func TestResolveRefs_Limits(t *testing.T) {
	store := seedRefsStore(t)
	ids := make([]string, 101)
	for i := range ids {
		ids[i] = fmt.Sprintf("wi_%d", i)
	}
	if status, _ := postRefs(t, store, "", "alice", map[string]any{"ids": ids}); status != http.StatusUnprocessableEntity {
		t.Errorf("101 ids = %d, want 422", status)
	}
	if status, refs := postRefs(t, store, "", "alice", map[string]any{"ids": ids[:100]}); status != http.StatusOK || len(refs) != 0 {
		t.Errorf("100 ids = %d %v", status, refs)
	}
	if status, refs := postRefs(t, store, "", "alice", map[string]any{"ids": []string{}}); status != http.StatusOK || len(refs) != 0 {
		t.Errorf("empty ids = %d %v", status, refs)
	}
}

func TestResolveRefs_OmitsUnauthorized(t *testing.T) {
	store := seedRefsStore(t)
	pol := `{"flow": [
		{"project": "alpha", "principals": ["alice"], "capabilities": ["work_item:read"]},
		{"project": "*", "principals": ["bob"], "capabilities": ["template:read"]}
	]}`
	ids := map[string]any{"ids": []string{"wi_alpha", "wi_beta", "stp_df_triage", "trn_df_start"}}

	for user, want := range map[string][]string{
		"alice":   {"wi_alpha"},
		"bob":     {"stp_df_triage", "trn_df_start"},
		"mallory": {},
	} {
		status, refs := postRefs(t, store, pol, user, ids)
		if status != http.StatusOK || len(refs) != len(want) {
			t.Fatalf("%s: status=%d refs=%v, want %v", user, status, refs, want)
		}
		for _, id := range want {
			if _, ok := refs[id]; !ok {
				t.Errorf("%s: missing %s", user, id)
			}
		}
	}
}

func TestResolveRefs_Instances(t *testing.T) {
	store := seedRefsStore(t)
	for _, status := range []domain.InstanceStatus{
		domain.InstanceStatusActive, domain.InstanceStatusPaused,
		domain.InstanceStatusCompleted, domain.InstanceStatusArchived,
	} {
		if err := store.CreateInstance(context.Background(), &domain.WorkflowInstance{
			ID: "ins_" + string(status), TemplateID: workflow.BuiltinDualForgeSDLCTemplateID, TemplateVersion: 1,
			TeamID: "tm_1", Name: string(status), Status: status,
		}); err != nil {
			t.Fatal(err)
		}
	}
	status, refs := postRefs(t, store, "", "alice", map[string]any{"ids": []string{
		"ins_alpha", "wi_alpha", "ins_missing", "ins_active", "ins_paused", "ins_completed", "ins_archived",
	}})
	if status != http.StatusOK || len(refs) != 6 {
		t.Fatalf("status=%d refs=%+v", status, refs)
	}
	if refs["wi_alpha"].Kind != "work_item" {
		t.Errorf("work item = %+v", refs["wi_alpha"])
	}
	want := refEntry{
		ID: "ins_alpha", Kind: "instance", Title: "alpha-sdlc", Subtitle: "dual-forge-sdlc",
		Status: "active", Tone: "info",
		URL: "/flow/work-items?view=board&instance_id=ins_alpha&project_id=prj_alpha",
	}
	if refs["ins_alpha"] != want {
		t.Errorf("instance = %+v, want %+v", refs["ins_alpha"], want)
	}
	for name, tone := range map[string]string{
		"active": "info", "paused": "warning", "completed": "success", "archived": "neutral",
	} {
		want := refEntry{
			ID: "ins_" + name, Kind: "instance", Title: name, Subtitle: "dual-forge-sdlc",
			Status: name, Tone: tone, URL: "/flow/work-items?view=board&instance_id=ins_" + name,
		}
		if refs["ins_"+name] != want {
			t.Errorf("instance without project = %+v, want %+v", refs["ins_"+name], want)
		}
	}
}

func TestResolveRefs_InstancePermission(t *testing.T) {
	store := seedRefsStore(t)
	if err := store.CreateInstance(context.Background(), &domain.WorkflowInstance{
		ID: "ins_unbound", TemplateID: workflow.BuiltinDualForgeSDLCTemplateID, TemplateVersion: 1,
		TeamID: "tm_1", Name: "unbound", Status: domain.InstanceStatusActive,
	}); err != nil {
		t.Fatal(err)
	}
	pol := `{"flow": [
		{"project": "alpha", "principals": ["alice"], "capabilities": ["instance:read"]},
		{"project": "*", "principals": ["bob"], "capabilities": ["work_item:read"]},
		{"project": "*", "principals": ["carol"], "capabilities": ["instance:read"]}
	]}`
	ids := map[string]any{"ids": []string{"ins_alpha", "ins_beta", "ins_unbound", "wi_alpha"}}
	for user, want := range map[string][]string{
		"alice":   {"ins_alpha"},
		"bob":     {"wi_alpha"},
		"carol":   {"ins_alpha", "ins_beta", "ins_unbound"},
		"mallory": {},
	} {
		status, refs := postRefs(t, store, pol, user, ids)
		if status != http.StatusOK || len(refs) != len(want) {
			t.Fatalf("%s: status=%d refs=%v, want %v", user, status, refs, want)
		}
		for _, id := range want {
			if _, ok := refs[id]; !ok {
				t.Errorf("%s: missing %s", user, id)
			}
		}
	}
}

// noTemplateStore has lost every template.
type noTemplateStore struct{ domain.Store }

func (noTemplateStore) GetTemplate(context.Context, string) (*domain.WorkflowTemplate, error) {
	return nil, domain.ErrNotFound
}

func TestResolveRefs_InstanceMissingTemplate(t *testing.T) {
	status, refs := postRefs(t, noTemplateStore{seedRefsStore(t)}, "", "alice",
		map[string]any{"ids": []string{"ins_alpha", "wi_alpha"}})
	if status != http.StatusOK || len(refs) != 2 {
		t.Fatalf("status=%d refs=%+v", status, refs)
	}
	if got := refs["ins_alpha"]; got.Title != "alpha-sdlc" || got.Subtitle != "" || got.Status != "active" || got.URL == "" {
		t.Errorf("instance = %+v", got)
	}
}

func TestMermaidLabel(t *testing.T) {
	for _, in := range []string{
		"a\"b\r\nc\\d", "![x](y)", "n@{ shape: x }", "URL(x)", "Image-Set(x)", "@IMPORT y",
		"themecss", "ThemeCSS", "<img>", "a;b", "%%{init}%%", "`**md**`", "$$x$$",
		// Removing the inner token must not leave a new one behind.
		"ururl(l(x)", "u\"rl(x)", "@im@importport", "!![[x", "%<%{",
	} {
		got := mermaidLabel(in)
		lower := strings.ToLower(got)
		for _, bad := range []string{
			`"`, "\r", "\n", `\`, "![", "@{", "url(", "image-set(", "@import", "themecss",
			"<", ">", ";", "%%{", "`", "$$",
		} {
			if strings.Contains(lower, bad) {
				t.Errorf("mermaidLabel(%q) = %q still contains %q", in, got, bad)
			}
		}
		if got == "" {
			t.Errorf("mermaidLabel(%q) is empty", in)
		}
	}
	if got := mermaidLabel(`Review (QA) / "Sign-off"`); got != "Review (QA) / Sign-off" {
		t.Errorf("ordinary label = %q", got)
	}
}

func TestRefTemplate_DiagramCaps(t *testing.T) {
	build := func(steps, edges int, name string) string {
		tpl := &domain.WorkflowTemplate{}
		for i := range steps {
			tpl.Steps = append(tpl.Steps, domain.Step{ID: fmt.Sprintf("stp_%d", i), Name: name, Position: i})
		}
		for i := range edges {
			tpl.Transitions = append(tpl.Transitions, domain.Transition{
				ID: fmt.Sprintf("trn_%d", i), FromStepID: "stp_0", ToStepID: "stp_0",
			})
		}
		return newRefTemplate(tpl).diagram("", "")
	}
	if build(50, 200, "x") == "" {
		t.Error("diagram at the step and edge limits was omitted")
	}
	if build(51, 0, "x") != "" || build(1, 201, "x") != "" {
		t.Error("diagram over the step or edge limit was not omitted")
	}
	// `flowchart LR; s0["` + `"]` is 20 characters around the label.
	atLimit := build(1, 0, strings.Repeat("a", maxMermaidChars-20))
	if len(atLimit) != maxMermaidChars {
		t.Errorf("len = %d, want %d", len(atLimit), maxMermaidChars)
	}
	if build(1, 0, strings.Repeat("a", maxMermaidChars-19)) != "" {
		t.Error("diagram over the size limit was not omitted")
	}
	// Each of these runes is two UTF-16 code units.
	wide := strings.Repeat("\U0001F600", maxMermaidChars/2)
	if got := build(1, 0, wide[:len(wide)/2]); len(utf16.Encode([]rune(got))) > maxMermaidChars {
		t.Error("diagram exceeds the UTF-16 limit")
	}
	if build(1, 0, strings.Repeat("\U0001F600", maxMermaidChars/2)) != "" {
		t.Error("diagram over the UTF-16 limit was not omitted")
	}
}

func TestRejectRestrictedScope(t *testing.T) {
	called := false
	h := rejectRestrictedScope(func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		called = true
		return mcp.NewToolResultText("ok"), nil
	})
	ctx := flowauth.ContextWithIdentity(context.Background(),
		flowauth.Identity{Subject: "u1", RestrictedScope: flowauth.RestrictedScopeRefs})
	res, err := h(ctx, mcp.CallToolRequest{})
	if err != nil || !res.IsError || called {
		t.Fatalf("restricted call: res=%+v err=%v called=%v", res, err, called)
	}
	if _, err := h(context.Background(), mcp.CallToolRequest{}); err != nil || !called {
		t.Fatalf("unrestricted call: err=%v called=%v", err, called)
	}
}
