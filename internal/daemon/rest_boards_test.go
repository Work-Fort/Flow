// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/policy"
)

func boardTemplate(id string, inProgressKey string) *domain.WorkflowTemplate {
	step := func(key, name string, typ domain.StepType, pos int) domain.Step {
		return domain.Step{ID: id + "_" + key, TemplateID: id, Key: key, Name: name, Type: typ, Position: pos}
	}
	tr := func(from, to string) domain.Transition {
		return domain.Transition{ID: id + "_" + from + "_" + to, TemplateID: id, Key: from + "_" + to, Name: to, FromStepID: id + "_" + from, ToStepID: id + "_" + to}
	}
	return &domain.WorkflowTemplate{
		ID: id, Name: id, Version: 1,
		// Stored out of order: positions decide.
		Steps: []domain.Step{
			step("declined", "Declined or Superseded", domain.StepTypeTask, 4),
			step("requested", "Requested", domain.StepTypeTask, 0),
			step("approval", "Needs Approval", domain.StepTypeGate, 1),
			step(inProgressKey, "Working", domain.StepTypeTask, 2),
			step("done", "Done", domain.StepTypeTask, 3),
		},
		Transitions: []domain.Transition{
			tr("requested", "approval"), tr("approval", inProgressKey), tr(inProgressKey, "done"), tr("approval", "declined"),
		},
	}
}

func TestListBoards(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(store.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc_sdlc", Name: "sdlc"}))
	for _, p := range []struct{ id, name string }{{"prj_infra", "infra"}, {"prj_app", "app"}} {
		must(store.CreateProject(ctx, &domain.Project{ID: p.id, Name: p.name, ChannelName: "#" + p.name, VocabularyID: "voc_sdlc"}))
	}
	must(store.CreateTemplate(ctx, boardTemplate("tpl_a", "in_progress")))
	must(store.CreateTemplate(ctx, boardTemplate("tpl_b", "working")))
	for _, in := range []struct {
		id, key, name, project, template string
		status                           domain.InstanceStatus
	}{
		{"ins_mig", "cluster-migration", "Cluster Migration", "prj_infra", "tpl_a", domain.InstanceStatusActive},
		{"ins_ops", "ops", "another ops", "prj_infra", "tpl_b", domain.InstanceStatusActive},
		{"ins_old", "old", "Old", "prj_infra", "tpl_a", domain.InstanceStatusArchived},
		{"ins_app", "app", "App", "prj_app", "tpl_a", domain.InstanceStatusActive},
		{"ins_unbound", "unbound", "Unbound", "", "tpl_a", domain.InstanceStatusActive},
	} {
		must(store.CreateInstance(ctx, &domain.WorkflowInstance{
			ID: in.id, Key: in.key, TemplateID: in.template, TemplateVersion: 1, TeamID: "t", Name: in.name, ProjectID: in.project, Status: in.status,
		}))
	}
	last := time.Date(2026, 5, 1, 8, 0, 0, 0, time.UTC)
	for i, w := range []struct{ instance, step string }{
		{"ins_mig", "tpl_a_requested"},
		{"ins_mig", "tpl_a_approval"},
		{"ins_mig", "tpl_a_in_progress"},
		{"ins_mig", "tpl_a_done"},
		{"ins_mig", "tpl_a_done"},
		{"ins_mig", "tpl_a_declined"},
		{"ins_ops", "tpl_b_requested"},
		{"ins_ops", "tpl_b_approval"},
		{"ins_ops", "tpl_b_working"},
		{"ins_unbound", "tpl_a_requested"},
	} {
		at := last.Add(-time.Duration(i) * time.Hour)
		must(store.CreateWorkItem(ctx, &domain.WorkItem{
			ID: "wi_" + string(rune('a'+i)), InstanceID: w.instance, Title: "title " + string(rune('a'+i)), CurrentStepID: w.step,
			Priority: domain.PriorityNormal, CreatedAt: at, UpdatedAt: at,
		}))
	}

	// wi_a waits for open items of its own, another readable and an
	// unreadable board, and for a done one; wi_b only for the unreadable one.
	// wi_c's blocker is done, and wi_e is done itself.
	for _, l := range [][2]string{
		{"wi_a", "wi_c"}, {"wi_a", "wi_g"}, {"wi_a", "wi_j"}, {"wi_a", "wi_d"}, {"wi_b", "wi_j"}, {"wi_c", "wi_d"}, {"wi_e", "wi_c"},
	} {
		must(store.LinkWorkItems(ctx, &domain.ExternalLink{
			WorkItemID: l[0], Adapter: domain.RuleLinkAdapter, ServiceType: domain.LinkTypeBlockedBy, ExternalID: l[1],
		}))
	}
	agent := "agent-1"
	_, err = store.PatchWorkItem(ctx, "wi_h", &domain.WorkItemPatch{AssignedAgentID: &agent})
	must(err)

	keys := map[string]string{}
	for _, who := range []string{"admin", "infra", "inst-only"} {
		plain, id, hash, err := flowauth.GenerateKey()
		must(err)
		must(store.CreateAPIKey(ctx, &domain.APIKey{ID: id, Name: who, Principal: who, KeyHash: hash}))
		keys[who] = plain
	}
	polPath := filepath.Join(t.TempDir(), "permissions.hujson")
	must(os.WriteFile(polPath, []byte(`{"flow": [
		{"project": "*", "principals": ["admin"], "capabilities": ["work_item:read"]},
		{"project": "infra", "principals": ["infra"], "capabilities": ["work_item:read"]},
		{"project": "*", "principals": ["inst-only"], "capabilities": ["instance:read"]},
	]}`), 0o600))
	pol, err := policy.NewReloader(ctx, polPath, time.Minute)
	must(err)
	defer pol.Close()
	srv, _ := NewServer(ServerConfig{Evaluators: evaluators.New(), Store: store, Policy: pol, Health: NewHealthService()})

	get := func(who, query string) []boardSummary {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/v1/boards"+query, nil)
		req.Header.Set("Authorization", "Bearer "+keys[who])
		rr := httptest.NewRecorder()
		srv.Handler.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("%s %s = %d %s", who, query, rr.Code, rr.Body)
		}
		var out []boardSummary
		must(json.Unmarshal(rr.Body.Bytes(), &out))
		if out == nil {
			t.Fatalf("%s %s: body %s, want a list", who, query, rr.Body)
		}
		return out
	}

	for _, c := range []struct {
		who, query string
		want       []string
	}{
		// By project name (none first), then board name without case.
		{"admin", "", []string{"ins_unbound", "ins_app", "ins_ops", "ins_mig"}},
		{"infra", "", []string{"ins_ops", "ins_mig"}},
		{"inst-only", "", []string{}},
		{"infra", "?instance_id=ins_mig", []string{"ins_mig"}},
		{"infra", "?instance_id=cluster-migration", []string{"ins_mig"}},
		{"infra", "?instance_id=ins_old", []string{"ins_old"}},
		{"infra", "?instance_id=ins_app", []string{}},
		{"infra", "?instance_id=nope", []string{}},
		{"infra", "?instance_id=" + url.QueryEscape("a\x00b"), []string{}},
	} {
		ids := []string{}
		for _, b := range get(c.who, c.query) {
			ids = append(ids, b.InstanceID)
		}
		if !reflect.DeepEqual(ids, c.want) {
			t.Errorf("%s %s = %v, want %v", c.who, c.query, ids, c.want)
		}
	}

	mig := get("infra", "?instance_id=ins_mig")[0]
	if mig.Done != 2 || mig.Total != 5 || mig.InProgress != 1 || mig.Excluded != 1 ||
		mig.Name != "Cluster Migration" || mig.ProjectName != "infra" || !mig.UpdatedAt.Equal(last) {
		t.Errorf("cluster migration = %+v", mig)
	}
	wantSteps := []boardStep{
		{"tpl_a_requested", "requested", "Requested", "task", boardPhaseOpen, 1},
		{"tpl_a_approval", "approval", "Needs Approval", "gate", boardPhaseOpen, 1},
		{"tpl_a_in_progress", "in_progress", "Working", "task", boardPhaseInProgress, 1},
		{"tpl_a_done", "done", "Done", "task", boardPhaseDone, 2},
		{"tpl_a_declined", "declined", "Declined or Superseded", "task", boardPhaseExcluded, 1},
	}
	if !reflect.DeepEqual(mig.Steps, wantSteps) {
		t.Errorf("steps = %+v, want %+v", mig.Steps, wantSteps)
	}
	// The unreadable blocker is neither named nor counted.
	wantOverview := &boardOverview{
		Blocked: []boardBlockedItem{
			{"wi_a", "title a", "tpl_a_requested", []boardBlocker{{"wi_g", "title g", "ins_ops"}, {"wi_c", "title c", "ins_mig"}}, true},
			{"wi_b", "title b", "tpl_a_approval", []boardBlocker{}, true},
		},
		Active: []boardActiveItem{{"wi_c", "title c", "tpl_a_in_progress", ""}},
	}
	if !reflect.DeepEqual(mig.Overview, wantOverview) {
		t.Errorf("overview = %+v, want %+v", mig.Overview, wantOverview)
	}
	if all := get("admin", "?instance_id=ins_mig")[0].Overview.Blocked; all[1].HiddenBlocker ||
		!reflect.DeepEqual(all[1].Blockers, []boardBlocker{{"wi_j", "title j", "ins_unbound"}}) {
		t.Errorf("admin's blocked items = %+v", all)
	}
	ops := get("infra", "?instance_id=ins_ops")[0].Overview
	if want := []boardActiveItem{{"wi_h", "title h", "tpl_b_approval", agent}, {"wi_i", "title i", "tpl_b_working", ""}}; !reflect.DeepEqual(ops.Active, want) {
		t.Errorf("ops active = %+v, want %+v", ops.Active, want)
	}
	if ops.Blocked == nil || len(ops.Blocked) != 0 {
		t.Errorf("ops blocked = %+v, want an empty list", ops.Blocked)
	}
	for _, b := range get("infra", "") {
		if b.Overview != nil {
			t.Errorf("%s: overview in the list of boards", b.InstanceID)
		}
	}
	// Without an in_progress step, every started open item is in progress.
	if ops := get("infra", "?instance_id=ins_ops")[0]; ops.InProgress != 2 || ops.Total != 3 || ops.Done != 0 {
		t.Errorf("ops = %+v", ops)
	}
	// Without items: zero counts for all steps, and the instance's own time.
	if app := get("admin", "?instance_id=ins_app")[0]; app.Total != 0 || len(app.Steps) != 5 || app.UpdatedAt.IsZero() {
		t.Errorf("app = %+v", app)
	}

	rr := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/v1/boards", nil))
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("unauthenticated = %d, want 401", rr.Code)
	}
}
