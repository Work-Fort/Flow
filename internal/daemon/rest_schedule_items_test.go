// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/schedules"
	"github.com/Work-Fort/Flow/internal/workflow"
)

const scheduleItemsPolicy = `{"flow": [
	{"project": "*", "principals": ["boss"], "capabilities": ["*"]},
	{"project": "*", "principals": ["sched"], "capabilities": ["schedule:write", "schedule:read"]},
	{"project": "*", "principals": ["items"], "capabilities": ["work_item:write", "work_item:read"]},
	{"project": "*", "principals": ["both"], "capabilities": ["schedule:write", "schedule:read", "work_item:write", "work_item:read"]},
	{"project": "alpha", "principals": ["scoped-a"], "capabilities": ["schedule:write", "schedule:read", "work_item:write", "work_item:read"]},
	{"project": "alpha", "principals": ["reader-a"], "capabilities": ["schedule:read"]},
	{"project": "beta", "principals": ["reader-b"], "capabilities": ["schedule:read"]},
	{"project": "alpha", "principals": ["own", "own-admin", "other"], "capabilities": ["instance:write", "work_item:write"]},
	{"project": "alpha", "principals": ["own-items"], "capabilities": ["work_item:write"]},
	{"project": "alpha", "principals": ["own-inst"], "capabilities": ["instance:write"]},
	{"project": "alpha", "principals": ["star-a"], "capabilities": ["*"]},
	{"project": "beta", "principals": ["own"], "capabilities": ["work_item:write"]},
	{"project": "*", "principals": ["own-admin"], "capabilities": ["policy:operate"]}
]}`

// newScheduleItemsEnv serves schedules, templates, work items and approvals,
// with a template todo -> review (gate) -> scheduled (timed_wake on
// publish_at) -> done in instance "ins".
func newScheduleItemsEnv(t *testing.T) *schedulesEnv {
	t.Helper()
	ctx := context.Background()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	path := filepath.Join(t.TempDir(), "permissions.hujson")
	if err := os.WriteFile(path, []byte(scheduleItemsPolicy), 0o600); err != nil {
		t.Fatal(err)
	}
	pol, err := policy.NewReloader(ctx, path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pol.Close)
	wf := workflow.New(store, nil, evaluators.New())
	svc := schedules.New(schedules.Config{Evaluators: evaluators.New(), Store: store, Items: scheduleWorkItems{Store: store, svc: wf}})
	authz := NewAuthzService(store, pol)
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("test", "1"))
	registerScheduleRoutes(api, mux, svc, authz, 50*time.Millisecond)
	registerTemplateRoutes(api, store, wf, authz)
	registerWorkItemRoutes(api, store, wf, authz)
	registerApprovalRoutes(api, store, wf, authz)
	registerTransitionRoutes(api, wf, authz)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user := r.Header.Get("X-Test-User"); user != "" {
			r = r.WithContext(flowauth.ContextWithIdentity(r.Context(), flowauth.Identity{Subject: user, Username: user, AuthMethod: "key"}))
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(svc.Hub().Close)

	tmpl := &domain.WorkflowTemplate{ID: "tpl", Name: "tpl",
		Steps: []domain.Step{
			{ID: "stp_todo", TemplateID: "tpl", Key: "todo", Name: "Todo", Type: domain.StepTypeTask, Position: 0},
			{ID: "stp_review", TemplateID: "tpl", Key: "review", Name: "Review", Type: domain.StepTypeGate, Position: 1,
				Approval: &domain.ApprovalConfig{Mode: domain.ApprovalModeAny, RequiredApprovers: 1}},
			{ID: "stp_sched", TemplateID: "tpl", Key: "scheduled", Name: "Scheduled", Type: domain.StepTypeTask, Position: 2},
			{ID: "stp_done", TemplateID: "tpl", Key: "done", Name: "Done", Type: domain.StepTypeTask, Position: 3},
		},
		Transitions: []domain.Transition{
			{ID: "trn_review", TemplateID: "tpl", Key: "review", Name: "Review", FromStepID: "stp_todo", ToStepID: "stp_review"},
			{ID: "trn_approved", TemplateID: "tpl", Key: "approved", Name: "Approved", FromStepID: "stp_review", ToStepID: "stp_sched"},
			{ID: "trn_publish", TemplateID: "tpl", Key: "publish", Name: "Publish", FromStepID: "stp_sched", ToStepID: "stp_done"},
		},
	}
	if err := store.CreateTemplate(ctx, tmpl); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins", TemplateID: "tpl", Name: "ins"}); err != nil {
		t.Fatal(err)
	}
	return &schedulesEnv{t: t, srv: srv, svc: svc, store: store}
}

func TestScheduleWorkItemRoutes(t *testing.T) {
	e := newScheduleItemsEnv(t)
	run := obj{"agent_id": "agent-x", "cron_expr": "0 9 * * 1-5",
		"work_item": obj{"instance_id": "ins", "title": "Standup {{date}}", "priority": "high", "skip_if_open": true, "fields": obj{"k": "v"}}}

	// Creating items takes schedule:write and work_item:write.
	e.do("sched", 403, "POST", "/v1/schedules", run)
	e.do("items", 403, "POST", "/v1/schedules", run)
	created := e.do("both", 201, "POST", "/v1/schedules", run)
	wi, _ := created["work_item"].(map[string]any)
	if wi["title"] != "Standup {{date}}" || wi["skip_if_open"] != true || wi["priority"] != "high" {
		t.Fatalf("created = %v", created)
	}
	id := created["id"].(string)
	e.do("both", 400, "POST", "/v1/schedules", obj{"agent_id": "agent-x", "interval": "1h", "work_item": obj{"instance_id": "ins_none", "title": "t"}})
	e.do("both", 422, "POST", "/v1/schedules", obj{"agent_id": "agent-x", "interval": "1h", "work_item": obj{"instance_id": "ins"}})

	// Updates: those without work_item:write may not touch it.
	e.do("sched", 403, "PATCH", "/v1/schedules/"+id, obj{"prompt": "p"})
	if out := e.do("both", 200, "PATCH", "/v1/schedules/"+id, obj{"clear_work_item": true}); out["work_item"] != nil {
		t.Fatalf("cleared = %v", out)
	}
	e.do("sched", 200, "PATCH", "/v1/schedules/"+id, obj{"prompt": "p"})
	e.do("sched", 403, "PATCH", "/v1/schedules/"+id, obj{"work_item": obj{"instance_id": "ins", "title": "t"}})

	// Bound schedules, listed by item.
	item := e.do("boss", 201, "POST", "/v1/instances/ins/items", obj{"title": "post", "assigned_agent_id": "agent-p"})
	itemID := item["id"].(string)
	at := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	bind := obj{"agent_id": "agent-p", "run_at": at, "work_item_id": itemID, "only_in_step_id": "stp_todo"}
	e.do("sched", 403, "POST", "/v1/schedules", bind)
	bound := e.do("both", 201, "POST", "/v1/schedules", bind)
	if bound["work_item_id"] != itemID || bound["only_in_step_id"] != "stp_todo" || bound["instance_id"] != "ins" {
		t.Fatalf("bound = %v", bound)
	}
	e.do("both", 400, "POST", "/v1/schedules", obj{"agent_id": "agent-p", "run_at": at, "work_item_id": itemID, "only_in_step_id": "stp_x"})
	if got := listIDs(e.do("both", 200, "GET", "/v1/schedules?work_item_id="+itemID, nil)); len(got) != 1 || got[0] != bound["id"] {
		t.Fatalf("schedules of the item = %v", got)
	}
	// Leaving the step cancels it.
	e.do("boss", 200, "POST", "/v1/items/"+itemID+"/transition", obj{"transition_id": "trn_review"})
	if got := e.do("both", 200, "GET", "/v1/schedules/"+bound["id"].(string), nil); got["enabled"] != false {
		t.Fatalf("after leaving the step = %v", got)
	}
}

func TestTimedWakeRoutes(t *testing.T) {
	e := newScheduleItemsEnv(t)
	steps := func(tw obj) obj {
		return obj{"steps": []obj{
			{"id": "stp_todo", "key": "todo", "name": "Todo", "type": "task", "position": 0},
			{"id": "stp_review", "key": "review", "name": "Review", "type": "gate", "position": 1,
				"approval": obj{"mode": "any", "required_approvers": 1, "approver_role_id": ""}},
			{"id": "stp_sched", "key": "scheduled", "name": "Scheduled", "type": "task", "position": 2, "timed_wake": tw},
			{"id": "stp_done", "key": "done", "name": "Done", "type": "task", "position": 3},
		}}
	}
	e.do("boss", 422, "PATCH", "/v1/templates/tpl", steps(obj{"at_field": "publish_at", "default_time_utc": "2pm"}))
	e.do("boss", 422, "PATCH", "/v1/templates/tpl", steps(obj{"at_field": ""}))
	tpl := e.do("boss", 200, "PATCH", "/v1/templates/tpl", steps(obj{"at_field": "publish_at", "default_time_utc": "14:00"}))
	tw := tpl["steps"].([]any)[2].(map[string]any)["timed_wake"].(map[string]any)
	if tw["at_field"] != "publish_at" || tw["default_time_utc"] != "14:00" {
		t.Fatalf("timed_wake = %v", tw)
	}

	item := e.do("boss", 201, "POST", "/v1/instances/ins/items", obj{"title": "post", "assigned_agent_id": "agent-p"})
	itemID := item["id"].(string)
	e.do("boss", 200, "POST", "/v1/items/"+itemID+"/transition", obj{"transition_id": "trn_review"})
	e.do("boss", 422, "POST", "/v1/items/"+itemID+"/approve", obj{"commit": "abc", "fields_patch": obj{"publish_at": "2026-12-20"}})
	e.do("boss", 400, "POST", "/v1/items/"+itemID+"/approve", obj{"fields_patch": obj{"publish_at": "soon"}})
	approved := e.do("boss", 200, "POST", "/v1/items/"+itemID+"/approve", obj{"fields_patch": obj{"publish_at": "2026-12-20"}})
	if approved["current_step_id"] != "stp_sched" {
		t.Fatalf("approved = %v", approved)
	}
	list := e.do("boss", 200, "GET", "/v1/schedules?work_item_id="+itemID, nil)["schedules"].([]any)
	if len(list) != 1 {
		t.Fatalf("schedules = %v", list)
	}
	sc := list[0].(map[string]any)
	if sc["run_at"] != "2026-12-20T14:00:00Z" || sc["agent_id"] != "agent-p" || sc["enabled"] != true || sc["only_in_step_id"] != "stp_sched" {
		t.Fatalf("armed = %v", sc)
	}
	// PATCH reschedules, and refuses what the timed wake cannot read.
	e.do("boss", 422, "PATCH", "/v1/items/"+itemID, obj{"fields_patch": obj{"publish_at": "20.12.2026"}})
	e.do("boss", 200, "PATCH", "/v1/items/"+itemID, obj{"fields_patch": obj{"publish_at": "2026-12-22T08:00:00Z"}})
	if got := e.do("boss", 200, "GET", "/v1/schedules/"+sc["id"].(string), nil); got["run_at"] != "2026-12-22T08:00:00Z" {
		t.Fatalf("rescheduled = %v", got)
	}
	e.do("boss", 200, "PATCH", "/v1/items/"+itemID, obj{"fields_patch": obj{"publish_at": nil}})
	if got := e.do("boss", 200, "GET", "/v1/schedules/"+sc["id"].(string), nil); got["enabled"] != false {
		t.Fatalf("after clearing = %v", got)
	}
	// Restoring the same time arms the cancelled wake again.
	e.do("boss", 200, "PATCH", "/v1/items/"+itemID, obj{"fields_patch": obj{"publish_at": "2026-12-22T08:00:00Z"}})
	if got := e.do("boss", 200, "GET", "/v1/schedules/"+sc["id"].(string), nil); got["enabled"] != true || got["next_run_at"] != "2026-12-22T08:00:00Z" {
		t.Fatalf("after restoring = %v", got)
	}
}

// addScopedProjects adds projects alpha (instance ins_a) and beta (ins_b),
// both on template tpl.
func addScopedProjects(t *testing.T, e *schedulesEnv) {
	t.Helper()
	ctx := context.Background()
	if err := e.store.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc_sdlc", Name: "sdlc"}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []struct{ prj, name, ins string }{{"prj_a", "alpha", "ins_a"}, {"prj_b", "beta", "ins_b"}} {
		if err := e.store.CreateProject(ctx, &domain.Project{ID: p.prj, Name: p.name, ChannelName: "#" + p.name, VocabularyID: "voc_sdlc"}); err != nil {
			t.Fatal(err)
		}
		if err := e.store.CreateInstance(ctx, &domain.WorkflowInstance{ID: p.ins, TemplateID: "tpl", Name: p.ins, ProjectID: p.prj}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestScheduleWorkItemProjectScope(t *testing.T) {
	e := newScheduleItemsEnv(t)
	addScopedProjects(t, e)
	run := func(extra obj) obj {
		body := obj{"agent_id": "agent-x", "interval": "1h", "work_item": obj{"instance_id": "ins_a", "title": "t"}}
		for k, v := range extra {
			body[k] = v
		}
		return body
	}

	// work_item.instance_id in alpha does not carry the schedule into beta.
	e.do("scoped-a", 403, "POST", "/v1/schedules", run(obj{"project_id": "prj_b"}))
	e.do("scoped-a", 403, "POST", "/v1/schedules", run(obj{"instance_id": "ins_b"}))
	e.do("both", 201, "POST", "/v1/schedules", run(obj{"project_id": "prj_b"}))
	created := e.do("scoped-a", 201, "POST", "/v1/schedules", run(nil))
	id := created["id"].(string)
	e.do("scoped-a", 403, "PATCH", "/v1/schedules/"+id, obj{"project_id": "prj_b"})

	// A schedule named only by its work item target is read in that project.
	e.do("reader-a", 200, "GET", "/v1/schedules/"+id, nil)
	e.do("reader-b", 404, "GET", "/v1/schedules/"+id, nil)
	if got := listIDs(e.do("reader-a", 200, "GET", "/v1/schedules", nil)); len(got) != 1 || got[0] != id {
		t.Fatalf("reader-a sees %v", got)
	}
}

func TestTimedWakeScheduleProject(t *testing.T) {
	e := newScheduleItemsEnv(t)
	addScopedProjects(t, e)
	e.do("boss", 200, "PATCH", "/v1/templates/tpl", obj{"steps": []obj{
		{"id": "stp_todo", "key": "todo", "name": "Todo", "type": "task", "position": 0},
		{"id": "stp_review", "key": "review", "name": "Review", "type": "gate", "position": 1,
			"approval": obj{"mode": "any", "required_approvers": 1, "approver_role_id": ""}},
		{"id": "stp_sched", "key": "scheduled", "name": "Scheduled", "type": "task", "position": 2,
			"timed_wake": obj{"at_field": "publish_at"}},
		{"id": "stp_done", "key": "done", "name": "Done", "type": "task", "position": 3},
	}})
	item := e.do("boss", 201, "POST", "/v1/instances/ins_a/items", obj{"title": "post", "assigned_agent_id": "agent-p"})
	itemID := item["id"].(string)
	e.do("boss", 200, "POST", "/v1/items/"+itemID+"/transition", obj{"transition_id": "trn_review"})
	e.do("boss", 200, "POST", "/v1/items/"+itemID+"/approve", obj{"fields_patch": obj{"publish_at": "2026-12-20T14:00:00Z"}})
	list := e.do("boss", 200, "GET", "/v1/schedules?project_id=prj_a", nil)["schedules"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["work_item_id"] != itemID {
		t.Fatalf("schedules of prj_a = %v", list)
	}
}

// Without schedule:write, instance:write and work_item:write let a caller
// manage its own schedules that create work items, within limits.
func TestOwnWorkItemSchedules(t *testing.T) {
	e := newScheduleItemsEnv(t)
	addScopedProjects(t, e)
	ctx := context.Background()
	for _, in := range []*domain.WorkflowInstance{
		{ID: "ins_prot", TemplateID: "tpl", Name: "prot", ProjectID: "prj_a", Protected: true},
		{ID: "ins_a2", TemplateID: "tpl", Name: "a2", ProjectID: "prj_a"},
	} {
		if err := e.store.CreateInstance(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	body := func(extra obj) obj {
		b := obj{"cron_expr": "0 9 * * *", "work_item": obj{"instance_id": "ins_a", "title": "t", "skip_if_open": true}}
		for k, v := range extra {
			if v == nil {
				delete(b, k)
			} else {
				b[k] = v
			}
		}
		return b
	}
	at := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	const path = "/v1/schedules"

	for name, extra := range map[string]obj{
		"cron":          {},
		"run_at":        {"cron_expr": nil, "run_at": at},
		"one minute":    {"cron_expr": nil, "interval": "1m"},
		"own agent":     {"agent_id": "own"},
		"with instance": {"instance_id": "ins_a2", "project_id": "prj_a"},
		"by instance":   {"instance_id": "ins_a", "work_item": obj{"title": "t"}},
	} {
		t.Run("allowed "+name, func(t *testing.T) {
			c := *e
			c.t = t
			id := c.do("own", 201, "POST", path, body(extra))["id"].(string)
			c.do("own", 200, "PATCH", path+"/"+id, obj{"interval": "90s", "work_item": obj{"instance_id": "ins_a", "title": "new"}})
			c.do("own", 204, "DELETE", path+"/"+id, nil)
		})
	}

	for _, user := range []string{"own-items", "own-inst", "star-none"} {
		e.do(user, 403, "POST", path, body(nil))
	}
	item := e.do("boss", 201, "POST", "/v1/instances/ins_a/items", obj{"title": "post"})["id"].(string)
	mine := e.do("own", 201, "POST", path, body(nil))["id"].(string)
	// Each of these is refused in a new schedule and as a change of one.
	for name, extra := range map[string]obj{
		"another agent":           {"agent_id": "other"},
		"webhook":                 {"target": "https://hooks.example/x"},
		"bound to an item":        {"work_item_id": item},
		"under a minute":          {"cron_expr": nil, "interval": "59s"},
		"protected target":        {"work_item": obj{"instance_id": "ins_prot", "title": "t"}},
		"protected, spaces":       {"work_item": obj{"instance_id": " ins_prot ", "title": "t"}},
		"protected instance_id":   {"instance_id": "ins_prot"},
		"protected by default":    {"instance_id": "ins_prot", "work_item": obj{"title": "t"}},
		"no instance:write":       {"work_item": obj{"instance_id": "ins_b", "title": "t"}},
		"instance_id elsewhere":   {"instance_id": "ins_b"},
		"project_id elsewhere":    {"project_id": "prj_b"},
		"project hides instance":  {"project_id": "prj_a", "instance_id": "ins_b"},
		"target without projects": {"work_item": obj{"instance_id": "ins", "title": "t"}},
	} {
		t.Run("refused "+name, func(t *testing.T) {
			c := *e
			c.t = t
			c.do("own", 403, "POST", path, body(extra))
			patch := obj{}
			for k, v := range extra {
				if v != nil {
					patch[k] = v
				}
			}
			c.do("own", 403, "PATCH", path+"/"+mine, patch)
		})
	}
	if got := e.do("own", 200, "GET", path+"/"+mine, nil); got["cron_expr"] != "0 9 * * *" || got["agent_id"] != "own" {
		t.Fatalf("after refused changes = %v", got)
	}

	// Others see nothing of it, and a schedule outside the limits stays closed.
	e.do("other", 404, "DELETE", path+"/"+mine, nil)
	fast := e.do("boss", 201, "POST", path, body(obj{"agent_id": "own", "cron_expr": nil, "interval": "5s"}))["id"].(string)
	e.do("own", 403, "PATCH", path+"/"+fast, obj{"interval": "5m"})
	e.do("own", 403, "DELETE", path+"/"+fast, nil)

	// policy:operate lifts the protection, and the limits, since it includes schedule:write.
	e.do("own-admin", 201, "POST", path, body(obj{"work_item": obj{"instance_id": "ins_prot", "title": "t"}}))
	e.do("own-admin", 201, "POST", path, body(obj{"cron_expr": nil, "interval": "5s"}))

	// "*" on one project gives neither schedule:write nor agent:schedule.
	e.do("star-a", 201, "POST", path, body(nil))
	e.do("star-a", 403, "POST", path, body(obj{"agent_id": "other"}))
}

// The caller cannot name another requester where that decides who may approve.
func TestOwnWorkItemSchedules_Requester(t *testing.T) {
	e := newScheduleItemsEnv(t)
	addScopedProjects(t, e)
	ctx := context.Background()
	if err := e.store.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl_ns", Name: "ns", Steps: []domain.Step{
		{ID: "stp_ns", TemplateID: "tpl_ns", Key: "gate", Name: "Gate", Type: domain.StepTypeGate,
			Approval: &domain.ApprovalConfig{Mode: domain.ApprovalModeAny, RequiredApprovers: 1, NoSelfApproval: true}},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := e.store.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_ns", TemplateID: "tpl_ns", Name: "ns", ProjectID: "prj_a"}); err != nil {
		t.Fatal(err)
	}
	wi := obj{"instance_id": "ins_ns", "title": "t", "fields": obj{"requester": "other", "k": "v"}}
	check := func(got map[string]any) {
		t.Helper()
		f := got["work_item"].(map[string]any)["fields"].(map[string]any)
		if f["requester"] != "own" || f["on_behalf_of"] != "other" || f["k"] != "v" {
			t.Fatalf("fields = %v", f)
		}
	}
	created := e.do("own", 201, "POST", "/v1/schedules", obj{"interval": "1h", "work_item": wi})
	check(created)
	check(e.do("own", 200, "PATCH", "/v1/schedules/"+created["id"].(string), obj{"work_item": wi}))
}
