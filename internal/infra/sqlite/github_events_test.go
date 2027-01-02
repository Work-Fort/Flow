// SPDX-License-Identifier: Apache-2.0
package sqlite_test

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestGitHubEventCursors(t *testing.T) {
	storetest.RunGitHubEventCursors(t, func(t *testing.T) domain.Store {
		s, err := sqlite.Open("")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}

func TestGateCards(t *testing.T) {
	storetest.RunGateCards(t, func(t *testing.T) domain.Store {
		s, err := sqlite.Open("")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}

func TestRuleRuns(t *testing.T) {
	storetest.RunRuleRuns(t, func(t *testing.T) domain.Store {
		s, err := sqlite.Open("")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}

func TestItemLinks(t *testing.T) {
	storetest.RunItemLinks(t, func(t *testing.T) domain.Store {
		s, err := sqlite.Open("")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}

func TestItemDependencies(t *testing.T) {
	storetest.RunItemDependencies(t, func(t *testing.T) domain.Store {
		s, err := sqlite.Open("")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}

func TestNexusJobs(t *testing.T) {
	storetest.RunNexusJobs(t, func(t *testing.T) domain.Store {
		s, err := sqlite.Open("")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}

func TestMigration031_RuleRuns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flow.db")
	_ = openSQLite(t, path)
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(on)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	storetest.RunRuleRunMigration(t, db, false, func(t *testing.T) domain.Store { return openSQLite(t, path) })
}

func TestNotifications(t *testing.T) {
	storetest.RunNotifications(t, func(t *testing.T) domain.Store {
		s, err := sqlite.Open("")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}

func TestPush(t *testing.T) {
	storetest.RunPush(t, func(t *testing.T) domain.Store {
		s, err := sqlite.Open("")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}

func TestWorkItemMedia(t *testing.T) {
	storetest.RunWorkItemMedia(t, func(t *testing.T) domain.Store {
		s, err := sqlite.Open("")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}

func TestModelIssueRules(t *testing.T) {
	storetest.RunModelIssueRules(t, func(t *testing.T) domain.Store {
		s, err := sqlite.Open("")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}

func TestAttachmentUploads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flow.db")
	s, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	storetest.RunAttachmentUploads(t, db, s)
}
