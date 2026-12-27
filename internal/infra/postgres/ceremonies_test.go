// SPDX-License-Identifier: Apache-2.0
package postgres_test

import (
	"testing"

	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestCeremonies(t *testing.T) {
	storetest.RunCeremonies(t, openTestStore)
}
