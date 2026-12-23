// SPDX-License-Identifier: Apache-2.0
package postgres_test

import (
	"testing"

	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestUserPreferences(t *testing.T) {
	storetest.RunUserPreferences(t, openTestStore)
}
