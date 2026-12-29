// SPDX-License-Identifier: Apache-2.0
package sqlite

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// latestMigration is the highest version among the embedded migrations.
func latestMigration(t *testing.T) int64 {
	t.Helper()
	names, err := fs.Glob(embedMigrations, "migrations/*.sql")
	if err != nil || len(names) == 0 {
		t.Fatalf("glob migrations: %v (%d files)", err, len(names))
	}
	sort.Strings(names)
	base := filepath.Base(names[len(names)-1])
	v, err := strconv.ParseInt(base[:strings.IndexByte(base, '_')], 10, 64)
	if err != nil {
		t.Fatalf("parse version of %s: %v", base, err)
	}
	return v
}

func openTest(t *testing.T, dsn string) *Store {
	t.Helper()
	s, err := Open(dsn)
	if err != nil {
		t.Fatalf("Open(%q): %v", dsn, err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func gooseVersion(t *testing.T, s *Store) int64 {
	t.Helper()
	var v int64
	if err := s.db.QueryRow(`SELECT MAX(version_id) FROM goose_db_version WHERE is_applied`).Scan(&v); err != nil {
		t.Fatalf("goose version: %v", err)
	}
	return v
}

// schemaOf is the database's schema, one statement per line, in a fixed order.
func schemaOf(t *testing.T, s *Store) string {
	t.Helper()
	rows, err := s.db.QueryContext(context.Background(), `SELECT sql FROM sqlite_master WHERE sql IS NOT NULL ORDER BY type, name`)
	if err != nil {
		t.Fatalf("schema: %v", err)
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var q string
		if err := rows.Scan(&q); err != nil {
			t.Fatal(err)
		}
		b.WriteString(q + "\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func countRows(t *testing.T, s *Store, table string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

func TestOpenMemory_Migrated(t *testing.T) {
	want := latestMigration(t)
	for _, dsn := range []string{"", ":memory:"} {
		s := openTest(t, dsn)
		if got := gooseVersion(t, s); got != want {
			t.Errorf("Open(%q) goose version = %d, want %d", dsn, got, want)
		}
		// The copied schema is exactly what migrating a file produces.
		file := openTest(t, filepath.Join(t.TempDir(), "flow.db"))
		if got, want := schemaOf(t, s), schemaOf(t, file); got != want {
			t.Errorf("Open(%q) schema differs from a migrated file:\n got %s\nwant %s", dsn, got, want)
		}
	}
}

func TestOpenMemory_Pragmas(t *testing.T) {
	s := openTest(t, "")
	var fk, busy int
	if err := s.db.QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil {
		t.Fatal(err)
	}
	if fk != 1 {
		t.Errorf("foreign_keys = %d, want 1", fk)
	}
	if err := s.db.QueryRow(`PRAGMA busy_timeout`).Scan(&busy); err != nil {
		t.Fatal(err)
	}
	if busy != 15000 {
		t.Errorf("busy_timeout = %d, want 15000", busy)
	}
	// A step pointing at a template that does not exist breaks a foreign key.
	if _, err := s.db.Exec(`INSERT INTO steps (id, template_id, key, name, type, position) VALUES ('stp_x', 'tpl_missing', 'x', 'X', 'task', 0)`); err == nil {
		t.Error("insert violating a foreign key succeeded")
	} else if !strings.Contains(err.Error(), "FOREIGN KEY") {
		t.Errorf("insert error = %v, want a foreign key failure", err)
	}
}

func TestOpenMemory_Isolated(t *testing.T) {
	a := openTest(t, "")
	b, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	c := openTest(t, "")

	before := countRows(t, c, "workflow_templates")

	// Grow store A well past the template's pages.
	tx, err := a.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	pad := strings.Repeat("x", 2048)
	for i := range 2000 {
		if _, err := tx.Exec(`INSERT INTO workflow_templates (id, name, key, description) VALUES (?, ?, ?, ?)`,
			fmt.Sprintf("tpl_grow_%d", i), fmt.Sprintf("grow %d", i), fmt.Sprintf("grow_%d", i), pad); err != nil {
			t.Fatalf("insert %d: %v", i, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	// Store B deletes everything it has.
	if _, err := b.db.Exec(`DELETE FROM workflow_templates WHERE id NOT IN (SELECT template_id FROM steps)`); err != nil {
		t.Fatal(err)
	}
	if got := countRows(t, a, "workflow_templates"); got != before+2000 {
		t.Errorf("store A templates = %d, want %d", got, before+2000)
	}
	if got := countRows(t, c, "workflow_templates"); got != before {
		t.Errorf("store C templates = %d, want %d (unchanged)", got, before)
	}
	// Closing B leaves A and C, and new stores, untouched.
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if got := countRows(t, a, "workflow_templates"); got != before+2000 {
		t.Errorf("store A templates after closing B = %d, want %d", got, before+2000)
	}
	if _, err := a.db.Exec(`DELETE FROM workflow_templates WHERE id = 'tpl_grow_0'`); err != nil {
		t.Fatal(err)
	}
	d := openTest(t, "")
	if got := countRows(t, d, "workflow_templates"); got != before {
		t.Errorf("fresh store templates = %d, want %d", got, before)
	}
}

func TestOpenMemory_Concurrent(t *testing.T) {
	const n = 16
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := Open("")
			if err != nil {
				errs <- err
				return
			}
			defer s.Close()
			id := fmt.Sprintf("tpl_conc_%d", i)
			if _, err := s.db.Exec(`INSERT INTO workflow_templates (id, name, key) VALUES (?, ?, ?)`, id, id, id); err != nil {
				errs <- err
				return
			}
			var count int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM workflow_templates WHERE id LIKE 'tpl_conc_%'`).Scan(&count); err != nil {
				errs <- err
				return
			}
			if count != 1 {
				errs <- fmt.Errorf("store %d sees %d concurrent rows, want 1", i, count)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestOpenFile_Migrates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flow.db")
	s := openTest(t, path)
	if got, want := gooseVersion(t, s), latestMigration(t); got != want {
		t.Errorf("file goose version = %d, want %d", got, want)
	}
	if !strings.Contains(schemaOf(t, s), "CREATE TABLE") {
		t.Error("migrated file has no tables")
	}
	s.Close()
	// Reopening the migrated file is a no-op upgrade.
	s2 := openTest(t, path)
	if got, want := gooseVersion(t, s2), latestMigration(t); got != want {
		t.Errorf("reopened goose version = %d, want %d", got, want)
	}
}
