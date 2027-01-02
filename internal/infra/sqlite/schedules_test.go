// SPDX-License-Identifier: Apache-2.0
package sqlite_test

import (
	"testing"

	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestSchedules(t *testing.T)         { storetest.RunSchedules(t, openTestStore) }
func TestResourceShares(t *testing.T)    { storetest.RunResourceShares(t, openTestStore) }
func TestScheduleWorkItems(t *testing.T) { storetest.RunScheduleWorkItems(t, openTestStore) }
