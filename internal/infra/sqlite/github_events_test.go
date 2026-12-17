// SPDX-License-Identifier: Apache-2.0
package sqlite_test

import (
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

func TestReleaseHookDeliveries(t *testing.T) {
	storetest.RunReleaseHookDeliveries(t, func(t *testing.T) domain.Store {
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
