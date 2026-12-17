// SPDX-License-Identifier: Apache-2.0
package postgres_test

import (
	"database/sql"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/postgres"
	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestObjectKeys(t *testing.T) { storetest.RunObjectKeys(t, openTestStore) }

func TestMigration024_KeyBackfill(t *testing.T) {
	resetSchema(t, dsn(t))
	db, err := sql.Open("pgx", dsn(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	forget := func(t *testing.T) {
		// Migration 025 (Nexus jobs) runs again too, so drop what it created.
		qs := append([]string{`DROP TABLE nexus_jobs`, `DROP TABLE nexus_webhook_events`}, storetest.ForgetObjectKeys...)
		for _, q := range append(qs, `DELETE FROM goose_db_version WHERE version_id >= 24`) {
			if _, err := db.Exec(q); err != nil {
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
