// SPDX-License-Identifier: Apache-2.0
package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
)

// keyedTables are the tables whose rows carry a key, with the key a row gets
// when its name gives none.
var keyedTables = []struct{ table, fallback string }{
	{"vocabularies", "vocabulary"},
	{"workflow_templates", "template"},
	{"projects", "project"},
	{"workflow_instances", "instance"},
}

// SQLite transactions take the write lock when they begin (_txlock=immediate),
// so a key picked in one stays free until it commits.
type keyQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// pickKey returns the key to store for a row of table: key itself if set
// (it must be valid), otherwise a key derived from name that no other row
// holds, with a numeric suffix if needed. selfID is the row's own ID, whose
// current key does not count as taken.
func pickKey(ctx context.Context, q keyQuerier, table, key, name, fallback, selfID string) (string, error) {
	if key != "" {
		return key, domain.ValidateKey(key)
	}
	base := domain.KeyFromName(name, fallback)
	// "_" is a LIKE wildcard: the pattern may match more keys than needed,
	// which only costs a few rows.
	rows, err := q.QueryContext(ctx,
		`SELECT key FROM `+table+` WHERE (key = ? OR key LIKE ?) AND id <> ?`, base, base+"-%", selfID)
	if err != nil {
		return "", fmt.Errorf("read %s keys: %w", table, err)
	}
	defer rows.Close()
	taken := map[string]bool{}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return "", fmt.Errorf("read %s keys: %w", table, err)
		}
		taken[k] = true
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("read %s keys: %w", table, err)
	}
	for n := 1; ; n++ {
		if c := domain.KeyCandidate(base, n); !taken[c] {
			return c, nil
		}
	}
}

// backfillKeys gives every row that has no key yet (rows from before
// migration 023) one derived from its name, oldest rows first, so the oldest
// of several same-named rows keeps the plain key. It is idempotent and runs
// on every open.
func backfillKeys(ctx context.Context, db *sql.DB) error {
	for _, kt := range keyedTables {
		if err := backfillTableKeys(ctx, db, kt.table, kt.fallback); err != nil {
			return err
		}
	}
	return nil
}

func backfillTableKeys(ctx context.Context, db *sql.DB, table, fallback string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("backfill %s keys: %w", table, err)
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx,
		`SELECT id, name FROM `+table+` WHERE key = '' ORDER BY created_at, id`)
	if err != nil {
		return fmt.Errorf("backfill %s keys: %w", table, err)
	}
	type row struct{ id, name string }
	var todo []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.name); err != nil {
			rows.Close()
			return fmt.Errorf("backfill %s keys: %w", table, err)
		}
		todo = append(todo, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("backfill %s keys: %w", table, err)
	}
	if len(todo) == 0 {
		return nil
	}
	for _, r := range todo {
		key, err := pickKey(ctx, tx, table, "", r.name, fallback, r.id)
		if err != nil {
			return fmt.Errorf("backfill %s keys: %w", table, err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE `+table+` SET key = ? WHERE id = ? AND key = ''`, key, r.id); err != nil {
			return fmt.Errorf("backfill %s key of %s: %w", table, r.id, err)
		}
	}
	return tx.Commit()
}

// getIDByKey returns the ID of the row of table holding key, or ErrNotFound.
func getIDByKey(ctx context.Context, db *sql.DB, table, kind, key string) (string, error) {
	if strings.TrimSpace(key) == "" {
		return "", fmt.Errorf("%w: %s with key %q", domain.ErrNotFound, kind, key)
	}
	var id string
	err := db.QueryRowContext(ctx, `SELECT id FROM `+table+` WHERE key = ?`, key).Scan(&id)
	if err == sql.ErrNoRows {
		return "", fmt.Errorf("%w: %s with key %q", domain.ErrNotFound, kind, key)
	}
	if err != nil {
		return "", fmt.Errorf("get %s by key: %w", kind, err)
	}
	return id, nil
}
