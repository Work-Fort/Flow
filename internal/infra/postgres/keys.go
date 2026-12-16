// SPDX-License-Identifier: Apache-2.0
package postgres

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

// pickKey and backfillTableKeys run in a transaction, so that the lock taken
// by lockKeys lasts until the row is written.
type keyQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// lockKeys serializes, per table, transactions that derive keys, so that two
// creates (or two daemons backfilling at once) never pick the same key. The
// lock is released when the transaction ends.
func lockKeys(ctx context.Context, q keyQuerier, table string) error {
	if _, err := q.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "flow-keys:"+table); err != nil {
		return fmt.Errorf("lock %s keys: %w", table, err)
	}
	return nil
}

// pickKey returns the key to store for a row of table: key itself if set
// (it must be valid), otherwise a key derived from name that no other row
// holds, with a numeric suffix if needed. selfID is the row's own ID, whose
// current key does not count as taken.
func pickKey(ctx context.Context, q keyQuerier, table, key, name, fallback, selfID string) (string, error) {
	if key != "" {
		return key, domain.ValidateKey(key)
	}
	if err := lockKeys(ctx, q, table); err != nil {
		return "", err
	}
	base := domain.KeyFromName(name, fallback)
	// "_" is a LIKE wildcard: the pattern may match more keys than needed,
	// which only costs a few rows.
	rows, err := q.QueryContext(ctx,
		`SELECT key FROM `+table+` WHERE (key = $1 OR key LIKE $2) AND id <> $3`, base, base+"-%", selfID)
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
	// Lock before reading, so that a second daemon starting at the same time
	// sees the keys the first one wrote.
	if err := lockKeys(ctx, tx, table); err != nil {
		return err
	}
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
		if _, err := tx.ExecContext(ctx, `UPDATE `+table+` SET key = $1 WHERE id = $2 AND key = ''`, key, r.id); err != nil {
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
	err := db.QueryRowContext(ctx, `SELECT id FROM `+table+` WHERE key = $1`, key).Scan(&id)
	if err == sql.ErrNoRows {
		return "", fmt.Errorf("%w: %s with key %q", domain.ErrNotFound, kind, key)
	}
	if err != nil {
		return "", fmt.Errorf("get %s by key: %w", kind, err)
	}
	return id, nil
}
