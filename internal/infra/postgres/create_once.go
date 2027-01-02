// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/Work-Fort/Flow/internal/domain"
)

func (s *Store) WorkItemCreatedOnce(ctx context.Context, instanceID string, once *domain.CreateOnce) (string, error) {
	return createdOnce(ctx, s.db, instanceID, once)
}

func createdOnce(ctx context.Context, db interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, instanceID string, once *domain.CreateOnce) (string, error) {
	var hash, id string
	err := db.QueryRowContext(ctx, q(`SELECT request_hash, work_item_id FROM work_item_create_idempotency
		WHERE principal = ? AND instance_id = ? AND idempotency_key = ?`), once.Principal, instanceID, once.Key).Scan(&hash, &id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", domain.ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("get idempotency key: %w", err)
	}
	if err := once.Match(hash); err != nil {
		return "", err
	}
	return id, nil
}

// takeCreateOnce claims once for the new item w. A concurrent claim of the same
// key waits for this transaction, and then finds the item.
func takeCreateOnce(ctx context.Context, tx *sql.Tx, w *domain.WorkItem, once *domain.CreateOnce) error {
	res, err := tx.ExecContext(ctx, q(`INSERT INTO work_item_create_idempotency (principal, instance_id, idempotency_key, request_hash, work_item_id, created_at)
		VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`), once.Principal, w.InstanceID, once.Key, once.RequestHash, w.ID, w.CreatedAt.UTC())
	if err != nil {
		return fmt.Errorf("take idempotency key: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("take idempotency key: %w", err)
	} else if n == 1 {
		return nil
	}
	id, err := createdOnce(ctx, tx, w.InstanceID, once)
	if err != nil {
		return err
	}
	return &domain.AlreadyCreatedError{WorkItemID: id}
}
