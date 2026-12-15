// SPDX-License-Identifier: Apache-2.0
package sqlite

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"

	"github.com/Work-Fort/Flow/internal/domain"
)

// TestMigration015_CarriesOverPublishedCommit checks that items published
// before commits were approved separately can still be merged.
func TestMigration015_CarriesOverPublishedCommit(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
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
	if err := goose.SetDialect("sqlite3"); err != nil {
		t.Fatal(err)
	}
	if err := goose.DownTo(s.db, "migrations", 14); err != nil {
		t.Fatal(err)
	}
	if err := goose.Up(s.db, "migrations"); err != nil {
		t.Fatal(err)
	}
	for id, commit := range want {
		w, err := s.GetWorkItem(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if w.ApprovedCommit != commit {
			t.Errorf("%s: approved commit = %q, want %q", id, w.ApprovedCommit, commit)
		}
	}
}
