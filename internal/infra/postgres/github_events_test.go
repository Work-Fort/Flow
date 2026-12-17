// SPDX-License-Identifier: Apache-2.0
package postgres_test

import (
	"testing"

	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestGitHubEventCursors(t *testing.T) {
	storetest.RunGitHubEventCursors(t, openTestStore)
}

func TestReleaseHookDeliveries(t *testing.T) {
	storetest.RunReleaseHookDeliveries(t, openTestStore)
}
