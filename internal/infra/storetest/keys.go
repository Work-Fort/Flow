// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// RunObjectKeys checks the keys of projects, vocabularies, templates and
// instances: derived from names when not given, unique per kind, looked up by
// key, and changed only when an update names a new one.
func RunObjectKeys(t *testing.T, open func(t *testing.T) domain.Store) {
	ctx := context.Background()
	s := open(t)

	mustOK := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	tmpl := func(id, name, key string) *domain.WorkflowTemplate {
		return &domain.WorkflowTemplate{ID: id, Key: key, Name: name, Version: 1,
			Steps: []domain.Step{{ID: id + "_s", TemplateID: id, Key: "start", Name: "Start", Type: domain.StepTypeTask}}}
	}

	// Templates: names are not unique, so keys get suffixes.
	a, b, c := tmpl("tpl_a", "Flow SDLC", ""), tmpl("tpl_b", "flow sdlc", ""), tmpl("tpl_c", "Flow-SDLC!", "")
	for _, x := range []*domain.WorkflowTemplate{a, b, c} {
		mustOK(s.CreateTemplate(ctx, x))
	}
	for x, want := range map[*domain.WorkflowTemplate]string{a: "flow-sdlc", b: "flow-sdlc-2", c: "flow-sdlc-3"} {
		if x.Key != want {
			t.Errorf("template %s key = %q, want %q", x.ID, x.Key, want)
		}
		got, err := s.GetTemplateByKey(ctx, want)
		if err != nil || got.ID != x.ID {
			t.Errorf("GetTemplateByKey(%q) = %v, %v; want %s", want, got, err, x.ID)
		}
	}
	if got, err := s.GetTemplate(ctx, "tpl_b"); err != nil || got.Key != "flow-sdlc-2" {
		t.Errorf("GetTemplate key = %v, %v", got, err)
	}
	if err := s.CreateTemplate(ctx, tmpl("tpl_d", "Other", "flow-sdlc")); !errors.Is(err, domain.ErrAlreadyExists) {
		t.Errorf("duplicate template key: err = %v, want ErrAlreadyExists", err)
	}
	if err := s.CreateTemplate(ctx, tmpl("tpl_d", "Other", "Not A Key")); !errors.Is(err, domain.ErrValidation) {
		t.Errorf("invalid template key: err = %v, want ErrValidation", err)
	}
	if _, err := s.GetTemplateByKey(ctx, "nope"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("unknown template key: err = %v, want ErrNotFound", err)
	}
	if _, err := s.GetTemplateByKey(ctx, ""); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("empty template key: err = %v, want ErrNotFound", err)
	}
	// An update without a key keeps it; one with a key changes it.
	b.Key = ""
	b.Name = "Renamed"
	mustOK(s.UpdateTemplate(ctx, b))
	if got, _ := s.GetTemplate(ctx, "tpl_b"); got.Key != "flow-sdlc-2" {
		t.Errorf("update without key changed it to %q", got.Key)
	}
	b.Key = "renamed"
	mustOK(s.UpdateTemplate(ctx, b))
	if got, err := s.GetTemplateByKey(ctx, "renamed"); err != nil || got.ID != "tpl_b" {
		t.Errorf("GetTemplateByKey(renamed) = %v, %v", got, err)
	}
	b.Key = "flow-sdlc"
	if err := s.UpdateTemplate(ctx, b); !errors.Is(err, domain.ErrAlreadyExists) {
		t.Errorf("update to a taken key: err = %v, want ErrAlreadyExists", err)
	}
	b.Key = "Bad Key"
	if err := s.UpdateTemplate(ctx, b); !errors.Is(err, domain.ErrValidation) {
		t.Errorf("update to an invalid key: err = %v, want ErrValidation", err)
	}
	if list, err := s.ListTemplates(ctx); err != nil || len(list) != 3 || list[0].Key == "" {
		t.Errorf("ListTemplates = %v, %v; want 3 with keys", list, err)
	}

	// Vocabularies.
	voc := &domain.Vocabulary{ID: "voc_a", Name: "SDLC"}
	mustOK(s.CreateVocabulary(ctx, voc))
	if voc.Key != "sdlc" {
		t.Errorf("vocabulary key = %q", voc.Key)
	}
	if got, err := s.GetVocabularyByKey(ctx, "sdlc"); err != nil || got.ID != "voc_a" || got.Key != "sdlc" {
		t.Errorf("GetVocabularyByKey = %v, %v", got, err)
	}
	if list, err := s.ListVocabularies(ctx); err != nil || len(list) != 1 || list[0].Key != "sdlc" {
		t.Errorf("ListVocabularies = %v, %v", list, err)
	}

	// Projects.
	p := &domain.Project{ID: "prj_a", Name: "Flow", ChannelName: "flow", VocabularyID: "voc_a"}
	mustOK(s.CreateProject(ctx, p))
	if p.Key != "flow" {
		t.Errorf("project key = %q", p.Key)
	}
	q := &domain.Project{ID: "prj_b", Name: "Other", Key: "flow", ChannelName: "o", VocabularyID: "voc_a"}
	if err := s.CreateProject(ctx, q); !errors.Is(err, domain.ErrAlreadyExists) {
		t.Errorf("duplicate project key: err = %v", err)
	}
	q.Key = "other-project"
	mustOK(s.CreateProject(ctx, q))
	if got, err := s.GetProjectByKey(ctx, "other-project"); err != nil || got.ID != "prj_b" {
		t.Errorf("GetProjectByKey = %v, %v", got, err)
	}
	q.Key = ""
	mustOK(s.UpdateProject(ctx, q))
	if got, _ := s.GetProject(ctx, "prj_b"); got.Key != "other-project" {
		t.Errorf("project update without key changed it to %q", got.Key)
	}
	q.Key = "flow"
	if err := s.UpdateProject(ctx, q); !errors.Is(err, domain.ErrAlreadyExists) {
		t.Errorf("project update to a taken key: err = %v", err)
	}

	// Instances.
	i1 := &domain.WorkflowInstance{ID: "ins_a", TemplateID: "tpl_a", TemplateVersion: 1, TeamID: "t", Name: "Infra queue", ProjectID: "prj_a"}
	i2 := &domain.WorkflowInstance{ID: "ins_b", TemplateID: "tpl_a", TemplateVersion: 1, TeamID: "t", Name: "Infra queue"}
	mustOK(s.CreateInstance(ctx, i1))
	mustOK(s.CreateInstance(ctx, i2))
	if i1.Key != "infra-queue" || i2.Key != "infra-queue-2" {
		t.Errorf("instance keys = %q, %q", i1.Key, i2.Key)
	}
	if got, err := s.GetInstanceByKey(ctx, "infra-queue-2"); err != nil || got.ID != "ins_b" {
		t.Errorf("GetInstanceByKey = %v, %v", got, err)
	}
	all, err := s.ListInstances(ctx, "")
	mustOK(err)
	byProject, err := s.ListInstancesByProject(ctx, "prj_a")
	mustOK(err)
	for _, inst := range append(all, byProject...) {
		if inst.Key == "" {
			t.Errorf("listed instance %s has no key", inst.ID)
		}
	}
	i2.Key = "queue"
	mustOK(s.UpdateInstance(ctx, i2))
	if got, _ := s.GetInstance(ctx, "ins_b"); got.Key != "queue" {
		t.Errorf("instance key after update = %q", got.Key)
	}
	i2.Key = "infra-queue"
	if err := s.UpdateInstance(ctx, i2); !errors.Is(err, domain.ErrAlreadyExists) {
		t.Errorf("instance update to a taken key: err = %v", err)
	}

	// Names that give no valid key fall back; a derived key is always valid,
	// so later updates of the object keep working.
	for i, c := range []struct{ name, want string }{
		{"_ deploy", "deploy"}, {"_-foo", "foo"}, {"-x", "x"}, {"__", "template"}, {"prj_alpha", "template-2"},
	} {
		name, want := c.name, c.want
		x := tmpl(fmt.Sprintf("tpl_n%d", i), name, "")
		mustOK(s.CreateTemplate(ctx, x))
		if x.Key != want {
			t.Errorf("template named %q key = %q, want %q", name, x.Key, want)
		}
		x.Key = ""
		mustOK(s.UpdateTemplate(ctx, x))
	}
	if err := s.CreateTemplate(ctx, tmpl("tpl_idshaped", "Other", "tpl_other")); !errors.Is(err, domain.ErrValidation) {
		t.Errorf("ID-shaped template key: err = %v, want ErrValidation", err)
	}

	// Built-in templates get their fixed keys; a user's template that holds
	// one first is moved aside.
	mustOK(s.CreateTemplate(ctx, tmpl("tpl_user_df", "Mine", "dual-forge-sdlc")))
	mustOK(workflow.SeedBuiltinTemplates(ctx, s))
	for id, key := range domain.BuiltinTemplateKeys {
		if got, err := s.GetTemplateByKey(ctx, key); err != nil || got.ID != id {
			t.Errorf("GetTemplateByKey(%q) = %v, %v; want built-in %s", key, got, err, id)
		}
	}
	if got, _ := s.GetTemplate(ctx, "tpl_user_df"); got.Key != "dual-forge-sdlc-2" {
		t.Errorf("user template holding a built-in key now has %q, want dual-forge-sdlc-2", got.Key)
	}

	// A create without a key racing creates with that key explicitly never
	// fails: it falls back to a suffix.
	for n := range 4 {
		var wg sync.WaitGroup
		var errExplicit, errDerived error
		explicit := tmpl(fmt.Sprintf("tpl_race_e%d", n), "Other", fmt.Sprintf("race-%d", n))
		derived := tmpl(fmt.Sprintf("tpl_race_d%d", n), fmt.Sprintf("Race %d", n), "")
		wg.Add(2)
		go func() { defer wg.Done(); errExplicit = s.CreateTemplate(ctx, explicit) }()
		go func() { defer wg.Done(); errDerived = s.CreateTemplate(ctx, derived) }()
		wg.Wait()
		if errDerived != nil {
			t.Errorf("derived create racing an explicit key: %v", errDerived)
		}
		if errExplicit != nil && !errors.Is(errExplicit, domain.ErrAlreadyExists) {
			t.Errorf("explicit create: %v", errExplicit)
		}
		if errExplicit == nil && derived.Key == explicit.Key {
			t.Errorf("both creates got key %q", derived.Key)
		}
	}

	// Same-named objects created at once all get their own key.
	const burst = 8
	var wg sync.WaitGroup
	errs := make([]error, burst)
	keys := make([]string, burst)
	for n := range burst {
		wg.Add(1)
		go func() {
			defer wg.Done()
			inst := &domain.WorkflowInstance{ID: fmt.Sprintf("ins_burst_%d", n), TemplateID: "tpl_a", TemplateVersion: 1, TeamID: "t", Name: "Burst"}
			errs[n] = s.CreateInstance(ctx, inst)
			keys[n] = inst.Key
		}()
	}
	wg.Wait()
	seen := map[string]bool{}
	for n := range burst {
		if errs[n] != nil {
			t.Errorf("concurrent create %d: %v", n, errs[n])
		}
		if seen[keys[n]] {
			t.Errorf("concurrent creates share key %q", keys[n])
		}
		seen[keys[n]] = true
	}
}

// RunKeyBackfill checks that upgrading to migration 024 gives every existing
// project, vocabulary, template and instance a key from its name, with numeric
// suffixes for names that collide (the oldest row keeps the plain key), and
// that it never fails on existing data. db is the store's database; open opens
// (and migrates) the store. forget undoes migration 024 so the next open runs
// it again.
func RunKeyBackfill(t *testing.T, db *sql.DB, open func(t *testing.T) domain.Store, forget func(t *testing.T)) {
	ctx := context.Background()
	s := open(t)
	mustOK := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(n int) time.Time { return base.Add(time.Duration(n) * time.Hour) }

	mustOK(s.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc_1", Name: "SDLC", CreatedAt: at(0)}))
	// Created newest first, so the order of creation is not what decides.
	for i, name := range []string{"Queue", "queue!", "QUEUE", "???", "Queue 2"} {
		id := []string{"tpl_e", "tpl_d", "tpl_c", "tpl_b", "tpl_a"}[i]
		mustOK(s.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: id, Name: name, Version: 1, CreatedAt: at(10 - i), UpdatedAt: at(10 - i)}))
	}
	// A user's template named like a built-in, older than the built-in.
	mustOK(s.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl_user_ar", Name: "access-request", Version: 1, CreatedAt: at(-2), UpdatedAt: at(-2)}))
	mustOK(s.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl_builtin_access_request", Name: "Access Request", Version: 1, CreatedAt: at(-1), UpdatedAt: at(-1)}))
	mustOK(s.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl_us", Name: "_ deploy", Version: 1, CreatedAt: at(20), UpdatedAt: at(20)}))
	mustOK(s.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl_idlike", Name: "tpl_x", Version: 1, CreatedAt: at(21), UpdatedAt: at(21)}))
	mustOK(s.CreateProject(ctx, &domain.Project{ID: "prj_1", Name: "Flow", ChannelName: "flow", VocabularyID: "voc_1", CreatedAt: at(1)}))
	mustOK(s.CreateProject(ctx, &domain.Project{ID: "prj_2", Name: "flow!", ChannelName: "flow2", VocabularyID: "voc_1", CreatedAt: at(2)}))
	for i, id := range []string{"ins_1", "ins_2", "ins_3"} {
		mustOK(s.CreateInstance(ctx, &domain.WorkflowInstance{ID: id, TemplateID: "tpl_a", TemplateVersion: 1, TeamID: "t", Name: "Infra", CreatedAt: at(i), UpdatedAt: at(i)}))
	}

	forget(t)
	upgraded := open(t)

	want := map[string]string{
		// tpl_a "Queue 2" is the oldest; "queue-2" is then taken when tpl_d
		// ("queue!", third oldest) would get it, so it goes on to -3.
		"tpl_a": "queue-2", "tpl_b": "template", "tpl_c": "queue", "tpl_d": "queue-3", "tpl_e": "queue-4",
		// The built-in takes its fixed key from the older user template.
		"tpl_builtin_access_request": "access-request", "tpl_user_ar": "access-request-2",
		"tpl_us": "deploy", "tpl_idlike": "template-2",
	}
	for id, key := range want {
		got, err := upgraded.GetTemplate(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if got.Key != key {
			t.Errorf("template %s (%q) key = %q, want %q", id, got.Name, got.Key, key)
		}
	}
	for id, key := range map[string]string{"prj_1": "flow", "prj_2": "flow-2"} {
		if got, err := upgraded.GetProject(ctx, id); err != nil || got.Key != key {
			t.Errorf("project %s key = %v, %v; want %q", id, got, err, key)
		}
	}
	for id, key := range map[string]string{"ins_1": "infra", "ins_2": "infra-2", "ins_3": "infra-3"} {
		if got, err := upgraded.GetInstance(ctx, id); err != nil || got.Key != key {
			t.Errorf("instance %s key = %v, %v; want %q", id, got, err, key)
		}
	}
	if got, err := upgraded.GetVocabularyByKey(ctx, "sdlc"); err != nil || got.ID != "voc_1" {
		t.Errorf("vocabulary by key = %v, %v", got, err)
	}
	// New objects keep getting free keys next to the backfilled ones.
	n := &domain.WorkflowTemplate{ID: "tpl_new", Name: "queue", Version: 1}
	mustOK(upgraded.CreateTemplate(ctx, n))
	if n.Key != "queue-5" {
		t.Errorf("new template key = %q, want queue-5", n.Key)
	}
	// Opening again changes nothing.
	again := open(t)
	if got, _ := again.GetTemplate(ctx, "tpl_a"); got.Key != "queue-2" {
		t.Errorf("reopen changed key to %q", got.Key)
	}
	var empty int
	for _, table := range []string{"projects", "vocabularies", "workflow_templates", "workflow_instances"} {
		mustOK(db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table+` WHERE key = ''`).Scan(&empty))
		if empty != 0 {
			t.Errorf("%s: %d rows without a key", table, empty)
		}
	}
}

// forgetProtected lists the statements that undo migration 064.
var forgetProtected = []string{
	`ALTER TABLE workflow_instances DROP COLUMN protected`,
	`ALTER TABLE workflow_templates DROP COLUMN protected`,
}

// forgetSince063 lists the statements that undo migration 063 and all later ones.
// It starts with a DROP TABLE: an open SQLite connection only notices then that
// the migrations ran again, and doesn't find a new column to drop before.
var forgetSince063 = slices.Concat(forget073, forget094, forget093, forget092, forget091, forget090, forget089, forget088, forget087, forget085, forget084, forget083, forget081, forget080, forget079, forget078, forget077, forget076, forget074, forget075, forget071, forget072, forget069, forget070, forget068, forget067, forget066, forgetNoticeMentions, forgetProtected, forgetSignedDecisions)

// forgetNoticeMentions lists the statements that undo migration 065.
var forgetNoticeMentions = []string{
	`ALTER TABLE user_preferences DROP COLUMN mention_comments`,
	`ALTER TABLE user_preferences DROP COLUMN mention_reviews`,
	`ALTER TABLE user_preferences DROP COLUMN mention_status`,
	`ALTER TABLE user_preferences DROP COLUMN mention_gate_cards`,
}

// forgetSignedDecisions lists the statements that undo migration 063.
var forgetSignedDecisions = []string{
	`ALTER TABLE work_item_attachments DROP COLUMN sha256`,
	`ALTER TABLE steps DROP COLUMN approval_allow_non_approver_close`,
	`ALTER TABLE steps DROP COLUMN approval_require_signature`,
	`ALTER TABLE approvals DROP COLUMN signature_json`,
}

// ForgetMilestones lists the statements that undo migrations 027
// (milestones and icebox) and later ones (028 config deployments, 029
// excluded routing candidates, 030 scheduled items and timed wakes, 031
// rules, 032 gate cards, 033 nexus job artifact policy, 034
// notifications, 035 work item media and comments, 036 milestone links,
// 037 rule cooldowns, 038 accounts that need a sign-in, 039 on behalf of,
// 041 worker traces, 042 external item edits, 043 holds, 044 hold attempts,
// 045 transition reports, 046 hold attempt await_stop,
// 047 webhook outbox, 048 gate subjects, 049 worker resources, 050 instance lead,
// 051 pending agent wakes, 052 user preferences, 053 policy documents,
// 054 work item tags, 055 build owner, 056 teardown save_work,
// 057 rule run retry, 058 worker jobs, 059 gate subject actions, 060 instance
// max_wip, 061 worker runs, 062 readmitted candidates, 063 signed decisions,
// 064 protected marks, 065 notice mentions), for tests that rerun
// migrations from before them.
var ForgetMilestones = append(slices.Clone(forgetSince063),
	`ALTER TABLE worker_spawn_queue DROP COLUMN readmitted_candidates`,
	`DROP TABLE worker_runs`,
	`ALTER TABLE workflow_instances DROP COLUMN max_wip`,
	`DROP TABLE gate_subject_actions`,
	`DROP INDEX idx_nexus_jobs_idempotency_key`,
	`ALTER TABLE nexus_jobs DROP COLUMN request_hash`,
	`ALTER TABLE nexus_jobs DROP COLUMN idempotency_key`,
	`ALTER TABLE nexus_jobs DROP COLUMN profile`,
	`ALTER TABLE nexus_jobs DROP COLUMN worker_run`,
	`DROP INDEX idx_rule_runs_id`,
	`ALTER TABLE rule_runs DROP COLUMN state_json`,
	`ALTER TABLE rule_runs DROP COLUMN retries`,
	`ALTER TABLE rule_runs DROP COLUMN warnings_json`,
	`ALTER TABLE rule_runs DROP COLUMN id`,
	`ALTER TABLE worker_teardowns DROP COLUMN save_work`,
	`DROP TABLE pr_mergers`,
	`ALTER TABLE nexus_jobs DROP COLUMN owner_kind`,
	`ALTER TABLE nexus_jobs DROP COLUMN owner`,
	`ALTER TABLE transition_history DROP COLUMN principal`,
	`ALTER TABLE transition_history DROP COLUMN principal_kind`,
	`ALTER TABLE work_items DROP COLUMN tags`,
	`ALTER TABLE policy_revisions DROP COLUMN rolled_back_from`,
	`ALTER TABLE policy_revisions DROP COLUMN document`,
	`DROP TABLE user_preferences`,
	`DROP TABLE pending_agent_wakes`,
	`ALTER TABLE workflow_instances DROP COLUMN lead`,
	`DROP TABLE worker_resource_import`,
	`DROP TABLE worker_resource_owners`,
	`DROP TABLE worker_resources`,
	`DROP TABLE gate_subjects`,
	`ALTER TABLE approvals DROP COLUMN subject_digest`,
	`ALTER TABLE approvals DROP COLUMN subject_id`,
	`ALTER TABLE approvals DROP COLUMN approver_principal`,
	`ALTER TABLE approvals DROP COLUMN approver_kind`,
	`ALTER TABLE nexus_jobs DROP COLUMN sink_receipt`,
	`ALTER TABLE nexus_jobs DROP COLUMN commit_sha`,
	`ALTER TABLE steps DROP COLUMN approval_subject_json`,
	`DROP TABLE webhook_outbox`,
	`ALTER TABLE transition_history DROP COLUMN report`,
	`DROP TABLE hold_attempts`,
	`DROP TABLE holds`,
	`DROP TABLE external_item_edits`,
	`DROP TABLE worker_trace_events`,
	`DROP TABLE worker_trace_attempts`,
	`DROP TABLE worker_trace_policies`,
	`ALTER TABLE approvals DROP COLUMN on_behalf_of`,
	`ALTER TABLE transition_history DROP COLUMN on_behalf_of`,
	`ALTER TABLE worker_spawn_queue DROP COLUMN sign_in_shares`,
	`DROP TABLE rule_cooldowns`,
	`DROP INDEX idx_milestone_links_child`,
	`DROP TABLE milestone_links`,
	`DROP INDEX idx_work_item_comments_item`,
	`DROP TABLE work_item_comments`,
	`DROP INDEX idx_work_item_attachments_item`,
	`DROP TABLE work_item_attachments`,
	`DROP INDEX idx_notifications_active`,
	`DROP INDEX idx_notifications_work_item`,
	`DROP TABLE notifications`,
	`ALTER TABLE nexus_jobs DROP COLUMN artifact_policy`,
	`DROP INDEX idx_gate_cards_work_item`,
	`DROP TABLE gate_cards`,
	`DROP INDEX idx_rule_runs_instance_created`,
	`DROP TABLE rule_runs`,
	`ALTER TABLE workflow_instances DROP COLUMN accepts_items_from_json`,
	`ALTER TABLE workflow_instances DROP COLUMN rules_json`,
	`ALTER TABLE steps DROP COLUMN timed_wake_json`,
	`ALTER TABLE agent_wakes DROP COLUMN work_item_id`,
	`DROP INDEX idx_schedules_work_item`,
	`ALTER TABLE schedules DROP COLUMN only_in_step_id`,
	`ALTER TABLE schedules DROP COLUMN work_item_id`,
	`ALTER TABLE schedules DROP COLUMN work_item_json`,
	`ALTER TABLE worker_spawn_queue DROP COLUMN excluded_candidates`,
	`DROP TABLE config_deployments`,
	`DROP INDEX idx_work_items_instance_bucket_rank`,
	`DROP INDEX idx_work_items_milestone_rank`,
	`ALTER TABLE work_items DROP COLUMN rank`,
	`ALTER TABLE work_items DROP COLUMN bucket`,
	`ALTER TABLE work_items DROP COLUMN milestone_id`,
	`DROP TABLE milestones`,
)

// ForgetObjectKeys lists the statements that undo migration 024 (object
// keys), for tests that rerun migrations from before it.
var ForgetObjectKeys = []string{
	`DROP INDEX workflow_instances_key_idx`,
	`DROP INDEX workflow_templates_key_idx`,
	`DROP INDEX vocabularies_key_idx`,
	`DROP INDEX projects_key_idx`,
	`ALTER TABLE workflow_instances DROP COLUMN key`,
	`ALTER TABLE workflow_templates DROP COLUMN key`,
	`ALTER TABLE vocabularies DROP COLUMN key`,
	`ALTER TABLE projects DROP COLUMN key`,
}
