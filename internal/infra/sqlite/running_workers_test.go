// SPDX-License-Identifier: Apache-2.0
package sqlite_test

import (
	"testing"

	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestRunningWorkers(t *testing.T) { storetest.RunRunningWorkers(t, openTestStore) }
