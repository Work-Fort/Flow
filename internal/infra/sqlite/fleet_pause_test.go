// SPDX-License-Identifier: Apache-2.0
package sqlite_test

import (
	"path/filepath"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestFleetPause(t *testing.T) {
	storetest.RunFleetPause(t, func(t *testing.T) domain.Store { return openSQLite(t, filepath.Join(t.TempDir(), "flow.db")) })
}
