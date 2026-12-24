// SPDX-License-Identifier: Apache-2.0
package postgres_test

import (
	"testing"

	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestClaimedProjects(t *testing.T) { storetest.RunClaimedProjects(t, openTestStore) }
