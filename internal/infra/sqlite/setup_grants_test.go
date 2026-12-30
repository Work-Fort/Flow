// SPDX-License-Identifier: Apache-2.0
package sqlite_test

import (
	"path/filepath"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestSetupGrants(t *testing.T) {
	storetest.RunSetupGrants(t, func(t *testing.T) domain.Store { return openSQLite(t, filepath.Join(t.TempDir(), "flow.db")) })
}
