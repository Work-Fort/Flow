// SPDX-License-Identifier: Apache-2.0
package sqlite_test

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestMigration016_CloseWithoutPublishing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flow.db")
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(on)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// RunCloseMigration goes down with goose's global API; Open no longer
	// sets goose's global dialect.
	if err := goose.SetDialect("sqlite3"); err != nil {
		t.Fatal(err)
	}
	storetest.RunCloseMigration(t, db, func(t *testing.T) domain.Store {
		s, err := sqlite.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	})
}
