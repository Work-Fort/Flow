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

// reservedKeys returns the fixed keys of table's built-in rows, by row ID.
func reservedKeys(table string) map[string]string {
	if table == "workflow_templates" {
		return domain.BuiltinTemplateKeys
	}
	return nil
}

// fallbackOf returns the key a row of table gets when its name gives none.
func fallbackOf(table string) string {
	for _, kt := range keyedTables {
		if kt.table == table {
			return kt.fallback
		}
	}
	return "object"
}

// pickKey and backfillTableKeys run in a transaction, so that the lock taken
// by lockKeys lasts until the row is written.
type keyQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// lockKeys serializes, per table, transactions that set keys (derived or
// explicit), so that two creates (or two daemons backfilling at once) never
// pick the same key, and a derived key sees every explicit key written before
// it. The lock is released when the transaction ends.
func lockKeys(ctx context.Context, q keyQuerier, table string) error {
	if _, err := q.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "flow-keys:"+table); err != nil {
		return fmt.Errorf("lock %s keys: %w", table, err)
	}
	return nil
}

// pickKey returns the key to store for a row of table: key itself if set
// (it must be valid), otherwise a key derived from name that no other row
// holds, with a numeric suffix if needed. selfID is the row's own ID, whose
// current key does not count as taken. A built-in row given its fixed key
// takes it from any other row that holds it (see moveAside).
func pickKey(ctx context.Context, q keyQuerier, table, key, name, fallback, selfID string) (string, error) {
	if err := lockKeys(ctx, q, table); err != nil {
		return "", err
	}
	if key != "" {
		if err := domain.ValidateKey(key); err != nil {
			return "", err
		}
		if reservedKeys(table)[selfID] == key {
			if err := moveAside(ctx, q, table, key, selfID); err != nil {
				return "", err
			}
		}
		return key, nil
	}
	base := domain.KeyFromName(name, fallback)
	// "_" is a LIKE wildcard: the pattern may match more keys than needed,
	// which only costs a few rows.
	taken, err := readKeys(ctx, q, table,
		`SELECT id, key FROM `+table+` WHERE (key = $1 OR key LIKE $2) AND id <> $3`, base, base+"-%", selfID)
	if err != nil {
		return "", err
	}
	return domain.DeriveKey(name, fallback, func(k string) bool { return taken[k] != "" })
}

// readKeys runs query, which selects (id, key) pairs of table, and returns the
// IDs by key.
func readKeys(ctx context.Context, q keyQuerier, table, query string, args ...any) (map[string]string, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read %s keys: %w", table, err)
	}
	defer rows.Close()
	taken := map[string]string{}
	for rows.Next() {
		var id, k string
		if err := rows.Scan(&id, &k); err != nil {
			return nil, fmt.Errorf("read %s keys: %w", table, err)
		}
		taken[k] = id
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read %s keys: %w", table, err)
	}
	return taken, nil
}

// moveAside gives the row of table (other than selfID) that holds key, if
// any, a suffixed key instead, so that a built-in row can take its fixed key.
func moveAside(ctx context.Context, q keyQuerier, table, key, selfID string) error {
	taken, err := readKeys(ctx, q, table, `SELECT id, key FROM `+table+` WHERE key <> ''`)
	if err != nil {
		return err
	}
	return moveAsideIn(ctx, q, table, key, selfID, taken)
}

// moveAsideIn is moveAside with the table's keys (IDs by key) already loaded;
// it keeps taken up to date.
func moveAsideIn(ctx context.Context, q keyQuerier, table, key, selfID string, taken map[string]string) error {
	holder := taken[key]
	if holder == "" || holder == selfID {
		return nil
	}
	moved, err := domain.DeriveKey(key, fallbackOf(table), func(k string) bool { return taken[k] != "" })
	if err != nil {
		return err
	}
	if _, err := q.ExecContext(ctx, `UPDATE `+table+` SET key = $1 WHERE id = $2`, moved, holder); err != nil {
		return fmt.Errorf("move %s key %q of %s to %q: %w", table, key, holder, moved, err)
	}
	delete(taken, key)
	taken[moved] = holder
	return nil
}

// backfillKeys gives every row that has no key yet (rows from before
// migration 024) one derived from its name, oldest rows first, so the oldest
// of several same-named rows keeps the plain key. Built-in rows get their
// fixed keys first. It is idempotent and runs on every open.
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
	// Read the keys already held once, and pick the new ones in memory.
	taken, err := readKeys(ctx, tx, table, `SELECT id, key FROM `+table+` WHERE key <> ''`)
	if err != nil {
		return fmt.Errorf("backfill %s keys: %w", table, err)
	}
	setKey := func(id, key string) error {
		if _, err := tx.ExecContext(ctx, `UPDATE `+table+` SET key = $1 WHERE id = $2 AND key = ''`, key, id); err != nil {
			return fmt.Errorf("backfill %s key of %s: %w", table, id, err)
		}
		taken[key] = id
		return nil
	}
	// Built-in rows get their fixed keys first.
	reserved := reservedKeys(table)
	for _, r := range todo {
		key, ok := reserved[r.id]
		if !ok {
			continue
		}
		if err := moveAsideIn(ctx, tx, table, key, r.id, taken); err != nil {
			return fmt.Errorf("backfill %s keys: %w", table, err)
		}
		if err := setKey(r.id, key); err != nil {
			return err
		}
	}
	for _, r := range todo {
		if _, ok := reserved[r.id]; ok {
			continue
		}
		key, err := domain.DeriveKey(r.name, fallback, func(k string) bool { return taken[k] != "" })
		if err != nil {
			return fmt.Errorf("backfill %s keys: %w", table, err)
		}
		if err := setKey(r.id, key); err != nil {
			return err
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
