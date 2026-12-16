// SPDX-License-Identifier: Apache-2.0
package postgres_test

import (
	"database/sql"
	"testing"

	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestAgentProviders(t *testing.T) {
	storetest.RunAgentProviders(t, openTestStore)
}

func TestAgentProvidersOneDefault(t *testing.T) {
	s := openTestStore(t)
	for _, id := range []string{"a", "b"} {
		if err := s.CreateAgentProvider(t.Context(), storetest.AgentProvider(id)); err != nil {
			t.Fatal(err)
		}
	}
	db, err := sql.Open("pgx", dsn(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE agent_providers SET is_default = TRUE`); err == nil {
		t.Error("the database allowed two defaults")
	}
}

func TestNexusJobs(t *testing.T) {
	storetest.RunNexusJobs(t, openTestStore)
}
