// SPDX-License-Identifier: Apache-2.0
package sqlite

// This file is shared word for word with the postgres package, apart from
// the package name, like schedules.go.

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// resourceShareConflict keeps the record that a domain.ResourceShareKey has.
const resourceShareConflict = `ON CONFLICT (source_service, resource_id, recipient_agent_id, version) DO UPDATE SET updated_at = excluded.updated_at`

// EnqueueResourceShare implements domain.ScheduleStore.
func (s *Store) EnqueueResourceShare(ctx context.Context, k domain.ResourceShareKey, w *domain.AgentWake) (*domain.ResourceShareRecord, error) {
	// The first statement writes, so that it waits for a concurrent call with
	// the same key and then sees its record.
	return s.recordResourceShare(ctx, w, func(now time.Time) (string, []any) {
		return `INSERT INTO resource_shares
			(source_service, resource_id, recipient_agent_id, version, shared_wake_id, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?) ` + resourceShareConflict,
			[]any{k.SourceService, k.ResourceID, k.RecipientAgentID, k.Version, w.WakeID, now, now}
	}, func(_ *sql.Tx, r *domain.ResourceShareRecord, _ time.Time) (bool, error) {
		return r.SharedWakeID == w.WakeID, nil
	})
}

// RevokeResourceShare implements domain.ScheduleStore.
func (s *Store) RevokeResourceShare(ctx context.Context, k domain.ResourceShareKey, w *domain.AgentWake) (*domain.ResourceShareRecord, error) {
	wakeID := ""
	if w != nil {
		wakeID = w.WakeID
	}
	return s.recordResourceShare(ctx, w, func(now time.Time) (string, []any) {
		return `INSERT INTO resource_shares
			(source_service, resource_id, recipient_agent_id, version, revoked_wake_id, revoked_at, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?) ` + resourceShareConflict + `,
			revoked_at = COALESCE(resource_shares.revoked_at, excluded.revoked_at),
			revoked_wake_id = CASE WHEN resource_shares.revoked_wake_id = '' THEN excluded.revoked_wake_id ELSE resource_shares.revoked_wake_id END`,
			[]any{k.SourceService, k.ResourceID, k.RecipientAgentID, k.Version, wakeID, now, now, now}
	}, func(tx *sql.Tx, r *domain.ResourceShareRecord, now time.Time) (bool, error) {
		if r.SharedWakeID != "" {
			if _, err := tx.ExecContext(ctx, q(`UPDATE agent_wakes SET acked_at = ? WHERE wake_id = ? AND acked_at IS NULL`), now, r.SharedWakeID); err != nil {
				return false, fmt.Errorf("cancel shared wake: %w", err)
			}
		}
		return w != nil && r.RevokedWakeID == w.WakeID, nil
	})
}

// recordResourceShare runs upsert and then, if then says so, stores w, all or
// nothing.
func (s *Store) recordResourceShare(ctx context.Context, w *domain.AgentWake, upsert func(now time.Time) (string, []any),
	then func(tx *sql.Tx, r *domain.ResourceShareRecord, now time.Time) (bool, error)) (*domain.ResourceShareRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("record resource share: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	now := domain.NormalizeTimestamp(time.Now())
	query, args := upsert(now)
	var r domain.ResourceShareRecord
	var revoked sql.NullTime
	if err := tx.QueryRowContext(ctx, q(query+` RETURNING shared_wake_id, revoked_wake_id, revoked_at`), args...).
		Scan(&r.SharedWakeID, &r.RevokedWakeID, &revoked); err != nil {
		return nil, fmt.Errorf("record resource share: %w", err)
	}
	r.RevokedAt = timePtr(revoked)
	store, err := then(tx, &r, now)
	if err != nil {
		return nil, err
	}
	if store {
		if err := insertAgentWake(ctx, tx, w); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("record resource share: %w", err)
	}
	return &r, nil
}
