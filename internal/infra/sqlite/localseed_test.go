// SPDX-License-Identifier: Apache-2.0
package sqlite_test

import (
	"os"
	"path/filepath"
	"sync"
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

// migratedFile is the content of a freshly migrated database file, built on
// first use: migrating takes seconds under -race.
var migratedFile = sync.OnceValues(func() ([]byte, error) {
	dir, err := os.MkdirTemp("", "flow-sqlite-template")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "flow.db")
	s, err := sqlite.Open(path)
	if err != nil {
		return nil, err
	}
	// Closing the last connection moves the write-ahead log into the file.
	if err := s.Close(); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
})

// openFileStore opens a fresh on-disk store, for tests that need one but do
// not test the migrations.
func openFileStore(t *testing.T) domain.Store {
	t.Helper()
	b, err := migratedFile()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "flow.db")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return openSQLite(t, path)
}

func TestLocalSeed(t *testing.T) {
	storetest.RunLocalSeed(t, func(t *testing.T) domain.Store {
		// On disk, so that concurrent imports use separate connections.
		return openFileStore(t)
	})
}

func TestPolicyFileSeed(t *testing.T) { storetest.RunPolicyFileSeed(t, openFileStore) }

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
