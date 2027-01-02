// SPDX-License-Identifier: Apache-2.0
package postgres_test

import (
	"database/sql"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/postgres"

	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestGitHubEventCursors(t *testing.T) {
	storetest.RunGitHubEventCursors(t, openTestStore)
}

func TestGateCards(t *testing.T) {
	storetest.RunGateCards(t, openTestStore)
}

func TestRuleRuns(t *testing.T) {
	storetest.RunRuleRuns(t, openTestStore)
}

func TestItemLinks(t *testing.T) {
	storetest.RunItemLinks(t, openTestStore)
}

func TestItemDependencies(t *testing.T) {
	storetest.RunItemDependencies(t, openTestStore)
}

func TestMigration031_RuleRuns(t *testing.T) {
	_ = openTestStore(t)
	db, err := sql.Open("pgx", dsn(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	storetest.RunRuleRunMigration(t, db, true, func(t *testing.T) domain.Store {
		again, err := postgres.Open(dsn(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { again.Close() })
		return again
	})
}

func TestNotifications(t *testing.T) {
	storetest.RunNotifications(t, openTestStore)
}

func TestPush(t *testing.T) {
	storetest.RunPush(t, openTestStore)
}

func TestWorkItemMedia(t *testing.T) {
	storetest.RunWorkItemMedia(t, openTestStore)
}

func TestModelIssueRules(t *testing.T) {
	storetest.RunModelIssueRules(t, openTestStore)
}

func TestAttachmentUploads(t *testing.T) {
	s := openTestStore(t)
	db, err := sql.Open("pgx", dsn(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	storetest.RunAttachmentUploads(t, db, s)
}
