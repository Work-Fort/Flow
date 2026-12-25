// SPDX-License-Identifier: Apache-2.0
package sqlite_test

import (
	"path/filepath"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestConfigObjects(t *testing.T) {
	storetest.RunConfigObjects(t, func(t *testing.T) domain.Store {
		return openSQLite(t, filepath.Join(t.TempDir(), "flow.db"))
	})
}

func TestProtected(t *testing.T) {
	storetest.RunProtected(t, func(t *testing.T) domain.Store {
		return openSQLite(t, filepath.Join(t.TempDir(), "flow.db"))
	})
}

func TestMaxWIP(t *testing.T) {
	storetest.RunMaxWIP(t, func(t *testing.T) domain.Store {
		return openSQLite(t, filepath.Join(t.TempDir(), "flow.db"))
	})
}
