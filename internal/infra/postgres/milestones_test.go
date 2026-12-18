// SPDX-License-Identifier: Apache-2.0
package postgres_test

import (
	"database/sql"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/postgres"
	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestMilestones(t *testing.T) { storetest.RunMilestones(t, openTestStore) }

func TestMigration027_Milestones(t *testing.T) {
	s := openTestStore(t)
	db, err := sql.Open("pgx", dsn(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	storetest.RunMilestoneMigration(t, s, db, func(t *testing.T) domain.Store {
		again, err := postgres.Open(dsn(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { again.Close() })
		return again
	})
}
