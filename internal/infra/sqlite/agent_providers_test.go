// SPDX-License-Identifier: Apache-2.0
package sqlite_test

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestAgentProviders(t *testing.T) {
	storetest.RunAgentProviders(t, func(t *testing.T) domain.Store {
		return openSQLite(t, filepath.Join(t.TempDir(), "flow.db"))
	})
}

func TestAgentProvidersDatabaseFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flow.db")
	s := openSQLite(t, path)
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b"} {
		if err := s.CreateAgentProvider(t.Context(), storetest.AgentProvider(id)); err != nil {
			t.Fatal(err)
		}
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, %v; want 0600", info.Mode(), err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE agent_providers SET is_default = 1`); err == nil {
		t.Error("the database allowed two defaults")
	}
}
