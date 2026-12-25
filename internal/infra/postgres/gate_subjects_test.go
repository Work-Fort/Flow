// SPDX-License-Identifier: Apache-2.0
package postgres_test

import (
	"database/sql"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/postgres"
	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestGateSubjects(t *testing.T) {
	storetest.RunGateSubjects(t, openTestStore)
}

func TestSignedDecisions(t *testing.T) {
	storetest.RunSignedDecisions(t, openTestStore)
}

func TestReleases(t *testing.T) {
	storetest.RunReleases(t, openTestStore)
}

func TestGateSubjectSearch(t *testing.T) {
	storetest.RunGateSubjectSearch(t, openTestStore)
}

func TestMigration059_GateSubjectActions(t *testing.T) {
	resetSchema(t, dsn(t))
	db, err := sql.Open("pgx", dsn(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	storetest.RunGateSubjectBackfill(t, db, func(t *testing.T) domain.Store {
		s, err := postgres.Open(dsn(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	})
}
