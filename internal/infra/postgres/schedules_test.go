// SPDX-License-Identifier: Apache-2.0
package postgres_test

import (
	"os"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestSchedules(t *testing.T)      { storetest.RunSchedules(t, openTestStore) }
func TestResourceShares(t *testing.T) { storetest.RunResourceShares(t, openTestStore) }

// The schedules store is one file shared by both dialects.
func TestSchedulesSourceMatchesSQLite(t *testing.T) {
	pg, err := os.ReadFile("schedules.go")
	if err != nil {
		t.Fatal(err)
	}
	lite, err := os.ReadFile("../sqlite/schedules.go")
	if err != nil {
		t.Fatal(err)
	}
	if string(pg) != strings.Replace(string(lite), "package sqlite\n", "package postgres\n", 1) {
		t.Fatal("internal/infra/postgres/schedules.go differs from internal/infra/sqlite/schedules.go; copy it over and change the package name")
	}
}
func TestScheduleWorkItems(t *testing.T) { storetest.RunScheduleWorkItems(t, openTestStore) }
