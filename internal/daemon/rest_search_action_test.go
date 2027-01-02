// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// ann may write alpha and only read beta; the agent flow-lead may write alpha.
const actionPolicy = `{"flow": [
	{"project": "alpha", "principals": ["ann", "flow-lead"], "capabilities": ["work_item:read", "work_item:write"]},
	{"project": "beta", "principals": ["ann"], "capabilities": ["work_item:read"]},
	{"project": "alpha", "principals": ["ann"], "capabilities": ["agent:read"]},
	{"project": "*", "principals": ["root"], "capabilities": ["work_item:read", "work_item:write"]}
]}`

var annIdentity = flowauth.Identity{Subject: "sub-ann", Username: "ann", AuthMethod: "oidc", Groups: []string{"reviewers"}}

// fakeDirectory is a domain.PrincipalDirectory.
type fakeDirectory struct {
	list []domain.Principal
	err  error
}

func (f *fakeDirectory) ListPrincipals(context.Context) ([]domain.Principal, error) {
	return slices.Clone(f.list), f.err
}

type actionEnv struct {
	t     *testing.T
	store domain.Store
	mux   *http.ServeMux
	svc   *workflow.Service
	authz *AuthzService
}

// newActionEnv seeds, besides seedSearchStore's items:
//   - a human-action instance in alpha with ann's open and done items and
//     bob's item;
//   - an item of alpha at the dual-forge publish gate (targets nobody);
//   - a template whose gate requires role reviewers, with instances in alpha
//     (an item waiting, one ann already approved, one also assigned to ann)
//     and beta (ann may not decide there).
func newActionEnv(t *testing.T, dir domain.PrincipalDirectory) *actionEnv {
	t.Helper()
	ctx := context.Background()
	store := seedSearchStore(t)
	if err := store.CreateTemplate(ctx, &domain.WorkflowTemplate{
		ID: "tpl_rev", Key: "rev", Name: "review", Version: 1,
		Steps: []domain.Step{
			{ID: "stp_rev_work", TemplateID: "tpl_rev", Key: "work", Name: "Work", Type: domain.StepTypeTask, Position: 0},
			{ID: "stp_rev_gate", TemplateID: "tpl_rev", Key: "gate", Name: "Review", Type: domain.StepTypeGate, Position: 1,
				Approval: &domain.ApprovalConfig{Mode: domain.ApprovalModeAny, RequiredApprovers: 1, ApproverRoleID: "reviewers", RejectionStepID: "stp_rev_work"}},
			{ID: "stp_rev_done", TemplateID: "tpl_rev", Key: "done", Name: "Done", Type: domain.StepTypeTask, Position: 2},
		},
		Transitions: []domain.Transition{
			{ID: "trn_rev_submit", TemplateID: "tpl_rev", Key: "submit", FromStepID: "stp_rev_work", ToStepID: "stp_rev_gate"},
			{ID: "trn_rev_pass", TemplateID: "tpl_rev", Key: "pass", FromStepID: "stp_rev_gate", ToStepID: "stp_rev_done"},
			{ID: "trn_rev_back", TemplateID: "tpl_rev", Key: "back", FromStepID: "stp_rev_gate", ToStepID: "stp_rev_work"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	for _, inst := range []*domain.WorkflowInstance{
		{ID: "ins_ha", Key: "asks", TemplateID: workflow.BuiltinHumanActionTemplateID, ProjectID: "prj_alpha", Name: "asks"},
		{ID: "ins_rev", TemplateID: "tpl_rev", ProjectID: "prj_alpha", Name: "alpha-review"},
		{ID: "ins_rev_beta", TemplateID: "tpl_rev", ProjectID: "prj_beta", Name: "beta-review"},
	} {
		inst.TemplateVersion, inst.TeamID, inst.Status = 1, "tm_1", domain.InstanceStatusActive
		if err := store.CreateInstance(ctx, inst); err != nil {
			t.Fatal(err)
		}
	}
	base := time.Now().Add(2 * time.Hour).Truncate(time.Second)
	for i, w := range []*domain.WorkItem{
		{ID: "wi_ha_mine", InstanceID: "ins_ha", Title: "Sign the NDA", CurrentStepID: "stp_ha_open", AssignedAgentID: "ann", Priority: domain.PriorityHigh,
			Fields: json.RawMessage(`{"requester":"bob","due_at":"2026-12-30T00:00:00Z","action_urls":[{"label":"Doc","url":"https://x"},{"label":"B","url":"https://y"}]}`)},
		{ID: "wi_ha_done", InstanceID: "ins_ha", Title: "Old ask", CurrentStepID: "stp_ha_done", AssignedAgentID: "ann", Priority: domain.PriorityLow},
		{ID: "wi_ha_bob", InstanceID: "ins_ha", Title: "Bob's ask", CurrentStepID: "stp_ha_open", AssignedAgentID: "bob", Priority: domain.PriorityCritical,
			Fields: json.RawMessage(`{"due_at":"2026-12-20T00:00:00Z"}`)},
		{ID: "wi_pub", InstanceID: "ins_alpha", Title: "Publish me", CurrentStepID: "stp_df_publish_gate", Priority: domain.PriorityNormal},
		{ID: "wi_rev", InstanceID: "ins_rev", Title: "Review me", CurrentStepID: "stp_rev_gate", Priority: domain.PriorityNormal},
		{ID: "wi_rev_decided", InstanceID: "ins_rev", Title: "Reviewed", CurrentStepID: "stp_rev_gate", Priority: domain.PriorityNormal},
		{ID: "wi_rev_both", InstanceID: "ins_rev", Title: "Mine to review", CurrentStepID: "stp_rev_gate", AssignedAgentID: "sub-ann", Priority: domain.PriorityNormal},
		{ID: "wi_rev_beta", InstanceID: "ins_rev_beta", Title: "Beta review", CurrentStepID: "stp_rev_gate", Priority: domain.PriorityNormal},
	} {
		w.CreatedAt = base.Add(time.Duration(i) * time.Minute)
		w.UpdatedAt = base.Add(-time.Duration(i) * time.Minute)
		if err := store.CreateWorkItem(ctx, w); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.RecordApproval(ctx, &domain.Approval{ID: "apr_ann", WorkItemID: "wi_rev_decided", StepID: "stp_rev_gate",
		AgentID: "ann", Decision: domain.ApprovalDecisionApproved}); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(t.TempDir(), "permissions.hujson")
	if err := os.WriteFile(path, []byte(actionPolicy), 0o600); err != nil {
		t.Fatal(err)
	}
	pol, err := policy.NewReloader(ctx, path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pol.Close)
	authz := NewAuthzService(store, pol)
	svc := workflow.New(store, nil, evaluators.New())
	if dir != nil {
		svc = svc.WithPrincipals(dir)
	}
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("test", "1"))
	registerWorkItemSearchRoutes(api, store, svc, authz)
	registerPreferenceRoutes(api, store, authz)
	registerPrincipalRoutes(api, svc, authz)
	registerWorkItemRoutes(api, store, svc, authz)
	registerApprovalRoutes(api, store, svc, authz)
	return &actionEnv{t: t, store: store, mux: mux, svc: svc, authz: authz}
}

func (e *actionEnv) do(id *flowauth.Identity, method, path, body string) (int, []byte) {
	e.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if id != nil {
		req = req.WithContext(flowauth.ContextWithIdentity(req.Context(), *id))
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

type actionSearchEntry struct {
	searchResult
	ProjectName     string     `json:"project_name"`
	TemplateID      string     `json:"template_id"`
	TemplateKey     string     `json:"template_key"`
	StepType        string     `json:"step_type"`
	IsTerminal      bool       `json:"is_terminal"`
	AssignedAgentID string     `json:"assigned_agent_id"`
	ActionKind      string     `json:"action_kind"`
	Requester       string     `json:"requester"`
	DueAt           string     `json:"due_at"`
	ActionURLsCount int        `json:"action_urls_count"`
	CreatedAt       *time.Time `json:"created_at"`
}

func (e *actionEnv) search(id flowauth.Identity, query string) ([]actionSearchEntry, int) {
	e.t.Helper()
	status, body := e.do(&id, http.MethodGet, "/v1/items?"+query, "")
	if status != http.StatusOK {
		e.t.Fatalf("GET /v1/items?%s: status %d: %s", query, status, body)
	}
	var out struct {
		Items []actionSearchEntry `json:"items"`
		Total *int                `json:"total"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.Total == nil || (out.Items == nil && *out.Total != 0) {
		e.t.Fatalf("decode %s: %v", body, err)
	}
	return out.Items, *out.Total
}

func entryIDs(items []actionSearchEntry) []string {
	out := []string{}
	for _, it := range items {
		out = append(out, it.ID)
	}
	return out
}

func TestSearchWorkItems_NeedsMyAction(t *testing.T) {
	e := newActionEnv(t, nil)
	items, total := e.search(annIdentity, "needs_my_action=true&limit=50")
	got := map[string]string{}
	for _, it := range items {
		got[it.ID] = it.ActionKind
	}
	want := map[string]string{"wi_ha_mine": "assigned", "wi_rev": "approval", "wi_rev_both": "both"}
	if total != 3 || len(got) != 3 || got["wi_ha_mine"] != want["wi_ha_mine"] || got["wi_rev"] != want["wi_rev"] || got["wi_rev_both"] != want["wi_rev_both"] {
		t.Errorf("needs_my_action = %v (total %d), want %v", got, total, want)
	}
	// Never: the publish gate (no approver role, unassigned), the done item,
	// the item ann already approved, the beta item ann may not decide.

	if items, _ := e.search(annIdentity, "action_kind=approval&limit=50"); !slices.Equal(sortedIDs(items), []string{"wi_rev", "wi_rev_both"}) {
		t.Errorf("approval = %v", entryIDs(items))
	}
	if items, _ := e.search(annIdentity, "needs_my_action=true&action_kind=assigned"); !slices.Equal(sortedIDs(items), []string{"wi_ha_mine", "wi_rev_both"}) {
		t.Errorf("assigned = %v", entryIDs(items))
	}
	// Paging the inbox keeps the total.
	if items, total := e.search(annIdentity, "needs_my_action=true&limit=1&offset=1"); len(items) != 1 || total != 3 {
		t.Errorf("page = %v total %d", entryIDs(items), total)
	}
	// Without the reviewers group only assigned items remain.
	noGroups := annIdentity
	noGroups.Groups = nil
	if items, _ := e.search(noGroups, "needs_my_action=true"); !slices.Equal(sortedIDs(items), []string{"wi_ha_mine", "wi_rev_both"}) {
		t.Errorf("without group = %v", entryIDs(items))
	}
	// The publish gate is still listed by step_type.
	if items, _ := e.search(annIdentity, "step_type=gate&instance_id=ins_alpha"); !slices.Equal(entryIDs(items), []string{"wi_pub"}) {
		t.Errorf("gates = %v", entryIDs(items))
	}

	status, body := e.do(&annIdentity, http.MethodGet, "/v1/me/action-summary", "")
	if status != http.StatusOK || !sameJSON(body, `{"assigned_count":2,"approval_count":2,"total_count":3,"ceremony_count":0}`) {
		t.Errorf("summary = %d %s", status, body)
	}
	if status, _ := e.do(nil, http.MethodGet, "/v1/me/action-summary", ""); status != http.StatusForbidden {
		t.Errorf("anonymous summary status = %d", status)
	}
}

func TestSearchWorkItems_NeedsMyActionAfterApproval(t *testing.T) {
	e := newActionEnv(t, nil)
	status, body := e.do(&annIdentity, http.MethodPost, "/v1/items/wi_rev/approve", `{}`)
	if status != http.StatusOK {
		t.Fatalf("approve: %d %s", status, body)
	}
	if items, _ := e.search(annIdentity, "action_kind=approval"); !slices.Equal(entryIDs(items), []string{"wi_rev_both"}) {
		t.Errorf("approval after approving = %v", entryIDs(items))
	}
	// Without the group the approval of a role-gated step is refused.
	noGroups := annIdentity
	noGroups.Groups = []string{"staff"}
	if status, body := e.do(&noGroups, http.MethodPost, "/v1/items/wi_rev_both/approve", `{}`); status != http.StatusForbidden {
		t.Errorf("approve without group: %d %s", status, body)
	}
}

func sortedIDs(items []actionSearchEntry) []string {
	ids := entryIDs(items)
	slices.Sort(ids)
	return ids
}

func TestSearchWorkItems_Facets(t *testing.T) {
	e := newActionEnv(t, nil)
	for _, tc := range []struct {
		query string
		want  []string
		total int
	}{
		{"assignee=me&limit=50", []string{"wi_ha_mine", "wi_ha_done", "wi_rev_both"}, 3},
		{"assignee=bob", []string{"wi_ha_bob"}, 1},
		{"assignee=unassigned,bob&instance_id=asks,ins_rev", []string{"wi_ha_bob", "wi_rev", "wi_rev_decided"}, 3},
		{"template_id=human-action", []string{"wi_ha_mine", "wi_ha_done", "wi_ha_bob"}, 3},
		{"template_id=human-action&state=closed", []string{"wi_ha_done"}, 1},
		{"template_id=human-action&state=open", []string{"wi_ha_mine", "wi_ha_bob"}, 2},
		{"template_id=human-action&step_id=open", []string{"wi_ha_mine", "wi_ha_bob"}, 2},
		{"step_id=stp_ha_done", []string{"wi_ha_done"}, 1},
		{"template_id=human-action&priority=critical,low", []string{"wi_ha_done", "wi_ha_bob"}, 2},
		{"template_id=human-action&sort=priority_desc", []string{"wi_ha_bob", "wi_ha_mine", "wi_ha_done"}, 3},
		{"template_id=human-action&sort=due_asc", []string{"wi_ha_bob", "wi_ha_mine", "wi_ha_done"}, 3},
		{"template_id=human-action&sort=created_desc", []string{"wi_ha_bob", "wi_ha_done", "wi_ha_mine"}, 3},
		{"template_id=human-action&limit=1", []string{"wi_ha_mine"}, 3},
		{"project_id=prj_beta,prj_nope&template_id=rev", []string{"wi_rev_beta"}, 1},
		{"q=nda", []string{"wi_ha_mine"}, 1},
		{"template_id=nope", []string{}, 0},
	} {
		items, total := e.search(annIdentity, tc.query)
		if !slices.Equal(entryIDs(items), tc.want) || total != tc.total {
			t.Errorf("%s: got %v (total %d), want %v (total %d)", tc.query, entryIDs(items), total, tc.want, tc.total)
		}
	}
	for _, q := range []string{"sort=bogus", "state=x", "step_type=y", "action_kind=z", "priority=urgent", "limit=201", "offset=-1"} {
		if status, body := e.do(&annIdentity, http.MethodGet, "/v1/items?"+q, ""); status != http.StatusUnprocessableEntity {
			t.Errorf("%s: status %d %s, want 422", q, status, body)
		}
	}
}

func TestSearchWorkItems_HumanActionEnrichment(t *testing.T) {
	e := newActionEnv(t, nil)
	items, _ := e.search(annIdentity, "q=wi_ha_mine")
	if len(items) != 1 {
		t.Fatalf("items = %v", entryIDs(items))
	}
	it := items[0]
	if it.ProjectName != "alpha" || it.TemplateID != workflow.BuiltinHumanActionTemplateID || it.TemplateKey != "human-action" ||
		it.StepType != "task" || it.IsTerminal || it.AssignedAgentID != "ann" || it.ActionKind != "assigned" ||
		it.Requester != "bob" || it.DueAt != "2026-12-30T00:00:00Z" || it.ActionURLsCount != 2 || it.CreatedAt == nil ||
		it.Status != "Open" || it.Tone != "warning" {
		t.Errorf("entry = %+v", it)
	}
	for id, tone := range map[string]string{"wi_ha_done": "success"} {
		items, _ := e.search(annIdentity, "q="+id)
		if len(items) != 1 || items[0].Tone != tone || !items[0].IsTerminal || items[0].ActionKind != "" {
			t.Errorf("%s = %+v", id, items)
		}
	}
}

func TestStepTone_HumanAction(t *testing.T) {
	store := seedRefsStore(t)
	tmpl, err := store.GetTemplate(context.Background(), workflow.BuiltinHumanActionTemplateID)
	if err != nil {
		t.Fatal(err)
	}
	tpl := newRefTemplate(tmpl)
	for id, want := range map[string]string{"stp_ha_open": toneWarning, "stp_ha_blocked": toneDanger, "stp_ha_done": toneSuccess, "stp_ha_declined": toneDanger} {
		if got := tpl.stepTone(tpl.steps[id]); got != want {
			t.Errorf("%s tone = %s, want %s", id, got, want)
		}
	}
}

// A blocked item leaves the inbox and the counts of its assignee until it is
// unblocked or due within a day, and stays in every other list.
func TestSearchWorkItems_Blocked(t *testing.T) {
	e := newActionEnv(t, nil)
	count := func() int {
		t.Helper()
		status, body := e.do(&annIdentity, http.MethodGet, "/v1/me/action-summary", "")
		var sum struct {
			Total int `json:"total_count"`
		}
		if err := json.Unmarshal(body, &sum); err != nil || status != http.StatusOK {
			t.Fatalf("action summary: %d %s %v", status, body, err)
		}
		return sum.Total
	}
	ctx := context.Background()
	baseline := count()
	in := func(d time.Duration) string { return time.Now().Add(d).UTC().Format(time.RFC3339) }
	for id, due := range map[string]string{"never": "", "later": in(72 * time.Hour), "soon": in(5 * time.Hour), "overdue": in(-time.Hour)} {
		if err := e.store.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi_bl_" + id, InstanceID: "ins_ha", Title: id, CurrentStepID: "stp_ha_open",
			AssignedAgentID: "ann", Priority: domain.PriorityNormal, Fields: json.RawMessage(`{"requester":"bob","due_at":"` + due + `"}`)}); err != nil {
			t.Fatal(err)
		}
	}
	if got := count(); got != baseline+4 {
		t.Fatalf("open: count = %d, want %d", got, baseline+4)
	}
	for _, id := range []string{"never", "later", "soon", "overdue"} {
		if _, err := e.svc.TransitionItem(ctx, workflow.TransitionRequest{WorkItemID: "wi_bl_" + id, TransitionID: "block", Reason: "waits"}); err != nil {
			t.Fatal(err)
		}
	}
	if got := count(); got != baseline+2 {
		t.Errorf("blocked: count = %d, want %d", got, baseline+2)
	}
	if items, _ := e.search(annIdentity, "needs_my_action=true&step_id=blocked"); !slices.Equal(sortedIDs(items), []string{"wi_bl_overdue", "wi_bl_soon"}) {
		t.Errorf("inbox = %v", entryIDs(items))
	}
	items, total := e.search(annIdentity, "assignee=me&step_id=blocked&state=open")
	if total != 4 {
		t.Errorf("all blocked = %v", entryIDs(items))
	}
	for _, it := range items {
		want := ""
		if it.ID == "wi_bl_soon" || it.ID == "wi_bl_overdue" {
			want = "assigned"
		}
		if it.ActionKind != want || it.Status != "Blocked" || it.Tone != toneDanger || it.IsTerminal {
			t.Errorf("row = %+v, want action kind %q", it, want)
		}
	}

	if _, err := e.svc.TransitionItem(ctx, workflow.TransitionRequest{WorkItemID: "wi_bl_never", TransitionID: "unblock"}); err != nil {
		t.Fatal(err)
	}
	if got := count(); got != baseline+3 {
		t.Errorf("unblocked: count = %d, want %d", got, baseline+3)
	}
}

func TestSearchWorkItems_AssigneeUsernameResolution(t *testing.T) {
	dir := &fakeDirectory{list: []domain.Principal{
		{Kind: "user", Principal: "sub-ann", Username: "ann"},
		{Kind: "user", Principal: "sub-bob", Username: "Bob"},
	}}
	e := newActionEnv(t, dir)
	// "bob" matches items stored under the username or under its principal.
	if err := e.store.CreateWorkItem(context.Background(), &domain.WorkItem{ID: "wi_ha_bob2", InstanceID: "ins_ha", Title: "b2",
		CurrentStepID: "stp_ha_open", AssignedAgentID: "sub-bob", Priority: domain.PriorityNormal}); err != nil {
		t.Fatal(err)
	}
	if items, _ := e.search(annIdentity, "assignee=bob"); !slices.Equal(sortedIDs(items), []string{"wi_ha_bob", "wi_ha_bob2"}) {
		t.Errorf("assignee=bob = %v", entryIDs(items))
	}
}

func TestPrincipals(t *testing.T) {
	dir := &fakeDirectory{list: []domain.Principal{
		{Kind: "user", Principal: "sub-ann", Username: "ann", DisplayName: "Ann Example", Enabled: true},
		{Kind: "agent", Principal: "agt_flow", Username: "flow-lead", Teams: []string{"flow"}, IsLead: true, Enabled: true},
	}}
	decode := func(body []byte) ([]domain.Principal, bool) {
		var out struct {
			Principals []domain.Principal `json:"principals"`
			Available  bool               `json:"available"`
		}
		if err := json.Unmarshal(body, &out); err != nil || out.Principals == nil {
			t.Fatalf("decode %s: %v", body, err)
		}
		return out.Principals, out.Available
	}
	e := newActionEnv(t, dir)
	e.authz.WithTeamDirectory(&teamList{teams: []domain.DirectoryTeam{{ID: "tm-flow", Slug: "flow", Members: []domain.DirectoryMember{
		{Kind: "user", Principal: "sub-ann"}, {Kind: "agent", Principal: "agt_flow"}}}}})
	for q, want := range map[string][]string{
		"":                 {"sub-ann", "agt_flow"},
		"?kind=agent":      {"agt_flow"},
		"?kind=user&q=EXA": {"sub-ann"},
		"?q=flow":          {"agt_flow"},
	} {
		status, body := e.do(&annIdentity, http.MethodGet, "/v1/principals"+q, "")
		list, available := decode(body)
		var got []string
		for _, p := range list {
			got = append(got, p.Principal)
		}
		if status != http.StatusOK || !available || !slices.Equal(got, want) {
			t.Errorf("%q: %d %v available=%v, want %v", q, status, got, available, want)
		}
	}
	if status, _ := e.do(&annIdentity, http.MethodGet, "/v1/principals?kind=robot", ""); status != http.StatusUnprocessableEntity {
		t.Errorf("bad kind status = %d", status)
	}
	noGrant := flowauth.Identity{Subject: "flow-lead", Username: "flow-lead", AuthMethod: "key"}
	if status, body := e.do(&noGrant, http.MethodGet, "/v1/principals", ""); status != http.StatusForbidden || strings.Contains(string(body), "sub-ann") {
		t.Errorf("without agent:read = %d %s", status, body)
	}
	if status, _ := e.do(nil, http.MethodGet, "/v1/principals", ""); status != http.StatusForbidden {
		t.Errorf("anonymous status = %d", status)
	}

	// Standalone (no Hive) and Hive unavailable: empty, not an error.
	for name, d := range map[string]domain.PrincipalDirectory{"none": nil, "down": &fakeDirectory{err: errors.New("down")}} {
		e := newActionEnv(t, d)
		status, body := e.do(&annIdentity, http.MethodGet, "/v1/principals", "")
		list, available := decode(body)
		if status != http.StatusOK || available || len(list) != 0 {
			t.Errorf("%s: %d %s", name, status, body)
		}
	}
}

func TestWorkItems_AssigneeNormalized(t *testing.T) {
	dir := &fakeDirectory{list: []domain.Principal{
		{Kind: "user", Principal: "sub-ann", Username: "ann"},
		{Kind: "agent", Principal: "agt_1", Username: "twin"},
		{Kind: "agent", Principal: "agt_2", Username: "TWIN"},
		{Kind: "agent", Principal: "ann2", Username: "x"},
	}}
	e := newActionEnv(t, dir)
	create := func(assignee string) string {
		body, _ := json.Marshal(map[string]any{"title": "ask", "assigned_agent_id": assignee})
		status, resp := e.do(&annIdentity, http.MethodPost, "/v1/instances/ins_ha/items", string(body))
		if status != http.StatusCreated {
			t.Fatalf("create: %d %s", status, resp)
		}
		var w workItemResponse
		_ = json.Unmarshal(resp, &w)
		return w.AssignedAgentID + "|" + w.ID
	}
	for in, want := range map[string]string{
		"ANN":     "sub-ann", // username, case-insensitively
		"sub-ann": "sub-ann", // already a principal
		"twin":    "twin",    // ambiguous: kept
		"nobody":  "nobody",  // unknown: kept
		"ann2":    "ann2",    // a principal, although not a username
	} {
		if got, _, _ := strings.Cut(create(in), "|"); got != want {
			t.Errorf("create %q: assigned %q, want %q", in, got, want)
		}
	}
	_, id, _ := strings.Cut(create(""), "|")
	status, resp := e.do(&annIdentity, http.MethodPatch, "/v1/items/"+id, `{"assigned_agent_id":"Ann"}`)
	var w workItemResponse
	if status != http.StatusOK || json.Unmarshal(resp, &w) != nil || w.AssignedAgentID != "sub-ann" {
		t.Errorf("patch: %d %s", status, resp)
	}
	// The creator becomes the requester of a human-action item.
	got, err := e.store.GetWorkItem(context.Background(), id)
	if err != nil || !strings.Contains(string(got.Fields), `"requester":"ann"`) {
		t.Errorf("fields = %s, %v", got.Fields, err)
	}
}

// An mTLS agent known by its username finds its items that the directory
// normalized to its principal.
func TestSearchWorkItems_CallerPrincipalAliases(t *testing.T) {
	dir := &fakeDirectory{list: []domain.Principal{
		{Kind: "user", Principal: "sub-ann", Username: "ann"},
		{Kind: "agent", Principal: "agt_flow", Username: "flow-lead"},
	}}
	e := newActionEnv(t, dir)
	agent := flowauth.Identity{Subject: "flow-lead", Username: "flow-lead", AuthMethod: "mtls"}
	body := `{"title":"ask the lead","assigned_agent_id":"flow-lead"}`
	status, resp := e.do(&annIdentity, http.MethodPost, "/v1/instances/ins_ha/items", body)
	var w workItemResponse
	if status != http.StatusCreated || json.Unmarshal(resp, &w) != nil || w.AssignedAgentID != "agt_flow" {
		t.Fatalf("create: %d %s", status, resp)
	}
	for _, q := range []string{"assignee=me", "assignee=flow-lead", "needs_my_action=true"} {
		items, _ := e.search(agent, q+"&instance_id=ins_ha")
		if !slices.Equal(entryIDs(items), []string{w.ID}) {
			t.Errorf("%s = %v, want [%s]", q, entryIDs(items), w.ID)
		}
	}
	status, resp = e.do(&agent, http.MethodGet, "/v1/me/action-summary", "")
	if status != http.StatusOK || !sameJSON(resp, `{"assigned_count":1,"approval_count":0,"total_count":1,"ceremony_count":0}`) {
		t.Errorf("summary = %d %s", status, resp)
	}
}

// needs_my_action never lists items at a terminal step, whatever the state.
func TestSearchWorkItems_NeedsMyActionExcludesTerminal(t *testing.T) {
	e := newActionEnv(t, nil)
	for _, state := range []string{"all", "closed"} {
		items, _ := e.search(annIdentity, "needs_my_action=true&limit=50&state="+state)
		for _, it := range items {
			if it.IsTerminal || it.ID == "wi_ha_done" {
				t.Errorf("state=%s lists terminal item %s (action_kind %q)", state, it.ID, it.ActionKind)
			}
		}
	}
	items, _ := e.search(annIdentity, "assignee=me&state=all&instance_id=ins_ha")
	for _, it := range items {
		if it.ID == "wi_ha_done" && it.ActionKind != "" {
			t.Errorf("terminal item action_kind = %q", it.ActionKind)
		}
	}
}

// MCP create_work_item records the creator as the requester.
func TestMCPCreateWorkItem_Requester(t *testing.T) {
	e := newActionEnv(t, nil)
	tools := server.NewMCPServer("test", "1.0")
	RegisterTools(tools, MCPDeps{Store: e.store, Svc: e.svc, Authz: e.authz})
	var req mcp.CallToolRequest
	req.Params.Arguments = map[string]any{"instance_id": "ins_ha", "title": "Sign this"}
	ctx := flowauth.ContextWithIdentity(context.Background(), annIdentity)
	res, err := tools.GetTool("create_work_item").Handler(ctx, req)
	if err != nil || res.IsError {
		t.Fatalf("create_work_item: %v %+v", err, res)
	}
	var w domain.WorkItem
	if err := json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &w); err != nil {
		t.Fatal(err)
	}
	got, err := e.store.GetWorkItem(context.Background(), w.ID)
	if err != nil || !strings.Contains(string(got.Fields), `"requester":"ann"`) {
		t.Errorf("fields = %s, %v", got.Fields, err)
	}
}

// The MCP tools link the items in depends_on, also when it is sent in fields,
// which create_work_item does not take.
func TestMCP_DependsOn(t *testing.T) {
	e := newActionEnv(t, nil)
	ctx := flowauth.ContextWithIdentity(context.Background(), annIdentity)
	tools := server.NewMCPServer("test", "1.0")
	RegisterTools(tools, MCPDeps{Store: e.store, Svc: e.svc, Authz: e.authz})
	call := func(tool string, args map[string]any) (_ *mcp.CallToolResult, w domain.WorkItem, warned bool) {
		t.Helper()
		var req mcp.CallToolRequest
		req.Params.Arguments = args
		res, err := tools.GetTool(tool).Handler(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		if res.IsError {
			return res, w, false
		}
		if err := json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &w); err != nil {
			t.Fatal(err)
		}
		for _, c := range res.Content[1:] {
			warned = warned || c.(mcp.TextContent).Text == "Warning: "+dependsOnWarning
		}
		return res, w, warned
	}
	blockers := func(id string) []string {
		t.Helper()
		open, err := e.svc.OpenBlockers(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return open
	}
	_, a, _ := call("create_work_item", map[string]any{"instance_id": "ins_ha", "title": "a"})
	_, b, _ := call("create_work_item", map[string]any{"instance_id": "ins_ha", "title": "b"})
	for name, tc := range map[string]struct {
		key   string
		value any
		deps  int
		warn  bool
	}{
		"object":    {"fields", map[string]any{"depends_on": a.ID}, 1, true},
		"JSON text": {"fields", `{"depends_on":["` + a.ID + `"]}`, 1, true},
		"argument":  {"depends_on", []any{a.ID, b.ID, a.ID}, 2, false},
		"string":    {"depends_on", a.ID + "," + b.ID, 2, false},
		"other":     {"fields", map[string]any{"a": "b"}, 0, false},
		"none":      {"priority", "high", 0, false},
	} {
		res, w, warned := call("create_work_item", map[string]any{"instance_id": "ins_ha", "title": "x", tc.key: tc.value})
		if res.IsError || warned != tc.warn || len(blockers(w.ID)) != tc.deps || strings.Contains(string(w.Fields), "depends_on") {
			t.Errorf("%s: warned = %v, item %+v, content %+v", name, warned, w, res.Content)
		}
	}

	res, w, warned := call("update_work_item", map[string]any{"id": b.ID, "title": "B", "depends_on": []any{a.ID}})
	if res.IsError || warned || w.Title != "B" || !slices.Equal(blockers(b.ID), []string{a.ID}) {
		t.Errorf("update = %+v, %+v", w, res.Content)
	}
	if res, _, warned = call("update_work_item", map[string]any{"id": b.ID, "fields_patch": map[string]any{"depends_on": a.ID, "k": "v"}}); res.IsError || !warned {
		t.Errorf("fields_patch: warned = %v, content %+v", warned, res.Content)
	}
	for name, args := range map[string]map[string]any{
		"unknown":   {"depends_on": []any{"wi_missing"}},
		"itself":    {"depends_on": []any{b.ID}},
		"cycle":     {"id": a.ID, "depends_on": []any{b.ID}},
		"not IDs":   {"depends_on": 7},
		"fields":    {"fields": map[string]any{"depends_on": a.ID}},
		"not there": {"remove_depends_on": []any{"wi_missing"}},
	} {
		if args["id"] == nil {
			args["id"] = b.ID
		}
		if res, _, _ := call("update_work_item", args); !res.IsError {
			t.Errorf("%s: not refused: %+v", name, res.Content)
		}
	}
	if res, _, _ = call("update_work_item", map[string]any{"id": b.ID, "remove_depends_on": []any{a.ID}}); res.IsError || len(blockers(b.ID)) != 0 {
		t.Errorf("remove = %+v", res.Content)
	}
}

// A dependency on an item the caller may not read is refused, and nothing is
// created or changed.
func TestDependsOn_NeedsReadOnBlocker(t *testing.T) {
	e := newActionEnv(t, nil)
	lead := flowauth.Identity{Subject: "sub-lead", Username: "flow-lead", AuthMethod: "oidc"} // can't read beta
	for _, r := range [][3]string{
		{http.MethodPost, "/v1/instances/ins_ha/items", `{"title":"sneaky","depends_on":["wi_rev_beta"]}`},
		{http.MethodPatch, "/v1/items/wi_rev", `{"title":"sneaky","depends_on":["wi_rev_beta"]}`},
		{http.MethodPatch, "/v1/items/wi_rev", `{"title":"sneaky","fields_patch":{"depends_on":"wi_rev_beta"}}`},
		{http.MethodPatch, "/v1/items/wi_rev", `{"title":"sneaky","remove_depends_on":["wi_rev_beta"]}`},
	} {
		if status, body := e.do(&lead, r[0], r[1], r[2]); status != http.StatusForbidden {
			t.Errorf("%v = %d %s, want 403", r, status, body)
		}
	}
	items, err := e.store.ListWorkItems(context.Background(), "ins_ha", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range items {
		if w.Title == "sneaky" {
			t.Errorf("%s was changed", w.ID)
		}
	}
}

// GET /v1/items/{id} tells the UI whether to offer changes; it must agree
// with what PATCH then allows.
func TestGetWorkItem_CanWrite(t *testing.T) {
	e := newActionEnv(t, nil)
	for id, want := range map[string]bool{"wi_rev": true, "wi_rev_beta": false} {
		status, body := e.do(&annIdentity, http.MethodGet, "/v1/items/"+id, "")
		var got struct {
			CanWrite *bool `json:"can_write"`
		}
		if status != http.StatusOK || json.Unmarshal(body, &got) != nil || got.CanWrite == nil || *got.CanWrite != want {
			t.Errorf("GET %s = %d %s, want can_write %v", id, status, body, want)
		}
		wantStatus := http.StatusForbidden
		if want {
			wantStatus = http.StatusOK
		}
		status, body = e.do(&annIdentity, http.MethodPatch, "/v1/items/"+id, `{"title":"Renamed"}`)
		if status != wantStatus {
			t.Errorf("PATCH %s = %d %s, want %d", id, status, body, wantStatus)
		}
		if strings.Contains(string(body), "can_write") {
			t.Errorf("PATCH %s answers can_write, documented for GET only: %s", id, body)
		}
	}
}
