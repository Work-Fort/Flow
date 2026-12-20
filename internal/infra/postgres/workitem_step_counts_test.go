// SPDX-License-Identifier: Apache-2.0
package postgres_test

import (
	"testing"

	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestWorkItemStepCounts(t *testing.T) { storetest.RunWorkItemStepCounts(t, openTestStore) }

func TestBlockingPairs(t *testing.T) { storetest.RunBlockingPairs(t, openTestStore) }
