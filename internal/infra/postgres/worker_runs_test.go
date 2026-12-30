// SPDX-License-Identifier: Apache-2.0
package postgres_test

import (
	"database/sql"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/postgres"
	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestWorkerRuns(t *testing.T) { storetest.RunWorkerRuns(t, openTestStore) }

func TestMigration061_WorkerRuns(t *testing.T) {
	resetSchema(t, dsn(t))
	db, err := sql.Open("pgx", dsn(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	storetest.RunWorkerRunMigration(t, db, func(t *testing.T) domain.Store {
		s, err := postgres.Open(dsn(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	})
}

func TestWorkerRunAttribution(t *testing.T) { storetest.RunWorkerRunAttribution(t, openTestStore) }

func TestMigration072_WorkerRunAttribution(t *testing.T) {
	resetSchema(t, dsn(t))
	db, err := sql.Open("pgx", dsn(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	storetest.RunWorkerRunAttributionMigration(t, db, func(t *testing.T) domain.Store {
		s, err := postgres.Open(dsn(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	})
}

func TestWorkerRunNode(t *testing.T) { storetest.RunWorkerRunNode(t, openTestStore) }

func TestMigration079_WorkerRunNode(t *testing.T) {
	resetSchema(t, dsn(t))
	db, err := sql.Open("pgx", dsn(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	storetest.RunWorkerRunNodeMigration(t, db, func(t *testing.T) domain.Store {
		s, err := postgres.Open(dsn(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	})
}
