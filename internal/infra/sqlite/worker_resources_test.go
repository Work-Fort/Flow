// SPDX-License-Identifier: Apache-2.0
package sqlite_test

import (
	"path/filepath"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestWorkerResources(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flow.db")
	storetest.RunWorkerResources(t, func(t *testing.T) domain.Store { return openSQLite(t, path) })
}
