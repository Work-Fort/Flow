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

func TestMigration023_KeyBackfill(t *testing.T) {
	resetSchema(t, dsn(t))
	db, err := sql.Open("pgx", dsn(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	forget := func(t *testing.T) {
		for _, q := range append(storetest.ForgetObjectKeys, `DELETE FROM goose_db_version WHERE version_id >= 23`) {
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
