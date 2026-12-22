// SPDX-License-Identifier: Apache-2.0
package postgres_test

import (
	"testing"

	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestGateSubjects(t *testing.T) {
	storetest.RunGateSubjects(t, openTestStore)
}

func TestReleases(t *testing.T) {
	storetest.RunReleases(t, openTestStore)
}
