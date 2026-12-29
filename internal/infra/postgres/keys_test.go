// SPDX-License-Identifier: Apache-2.0
package postgres_test

import (
	"database/sql"
	"slices"
	"testing"

	"github.com/pressly/goose/v3"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/postgres"
	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestObjectKeys(t *testing.T) { storetest.RunObjectKeys(t, openTestStore) }

func TestMigration074_NexusJobURL(t *testing.T) {
	resetSchema(t, dsn(t))
	db, err := sql.Open("pgx", dsn(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	storetest.RunNexusJobURLMigration(t, db, func(t *testing.T) domain.Store {
		s, err := postgres.Open(dsn(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}, func(v int64) error { return goose.DownTo(db, "migrations", v) })
}

func TestMigration076_NexusJobScope(t *testing.T) {
	resetSchema(t, dsn(t))
	db, err := sql.Open("pgx", dsn(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	storetest.RunNexusJobScopeMigration(t, db, func(t *testing.T) domain.Store {
		s, err := postgres.Open(dsn(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}, func(v int64) error { return goose.DownTo(db, "migrations", v) })
}

func TestMigration024_KeyBackfill(t *testing.T) {
	resetSchema(t, dsn(t))
	db, err := sql.Open("pgx", dsn(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	forget := func(t *testing.T) {
		// Migrations 025 (Nexus jobs), 026 (schedules) and 027 (milestones) run again too, so drop what they created.
		qs := append(slices.Clone(storetest.ForgetMilestones), `DROP TABLE nexus_jobs`, `DROP TABLE nexus_webhook_events`, `DROP TABLE agent_wakes`, `DROP TABLE schedules`)
		qs = append(qs, storetest.ForgetObjectKeys...)
		for _, q := range append(qs, `DELETE FROM goose_db_version WHERE version_id >= 24`) {
			if _, err := db.Exec(storetest.UndoSQL(db, q)); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
	}
	open := func(t *testing.T) domain.Store {
		s, err := postgres.Open(dsn(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}
	storetest.RunKeyBackfill(t, db, open, forget)
}
