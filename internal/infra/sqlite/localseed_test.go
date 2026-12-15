// SPDX-License-Identifier: Apache-2.0
package sqlite_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func openSQLite(t *testing.T, path string) domain.Store {
	t.Helper()
	s, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestLocalSeed(t *testing.T) {
	storetest.RunLocalSeed(t, func(t *testing.T) domain.Store {
		// On disk, so that concurrent imports use separate connections.
		return openSQLite(t, filepath.Join(t.TempDir(), "flow.db"))
	})
}

func TestLocalSeedRestrictsDatabaseFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flow.db")
	s := openSQLite(t, path)
	files := []string{path, path + "-wal", path + "-shm"}
	for _, f := range files {
		if err := os.Chmod(f, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.ImportLocalSeed(t.Context(), storetest.LocalSeed("k1")); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		info, err := os.Stat(f)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s has mode %04o, want 0600", filepath.Base(f), info.Mode().Perm())
		}
	}
}

func TestLocalSeedInMemory(t *testing.T) {
	if err := openSQLite(t, "").ImportLocalSeed(t.Context(), storetest.LocalSeed("k1")); err != nil {
		t.Fatal(err)
	}
}
