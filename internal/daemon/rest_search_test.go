// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

const searchPolicy = `{"flow": [
	{"project": "alpha", "principals": ["alice"], "capabilities": ["work_item:read"]},
	{"project": "beta", "principals": ["bob"], "capabilities": ["work_item:read"]},
	{"project": "*", "principals": ["root"], "capabilities": ["work_item:read"]}
]}`

// seedSearchStore extends seedRefsStore with an unbound instance, keys, and
// beta items newer than every alpha item.
func seedSearchStore(t *testing.T) domain.Store {
	t.Helper()
	ctx := context.Background()
	store := seedRefsStore(t)
	if err := store.CreateInstance(ctx, &domain.WorkflowInstance{
		ID: "ins_free", Key: "free", TemplateID: workflow.BuiltinDualForgeSDLCTemplateID, TemplateVersion: 1,
		TeamID: "tm_1", Name: "free-sdlc", Status: domain.InstanceStatusActive,
	}); err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(time.Hour).Truncate(time.Second)
	items := []*domain.WorkItem{{
		ID: "wi_free", InstanceID: "ins_free", Title: "free item", CurrentStepID: "stp_df_done",
		Priority: domain.PriorityLow, UpdatedAt: base.Add(-time.Hour),
	}}
	for i := range 5 {
		items = append(items, &domain.WorkItem{
			ID: fmt.Sprintf("wi_beta%d", i), InstanceID: "ins_beta", Title: "beta newer",
			CurrentStepID: "stp_df_in_progress", Priority: domain.PriorityNormal, UpdatedAt: base.Add(time.Duration(i) * time.Minute),
		})
	}
	for _, w := range items {
		w.CreatedAt = w.UpdatedAt
		if err := store.CreateWorkItem(ctx, w); err != nil {
			t.Fatal(err)
		}
	}
	return store
}

type searchResult struct {
	ID            string    `json:"id"`
	Title         string    `json:"title"`
	InstanceID    string    `json:"instance_id"`
	InstanceName  string    `json:"instance_name"`
	ProjectID     *string   `json:"project_id"`
	CurrentStepID string    `json:"current_step_id"`
	Status        string    `json:"status"`
	Tone          string    `json:"tone"`
	Priority      string    `json:"priority"`
	URL           string    `json:"url"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// getItems calls GET /v1/items?query as username ("" for no identity), with
// policyJSON governing access when non-empty.
func getItems(t *testing.T, store domain.Store, policyJSON, username, query string) (int, []searchResult) {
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
	registerWorkItemSearchRoutes(humago.New(mux, huma.DefaultConfig("test", "1")), store, nil, authz)

	req := httptest.NewRequest(http.MethodGet, "/v1/items?"+query, nil)
	if username != "" {
		req = req.WithContext(flowauth.ContextWithIdentity(req.Context(),
			flowauth.Identity{Subject: username, Username: username, AuthMethod: "oidc"}))
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	var out struct {
		Items []searchResult `json:"items"`
		Total *int           `json:"total"`
	}
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode %s: %v", rec.Body, err)
		}
		if out.Total == nil || (out.Items == nil && *out.Total != 0) {
			t.Fatalf("total or items missing in %s", rec.Body)
		}
	}
	return rec.Code, out.Items
}

func ids(items []searchResult) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.ID)
	}
	return out
}

func TestSearchWorkItems_Enrichment(t *testing.T) {
	store := seedSearchStore(t)
	status, items := getItems(t, store, "", "alice", "q=wi_alpha")
	if status != http.StatusOK || len(items) != 1 {
		t.Fatalf("status=%d items=%+v", status, items)
	}
	got := items[0]
	if got.ID != "wi_alpha" || got.Title != "alpha item" || got.InstanceID != "ins_alpha" ||
		got.InstanceName != "alpha-sdlc" || got.ProjectID == nil || *got.ProjectID != "prj_alpha" ||
		got.CurrentStepID != "stp_df_in_progress" || got.Status != "In Progress / Combine Scratchpad" ||
		got.Tone != "info" || got.Priority != "normal" || got.UpdatedAt.IsZero() ||
		got.URL != "/flow/work-items/wi_alpha?project_id=prj_alpha" {
		t.Errorf("item = %+v", got)
	}

	// An unbound instance has no project_id and a URL without one.
	_, items = getItems(t, store, "", "alice", "q=free")
	if len(items) != 1 {
		t.Fatalf("items = %+v", items)
	}
	got = items[0]
	if got.ProjectID != nil || got.URL != "/flow/work-items/wi_free" || got.InstanceName != "free-sdlc" ||
		got.Status != "Done" || got.Tone != "success" || got.Priority != "low" {
		t.Errorf("unbound item = %+v", got)
	}
}

func TestSearchWorkItems_ViewerScoping(t *testing.T) {
	store := seedSearchStore(t)
	for _, tc := range []struct {
		user, query string
		want        []string
	}{
		// The five newer beta items must not crowd alice's item out of the limit.
		{"alice", "limit=1", []string{"wi_alpha"}},
		{"alice", "", []string{"wi_alpha"}},
		{"bob", "limit=2", []string{"wi_beta4", "wi_beta3"}},
		{"bob", "q=item", []string{"wi_beta"}},
		// Only "*" rules match an unbound instance.
		{"root", "q=item", []string{"wi_free", "wi_alpha", "wi_beta"}},
		{"mallory", "", []string{}},
		{"alice", "project_id=prj_alpha", []string{"wi_alpha"}},
		{"alice", "project_id=prj_beta", []string{}},
		{"alice", "instance_id=ins_beta", []string{}},
		{"alice", "instance_id=ins_alpha&project_id=prj_beta", []string{}},
		{"alice", "project_id=prj_nope", []string{}},
		{"alice", "instance_id=ins_nope", []string{}},
		{"root", "instance_id=free", []string{"wi_free"}},
		{"root", "instance_id=ins_free&q=alpha", []string{}},
		{"alice", "instance_id=free", []string{}},
	} {
		status, items := getItems(t, store, searchPolicy, tc.user, tc.query)
		if status != http.StatusOK {
			t.Errorf("%s %q: status=%d", tc.user, tc.query, status)
			continue
		}
		got := ids(items)
		// wi_alpha and wi_beta are created within the same instant, so
		// compare root's results as a set.
		if tc.user == "root" {
			slices.Sort(got)
			slices.Sort(tc.want)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s %q: got %v, want %v", tc.user, tc.query, got, tc.want)
		}
	}
}

func TestSearchWorkItems_ProjectKey(t *testing.T) {
	store := seedSearchStore(t)
	ctx := context.Background()
	if err := store.CreateProject(ctx, &domain.Project{
		ID: "prj_gamma", Key: "gam", Name: "gamma", ChannelName: "#gamma", VocabularyID: "voc_test",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateInstance(ctx, &domain.WorkflowInstance{
		ID: "ins_gamma", TemplateID: workflow.BuiltinDualForgeSDLCTemplateID, TemplateVersion: 1,
		TeamID: "tm_1", ProjectID: "prj_gamma", Name: "gamma-sdlc", Status: domain.InstanceStatusActive,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateWorkItem(ctx, &domain.WorkItem{
		ID: "wi_gamma", InstanceID: "ins_gamma", Title: "gamma item",
		CurrentStepID: "stp_df_in_progress", Priority: domain.PriorityNormal,
	}); err != nil {
		t.Fatal(err)
	}
	for user, want := range map[string][]string{"root": {"wi_gamma"}, "alice": {}} {
		_, items := getItems(t, store, searchPolicy, user, "project_id="+url.QueryEscape("gam"))
		if !slices.Equal(ids(items), want) {
			t.Errorf("%s by key: got %v, want %v", user, ids(items), want)
		}
	}
}

func TestSearchWorkItems_RequiresIdentity(t *testing.T) {
	store := seedSearchStore(t)
	if status, _ := getItems(t, store, searchPolicy, "", ""); status != http.StatusForbidden {
		t.Errorf("anonymous status = %d, want 403", status)
	}
}

func TestSearchWorkItems_NUL(t *testing.T) {
	store := seedSearchStore(t)
	for _, q := range []string{"q=%00", "q=wi_alpha%00", "project_id=%00", "instance_id=%00"} {
		if status, items := getItems(t, store, "", "alice", q); status != http.StatusOK || len(items) != 0 {
			t.Errorf("%s: status=%d items=%v", q, status, ids(items))
		}
	}
}

func TestSearchWorkItems_Limit(t *testing.T) {
	store := seedSearchStore(t)
	ctx := context.Background()
	for i := range 20 {
		if err := store.CreateWorkItem(ctx, &domain.WorkItem{
			ID: fmt.Sprintf("wi_many%02d", i), InstanceID: "ins_alpha", Title: "many",
			CurrentStepID: "stp_df_triage", Priority: domain.PriorityNormal,
		}); err != nil {
			t.Fatal(err)
		}
	}
	for q, want := range map[string]int{"": 15, "limit=1": 1, "limit=50": 28, "q=many&limit=3": 3} {
		if status, items := getItems(t, store, "", "alice", q); status != http.StatusOK || len(items) != want {
			t.Errorf("%q: status=%d len=%d, want %d", q, status, len(items), want)
		}
	}
	for _, q := range []string{"limit=0", "limit=201", "limit=-1", "limit=x"} {
		if status, _ := getItems(t, store, "", "alice", q); status != http.StatusUnprocessableEntity {
			t.Errorf("%q: status=%d, want 422", q, status)
		}
	}
}

// countingStore counts the per-item lookups enrichment could repeat.
type countingStore struct {
	domain.Store
	instances, templates int
}

func (c *countingStore) GetInstance(ctx context.Context, id string) (*domain.WorkflowInstance, error) {
	c.instances++
	return c.Store.GetInstance(ctx, id)
}

func (c *countingStore) GetTemplate(ctx context.Context, id string) (*domain.WorkflowTemplate, error) {
	c.templates++
	return c.Store.GetTemplate(ctx, id)
}

func TestSearchWorkItems_NoNPlusOne(t *testing.T) {
	store := &countingStore{Store: seedSearchStore(t)}
	status, items := getItems(t, store, "", "alice", "limit=50")
	if status != http.StatusOK || len(items) != 8 {
		t.Fatalf("status=%d items=%v", status, ids(items))
	}
	// All instances share one template; instances come from ListInstances.
	if store.instances != 0 || store.templates != 1 {
		t.Errorf("GetInstance=%d GetTemplate=%d, want 0 and 1", store.instances, store.templates)
	}
}
