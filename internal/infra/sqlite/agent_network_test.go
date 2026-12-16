// SPDX-License-Identifier: Apache-2.0
package sqlite_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestAgentNetwork(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flow.db")
	storetest.RunAgentNetwork(t, func(t *testing.T) domain.Store {
		s := openSQLite(t, path)
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
		return s
	})
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, %v; want 0600", info.Mode(), err)
	}
}
