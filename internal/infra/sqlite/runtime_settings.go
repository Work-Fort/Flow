// SPDX-License-Identifier: Apache-2.0
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

func getRuntimeSettings(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, lock string) (*domain.RuntimeSettingsState, error) {
	var st domain.RuntimeSettingsState
	var revision int64
	err := q.QueryRowContext(ctx, `SELECT saved_revision, auto_switch, wake_controller, advertise_notification_path, updated_at, updated_by
		FROM runtime_settings WHERE id = 1 AND initialized`+lock).
		Scan(&revision, &st.Settings.AutoSwitch, &st.Settings.WakeController, &st.Settings.AdvertiseNotificationPath, &st.UpdatedAt, &st.UpdatedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: runtime settings", domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get runtime settings: %w", err)
	}
	st.Revision, st.UpdatedAt = uint64(revision), st.UpdatedAt.UTC()
	return &st, nil
}

// GetRuntimeSettings implements domain.RuntimeSettingsStore.
func (s *Store) GetRuntimeSettings(ctx context.Context) (*domain.RuntimeSettingsState, error) {
	return getRuntimeSettings(ctx, s.db, "")
}

// SeedRuntimeSettings implements domain.RuntimeSettingsStore. One statement
// stores the values and the mark.
func (s *Store) SeedRuntimeSettings(ctx context.Context, set domain.RuntimeSettings, at time.Time) (bool, error) {
	if err := set.Validate(); err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO runtime_settings
			(id, initialized, saved_revision, auto_switch, wake_controller, advertise_notification_path, updated_at, updated_by)
		VALUES (1, TRUE, 1, ?, ?, ?, ?, '')
		ON CONFLICT (id) DO NOTHING`,
		string(set.AutoSwitch), set.WakeController, set.AdvertiseNotificationPath, domain.NormalizeTimestamp(at))
	if err != nil {
		return false, fmt.Errorf("seed runtime settings: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("seed runtime settings: %w", err)
	}
	return n == 1, nil
}

// ChangeRuntimeSettings implements domain.RuntimeSettingsStore. Transactions
// take the write lock when they begin, so changes can't overlap.
func (s *Store) ChangeRuntimeSettings(ctx context.Context, decide func(domain.RuntimeSettingsState) (*domain.RuntimeSettingsUpdate, error)) (*domain.RuntimeSettingsState, *domain.AuditEvent, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("begin runtime settings change: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	cur, err := getRuntimeSettings(ctx, tx, "")
	if err != nil {
		return nil, nil, err
	}
	up, err := decide(*cur)
	if err != nil || up == nil {
		return cur, nil, err
	}
	next := &domain.RuntimeSettingsState{Settings: up.Settings, Revision: cur.Revision + 1, UpdatedAt: domain.NormalizeTimestamp(up.UpdatedAt), UpdatedBy: up.UpdatedBy}
	if _, err := tx.ExecContext(ctx, `UPDATE runtime_settings SET saved_revision = ?, auto_switch = ?, wake_controller = ?,
			advertise_notification_path = ?, updated_at = ?, updated_by = ? WHERE id = 1`,
		int64(next.Revision), string(up.Settings.AutoSwitch), up.Settings.WakeController, up.Settings.AdvertiseNotificationPath, next.UpdatedAt, next.UpdatedBy); err != nil {
		return nil, nil, fmt.Errorf("store runtime settings: %w", err)
	}
	if err := insertAuditEvent(ctx, tx, up.Audit); err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, fmt.Errorf("commit runtime settings change: %w", err)
	}
	return next, up.Audit, nil
}
