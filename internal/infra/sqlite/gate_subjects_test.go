// SPDX-License-Identifier: Apache-2.0
package sqlite_test

import (
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestGateSubjects(t *testing.T) {
	storetest.RunGateSubjects(t, func(t *testing.T) domain.Store {
		s, err := sqlite.Open("")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	})
}

func TestReleases(t *testing.T) {
	storetest.RunReleases(t, func(t *testing.T) domain.Store {
		s, err := sqlite.Open("")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	})
}
