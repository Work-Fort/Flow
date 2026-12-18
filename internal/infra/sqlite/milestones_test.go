// SPDX-License-Identifier: Apache-2.0
package sqlite_test

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestMilestones(t *testing.T) {
	// On disk, so that concurrent writers use separate connections.
	storetest.RunMilestones(t, func(t *testing.T) domain.Store {
		return openSQLite(t, filepath.Join(t.TempDir(), "flow.db"))
	})
}

func TestMigration027_Milestones(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flow.db")
	s := openSQLite(t, path)
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(on)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	storetest.RunMilestoneMigration(t, s, db, func(t *testing.T) domain.Store { return openSQLite(t, path) })
}
