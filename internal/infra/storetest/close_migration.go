// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// RunCloseMigration checks migrations 016 and 082: an upgraded database ends up with the
// same dual-forge-sdlc template as a fresh one, and approving its publish gate
// still publishes. open opens the store, migrating it; db is the same database.
func RunCloseMigration(t *testing.T, db *sql.DB, open func(t *testing.T) domain.Store) {
	ctx := context.Background()
	exec := func(query string) {
		t.Helper()
		if _, err := db.Exec(query); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	// forget makes the next open run migration 016 and everything after it.
	forget := func() {
		t.Helper()
		for _, q := range ForgetObjectKeys {
			exec(UndoSQL(db, q))
		}
		for _, q := range ForgetMilestones {
			exec(UndoSQL(db, q))
		}
		exec(`DROP TABLE sent_back_commits`)
		exec(`DROP TABLE worker_logs`)
		exec(`DROP TABLE release_hook_deliveries`)
		exec(`DROP TABLE nexus_jobs`)
		exec(`DROP TABLE nexus_webhook_events`)
		exec(`DROP TABLE agent_wakes`)
		exec(`DROP TABLE schedules`)
		exec(`DROP TABLE local_settings`)
		exec(`DROP TABLE agent_providers`)
		exec(`DROP TABLE agent_network`)
		exec(`ALTER TABLE worker_spawn_queue DROP COLUMN waiting_for`)
		exec(`ALTER TABLE worker_spawn_queue DROP COLUMN keep_workspace`)
		exec(`ALTER TABLE worker_teardowns DROP COLUMN keep_workspace`)
		exec(`DELETE FROM goose_db_version WHERE version_id >= 16`)
	}
	template := func(s domain.Store) *domain.WorkflowTemplate {
		t.Helper()
		tmpl, err := s.GetTemplate(ctx, workflow.BuiltinDualForgeSDLCTemplateID)
		if err != nil {
			t.Fatal(err)
		}
		tmpl.CreatedAt, tmpl.UpdatedAt = time.Time{}, time.Time{}
		slices.SortFunc(tmpl.IntegrationHooks, func(a, b domain.IntegrationHook) int { return cmp.Compare(a.ID, b.ID) })
		return tmpl
	}
	marked := func(tmpl *domain.WorkflowTemplate) string {
		var transitions, hooks []string
		for _, tr := range tmpl.Transitions {
			if tr.Name == "Close Without Publishing" {
				transitions = append(transitions, tr.ID)
			}
		}
		for _, h := range tmpl.IntegrationHooks {
			if h.Action == "close_without_publishing" {
				hooks = append(hooks, h.TransitionID)
			}
		}
		slices.Sort(hooks)
		if !slices.Equal(transitions, hooks) {
			t.Errorf("transitions %v, but marked %v", transitions, hooks)
		}
		return strings.Join(transitions, " ")
	}

	fresh := open(t)
	if tmpls, err := fresh.ListTemplates(ctx); err != nil || len(tmpls) != 0 {
		t.Fatalf("migrating an empty database created templates: %v, %v", tmpls, err)
	}
	if err := workflow.SeedBuiltinTemplates(ctx, fresh); err != nil {
		t.Fatal(err)
	}
	want := template(fresh)
	const all = "trn_df_gate_close trn_df_pr_close trn_df_progress_close trn_df_review_close trn_df_triage_close"
	if got := marked(want); got != all {
		t.Fatalf("fresh close transitions = %q", got)
	}
	if err := fresh.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins", TemplateID: want.ID, TemplateVersion: 1, TeamID: "t", Name: "i"}); err != nil {
		t.Fatal(err)
	}
	approveGatePublishes(t, fresh, "wi_fresh")

	// A database seeded before the transitions existed.
	exec(`DELETE FROM integration_hooks WHERE action = 'close_without_publishing'`)
	exec(`DELETE FROM transitions WHERE name = 'Close Without Publishing'`)
	forget()
	upgraded := open(t)
	if got := template(upgraded); !reflect.DeepEqual(got, want) {
		t.Errorf("upgraded template = %+v\nwant %+v", got, want)
	}
	approveGatePublishes(t, upgraded, "wi_upgraded")

	// A database that has 016 but not 082 yet.
	exec(`DELETE FROM integration_hooks WHERE id = 'ih_df_progress_close'`)
	exec(`DELETE FROM transitions WHERE id = 'trn_df_progress_close'`)
	for _, q := range slices.Concat(forget094, forget093, forget092, forget091, forget090, forget089, forget088, forget087, forget085, forget084, forget083) {
		exec(UndoSQL(db, q))
	}
	for _, column := range []string{"nexus_initialized", "nexus_webhook_subscriptions", "scoped_nexus_jobs_urls", "default_nexus_jobs_url",
		"nexus_urls", "nexus_worker_shares", "nexus_network", "nexus_vm_image",
		"worker_timeout_seconds", "worker_timeout_seeded"} {
		exec(`ALTER TABLE runtime_settings DROP COLUMN ` + column)
	}
	exec(`DELETE FROM goose_db_version WHERE version_id >= 82`)
	if got := template(open(t)); !reflect.DeepEqual(got, want) {
		t.Errorf("template after migration 082 = %+v\nwant %+v", got, want)
	}

	forget()
	again := open(t)
	if got := template(again); !reflect.DeepEqual(got, want) {
		t.Errorf("template after running the migration twice = %+v\nwant %+v", got, want)
	}

	// Going down removes the transition of 082 as long as no history refers to it.
	if err := goose.DownTo(db, "migrations", 81); err != nil {
		t.Fatal(err)
	}
	if got := markedInDB(t, db); got != "trn_df_gate_close trn_df_pr_close trn_df_review_close trn_df_triage_close" {
		t.Errorf("close transitions after 082 went down = %q", got)
	}
	again = open(t)

	// Going down keeps a transition that history refers to, with its mark.
	for step, transition := range map[string]string{"stp_df_publish_gate": "trn_df_gate_close", "stp_df_in_progress": "trn_df_progress_close"} {
		id := "wi_closed_" + step
		if err := again.CreateWorkItem(ctx, &domain.WorkItem{ID: id, InstanceID: "ins", Title: "x", CurrentStepID: step}); err != nil {
			t.Fatal(err)
		}
		if _, err := workflow.New(again, nil, evaluators.New()).TransitionItem(ctx, workflow.TransitionRequest{
			WorkItemID: id, TransitionID: transition, ActorAgentID: "lead", CallerIDs: []string{"lead"}, Reason: "Superseded",
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := goose.DownTo(db, "migrations", 15); err != nil {
		t.Fatal(err)
	}
	// The store reads columns of later migrations (such as 024's keys), so
	// read the downgraded database directly.
	if got := markedInDB(t, db); got != "trn_df_gate_close trn_df_progress_close" {
		t.Errorf("close transitions after going down = %q", got)
	}
	if got := template(open(t)); !reflect.DeepEqual(got, want) {
		t.Errorf("template after down and up = %+v\nwant %+v", got, want)
	}
}

// markedInDB is marked for the dual-forge-sdlc template as stored in db.
func markedInDB(t *testing.T, db *sql.DB) string {
	t.Helper()
	list := func(query string) []string {
		t.Helper()
		rows, err := db.Query(query)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				t.Fatal(err)
			}
			out = append(out, v)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	const tpl = "'" + workflow.BuiltinDualForgeSDLCTemplateID + "'"
	transitions := list(`SELECT id FROM transitions WHERE template_id = ` + tpl + ` AND name = 'Close Without Publishing' ORDER BY id`)
	hooks := list(`SELECT transition_id FROM integration_hooks WHERE template_id = ` + tpl + ` AND action = 'close_without_publishing' ORDER BY transition_id`)
	if !slices.Equal(transitions, hooks) {
		t.Errorf("transitions %v, but marked %v", transitions, hooks)
	}
	return strings.Join(transitions, " ")
}

// approveGatePublishes approves the publish gate of a new item.
func approveGatePublishes(t *testing.T, s domain.Store, itemID string) {
	t.Helper()
	ctx := context.Background()
	if err := s.CreateWorkItem(ctx, &domain.WorkItem{
		ID: itemID, InstanceID: "ins", Title: "x", CurrentStepID: "stp_df_publish_gate",
		Fields: json.RawMessage(`{"combine_repo":"app","combine_branch":"feat/x","github_repo":"org/app"}`),
	}); err != nil {
		t.Fatal(err)
	}
	combine, github := &gateForge{name: "combine"}, &gateForge{name: "github"}
	reg := domain.NewForgeRegistry()
	reg.Register(combine)
	reg.Register(github)
	w, err := workflow.New(s, nil, evaluators.New()).WithForges(reg).ApproveItem(ctx, workflow.ApproveRequest{WorkItemID: itemID, AgentID: "lead"})
	if err != nil {
		t.Fatal(err)
	}
	if w.CurrentStepID != "stp_df_github_pr_open" || combine.published != 1 || github.opened != 1 {
		t.Errorf("%s after approval: step=%s published=%d opened=%d", itemID, w.CurrentStepID, combine.published, github.opened)
	}
}

// gateForge records what approving the publish gate does. Any other call panics.
type gateForge struct {
	domain.GitForge
	name              string
	published, opened int
}

func (f *gateForge) Name() string { return f.name }

func (f *gateForge) PublishBranch(_ context.Context, in domain.PublishBranchInput) (*domain.PublishBranchResult, error) {
	f.published++
	return &domain.PublishBranchResult{Branch: in.Branch, UpstreamBranch: in.UpstreamBranch, Commit: "c0ffee"}, nil
}

func (f *gateForge) CreatePullRequest(context.Context, domain.CreatePullRequestInput) (*domain.ForgePullRequest, error) {
	f.opened++
	return &domain.ForgePullRequest{Number: 5, State: "open"}, nil
}
