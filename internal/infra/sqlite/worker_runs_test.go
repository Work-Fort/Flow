// SPDX-License-Identifier: Apache-2.0
package sqlite_test

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestWorkerRuns(t *testing.T) { storetest.RunWorkerRuns(t, openTestStore) }

func TestMigration061_WorkerRuns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flow.db")
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(on)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	storetest.RunWorkerRunMigration(t, db, func(t *testing.T) domain.Store { return openSQLite(t, path) })
}

func TestWorkerRunAttribution(t *testing.T) { storetest.RunWorkerRunAttribution(t, openTestStore) }

func TestMigration072_WorkerRunAttribution(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flow.db")
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(on)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	storetest.RunWorkerRunAttributionMigration(t, db, func(t *testing.T) domain.Store { return openSQLite(t, path) })
}

func TestWorkerRunNode(t *testing.T) { storetest.RunWorkerRunNode(t, openTestStore) }

func TestMigration079_WorkerRunNode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flow.db")
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(on)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	storetest.RunWorkerRunNodeMigration(t, db, func(t *testing.T) domain.Store { return openSQLite(t, path) })
}
