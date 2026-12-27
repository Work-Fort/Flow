// SPDX-License-Identifier: Apache-2.0
package postgres_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/postgres"
	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

// TestMigration015_CarriesOverPublishedCommit checks that items published
// before commits were approved separately can still be merged.
func TestMigration015_CarriesOverPublishedCommit(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	if err := s.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl", Name: "t", Version: 1,
		Steps: []domain.Step{{ID: "stp", TemplateID: "tpl", Key: "k", Name: "S", Type: domain.StepTypeTask}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins", TemplateID: "tpl", TemplateVersion: 1, TeamID: "t", Name: "i"}); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for id, tc := range map[string][2]string{
		"wi_published":   {`{"published_commit":"ABC123"}`, "abc123"},
		"wi_unpublished": {`{"a":1}`, ""},
		"wi_number":      {`{"published_commit":7}`, ""},
		"wi_not_object":  {`[1]`, ""},
		"wi_invalid":     {`nope`, ""},
	} {
		want[id] = tc[1]
		if err := s.CreateWorkItem(ctx, &domain.WorkItem{ID: id, InstanceID: "ins", Title: id, CurrentStepID: "stp", Fields: json.RawMessage(tc[0])}); err != nil {
			t.Fatal(err)
		}
	}
	db, err := sql.Open("pgx", dsn(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range append(slices.Clone(storetest.ForgetMilestones),
		`ALTER TABLE work_items DROP COLUMN approved_commit`,
		`DROP INDEX workflow_instances_key_idx`,
		`DROP INDEX workflow_templates_key_idx`,
		`DROP INDEX vocabularies_key_idx`,
		`DROP INDEX projects_key_idx`,
		`ALTER TABLE workflow_instances DROP COLUMN key`,
		`ALTER TABLE workflow_templates DROP COLUMN key`,
		`ALTER TABLE vocabularies DROP COLUMN key`,
		`ALTER TABLE projects DROP COLUMN key`,
		`DROP TABLE sent_back_commits`,
		`DROP TABLE worker_logs`,
		`DROP TABLE release_hook_deliveries`,
		`DROP TABLE nexus_jobs`,
		`DROP TABLE nexus_webhook_events`,
		`DROP TABLE agent_wakes`,
		`DROP TABLE schedules`,
		`DROP TABLE local_settings`,
		`DROP TABLE agent_providers`,
		`DROP TABLE agent_network`,
		`ALTER TABLE worker_spawn_queue DROP COLUMN waiting_for`,
		`ALTER TABLE worker_spawn_queue DROP COLUMN keep_workspace`,
		`ALTER TABLE worker_teardowns DROP COLUMN keep_workspace`,
		`DELETE FROM goose_db_version WHERE version_id >= 15`,
	) {
		if _, err := db.Exec(storetest.UndoSQL(db, q)); err != nil {
			t.Fatal(err)
		}
	}
	upgraded, err := postgres.Open(dsn(t))
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	for id, commit := range want {
		w, err := upgraded.GetWorkItem(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if w.ApprovedCommit != commit {
			t.Errorf("%s: approved commit = %q, want %q", id, w.ApprovedCommit, commit)
		}
	}
}
