// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

const runtimeSettingsColumns = `auto_switch, wake_controller, advertise_notification_path, worker_timeout_seconds, nexus_vm_image, nexus_network,
	nexus_worker_shares, nexus_urls, default_nexus_jobs_url, scoped_nexus_jobs_urls, nexus_webhook_subscriptions`

func jsonList[T any](list []T) string {
	if len(list) == 0 {
		return "[]"
	}
	b, _ := json.Marshal(list) // of strings only
	return string(b)
}

func nexusSettingsArgs(n domain.NexusSettings) []any {
	return []any{n.VMImage, n.Network, jsonList(n.WorkerShares), jsonList(n.URLs), n.DefaultJobsURL, jsonList(n.ScopedJobsURLs), jsonList(n.WebhookSubscriptions)}
}

func runtimeSettingsArgs(s domain.RuntimeSettings) []any {
	return append([]any{string(s.AutoSwitch), s.WakeController, s.AdvertiseNotificationPath, int64(s.WorkerTimeoutSeconds)}, nexusSettingsArgs(s.Nexus)...)
}

// settingsQuerier is a database or a transaction.
type settingsQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func getRuntimeSettings(ctx context.Context, q settingsQuerier, lock string) (*domain.RuntimeSettingsState, error) {
	var st domain.RuntimeSettingsState
	var revision int64
	var shares, urls, scoped, subscriptions string
	n := &st.Settings.Nexus
	err := q.QueryRowContext(ctx, `SELECT saved_revision, updated_at, updated_by, nexus_initialized, worker_timeout_seeded, `+runtimeSettingsColumns+`
		FROM runtime_settings WHERE id = 1 AND initialized`+lock).
		Scan(&revision, &st.UpdatedAt, &st.UpdatedBy, &st.NexusSeeded, &st.WorkerTimeoutSeeded,
			&st.Settings.AutoSwitch, &st.Settings.WakeController, &st.Settings.AdvertiseNotificationPath, &st.Settings.WorkerTimeoutSeconds,
			&n.VMImage, &n.Network, &shares, &urls, &n.DefaultJobsURL, &scoped, &subscriptions)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: runtime settings", domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get runtime settings: %w", err)
	}
	for _, l := range []struct {
		raw string
		to  any
	}{{shares, &n.WorkerShares}, {urls, &n.URLs}, {scoped, &n.ScopedJobsURLs}, {subscriptions, &n.WebhookSubscriptions}} {
		if l.raw == "[]" {
			continue // nil, as everywhere else
		}
		if err := json.Unmarshal([]byte(l.raw), l.to); err != nil {
			return nil, fmt.Errorf("decode runtime settings: %w", err)
		}
	}
	st.Revision, st.UpdatedAt = uint64(revision), st.UpdatedAt.UTC()
	return &st, nil
}

// GetRuntimeSettings implements domain.RuntimeSettingsStore.
func (s *Store) GetRuntimeSettings(ctx context.Context) (*domain.RuntimeSettingsState, error) {
	return getRuntimeSettings(ctx, s.db, "")
}

// checkSettings refuses settings that are not valid or not canonical.
func checkSettings(set domain.RuntimeSettings) (domain.RuntimeSettings, error) {
	if err := set.Validate(); err != nil {
		return set, err
	}
	var err error
	set.Nexus, err = set.Nexus.Canonical()
	return set, err
}

// seedNexus stores what goes with the first Nexus settings.
func seedNexus(ctx context.Context, tx *sql.Tx, defaultJobsURL string, origins []domain.TrustedNexusOrigin, at time.Time) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO nexus_origins_state (id, revision, updated_at, updated_by) VALUES (1, 1, $1, '')`, at); err != nil {
		return fmt.Errorf("seed nexus origins: %w", err)
	}
	if err := insertNexusOrigins(ctx, tx, origins); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE nexus_jobs SET nexus_url = $1 WHERE nexus_url = ''`, defaultJobsURL); err != nil {
		return fmt.Errorf("pin nexus jobs to their server: %w", err)
	}
	return nil
}

// SeedRuntimeSettings implements domain.RuntimeSettingsStore.
func (s *Store) SeedRuntimeSettings(ctx context.Context, set domain.RuntimeSettings, origins []domain.TrustedNexusOrigin, at time.Time) (bool, error) {
	set, err := checkSettings(set)
	if err != nil {
		return false, err
	}
	at = domain.NormalizeTimestamp(at)
	return s.settingsSeed(ctx, func(tx *sql.Tx) (sql.Result, error) {
		return tx.ExecContext(ctx, `INSERT INTO runtime_settings
				(id, initialized, nexus_initialized, worker_timeout_seeded, saved_revision, updated_at, updated_by, `+runtimeSettingsColumns+`)
			VALUES (1, TRUE, TRUE, TRUE, 1, $1, '', $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
			ON CONFLICT (id) DO NOTHING`, append([]any{at}, runtimeSettingsArgs(set)...)...)
	}, set.Nexus, origins, at)
}

// ImportNexusSettings implements domain.RuntimeSettingsStore.
func (s *Store) ImportNexusSettings(ctx context.Context, seed domain.NexusSeed, at time.Time) (bool, error) {
	n, err := seed.Settings.Canonical()
	if err != nil {
		return false, err
	}
	at = domain.NormalizeTimestamp(at)
	return s.settingsSeed(ctx, func(tx *sql.Tx) (sql.Result, error) {
		return tx.ExecContext(ctx, `UPDATE runtime_settings SET nexus_initialized = TRUE, saved_revision = saved_revision + 1, updated_at = $1, updated_by = '',
				nexus_vm_image = $2, nexus_network = $3, nexus_worker_shares = $4, nexus_urls = $5, default_nexus_jobs_url = $6,
				scoped_nexus_jobs_urls = $7, nexus_webhook_subscriptions = $8
			WHERE id = 1 AND initialized AND NOT nexus_initialized`, append([]any{at}, nexusSettingsArgs(n)...)...)
	}, n, seed.Origins, at)
}

// ImportWorkerTimeout implements domain.RuntimeSettingsStore.
func (s *Store) ImportWorkerTimeout(ctx context.Context, seconds uint32, at time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE runtime_settings SET worker_timeout_seeded = TRUE, worker_timeout_seconds = $1,
			saved_revision = saved_revision + 1, updated_at = $2, updated_by = ''
		WHERE id = 1 AND initialized AND NOT worker_timeout_seeded`, int64(seconds), domain.NormalizeTimestamp(at))
	if err != nil {
		return false, fmt.Errorf("import worker timeout: %w", err)
	}
	rows, err := res.RowsAffected()
	return rows > 0, err
}

// settingsSeed runs store, and if that changed the row, the rest of a seed, in one
// transaction.
func (s *Store) settingsSeed(ctx context.Context, store func(*sql.Tx) (sql.Result, error), n domain.NexusSettings, origins []domain.TrustedNexusOrigin, at time.Time) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin seed of the runtime settings: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := store(tx)
	if err != nil {
		return false, fmt.Errorf("seed runtime settings: %w", err)
	}
	if rows, err := res.RowsAffected(); err != nil || rows == 0 {
		return false, err
	}
	if err := seedNexus(ctx, tx, n.DefaultJobsURL, origins, at); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit seed of the runtime settings: %w", err)
	}
	return true, nil
}

// ChangeRuntimeSettings implements domain.RuntimeSettingsStore. The row
// lock keeps changes apart.
func (s *Store) ChangeRuntimeSettings(ctx context.Context, decide func(domain.RuntimeSettingsState) (*domain.RuntimeSettingsUpdate, error)) (*domain.RuntimeSettingsState, *domain.AuditEvent, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("begin runtime settings change: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	cur, err := getRuntimeSettings(ctx, tx, " FOR UPDATE")
	if err != nil {
		return nil, nil, err
	}
	up, err := decide(*cur)
	if err != nil || up == nil {
		return cur, nil, err
	}
	next := &domain.RuntimeSettingsState{Settings: up.Settings, Revision: cur.Revision + 1, UpdatedAt: domain.NormalizeTimestamp(up.UpdatedAt), UpdatedBy: up.UpdatedBy, NexusSeeded: cur.NexusSeeded, WorkerTimeoutSeeded: cur.WorkerTimeoutSeeded}
	if _, err := tx.ExecContext(ctx, `UPDATE runtime_settings SET saved_revision = $1, updated_at = $2, updated_by = $3,
			auto_switch = $4, wake_controller = $5, advertise_notification_path = $6, worker_timeout_seconds = $7,
			nexus_vm_image = $8, nexus_network = $9, nexus_worker_shares = $10, nexus_urls = $11, default_nexus_jobs_url = $12,
			scoped_nexus_jobs_urls = $13, nexus_webhook_subscriptions = $14 WHERE id = 1`,
		append([]any{int64(next.Revision), next.UpdatedAt, next.UpdatedBy}, runtimeSettingsArgs(up.Settings)...)...); err != nil {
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

func getNexusOrigins(ctx context.Context, q settingsQuerier, lock string) (*domain.NexusOriginsState, error) {
	var st domain.NexusOriginsState
	var revision int64
	err := q.QueryRowContext(ctx, `SELECT revision, updated_at, updated_by FROM nexus_origins_state WHERE id = 1`+lock).Scan(&revision, &st.UpdatedAt, &st.UpdatedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: nexus origins", domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get nexus origins: %w", err)
	}
	st.Revision, st.UpdatedAt = uint64(revision), st.UpdatedAt.UTC()
	rows, err := q.QueryContext(ctx, `SELECT url, purpose, credential FROM nexus_origins`)
	if err != nil {
		return nil, fmt.Errorf("list nexus origins: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var o domain.TrustedNexusOrigin
		if err := rows.Scan(&o.URL, &o.Purpose, &o.Credential); err != nil {
			return nil, fmt.Errorf("scan nexus origin: %w", err)
		}
		st.Origins = append(st.Origins, o)
	}
	domain.SortNexusOrigins(st.Origins) // not by the collation of the database
	return &st, rows.Err()
}

func insertNexusOrigins(ctx context.Context, tx *sql.Tx, origins []domain.TrustedNexusOrigin) error {
	for _, o := range origins {
		if _, err := tx.ExecContext(ctx, `INSERT INTO nexus_origins (url, purpose, credential) VALUES ($1, $2, $3)`, o.URL, int(o.Purpose), int(o.Credential)); err != nil {
			return fmt.Errorf("store nexus origin: %w", err)
		}
	}
	return nil
}

// GetNexusOrigins implements domain.NexusOriginsStore. The revision and the
// approvals are read together.
func (s *Store) GetNexusOrigins(ctx context.Context) (*domain.NexusOriginsState, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin read of nexus origins: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return getNexusOrigins(ctx, tx, "")
}

// ChangeNexusOrigins implements domain.NexusOriginsStore.
func (s *Store) ChangeNexusOrigins(ctx context.Context, decide func(domain.NexusOriginsState) (*domain.NexusOriginsUpdate, error)) (*domain.NexusOriginsState, *domain.AuditEvent, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("begin nexus origins change: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	cur, err := getNexusOrigins(ctx, tx, " FOR UPDATE")
	if err != nil {
		return nil, nil, err
	}
	up, err := decide(*cur)
	if err != nil || up == nil {
		return cur, nil, err
	}
	next := &domain.NexusOriginsState{Origins: up.Origins, Revision: cur.Revision + 1, UpdatedAt: domain.NormalizeTimestamp(up.UpdatedAt), UpdatedBy: up.UpdatedBy}
	if _, err := tx.ExecContext(ctx, `DELETE FROM nexus_origins`); err != nil {
		return nil, nil, fmt.Errorf("replace nexus origins: %w", err)
	}
	if err := insertNexusOrigins(ctx, tx, up.Origins); err != nil {
		return nil, nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE nexus_origins_state SET revision = $1, updated_at = $2, updated_by = $3 WHERE id = 1`,
		int64(next.Revision), next.UpdatedAt, next.UpdatedBy); err != nil {
		return nil, nil, fmt.Errorf("store nexus origins: %w", err)
	}
	if err := insertAuditEvent(ctx, tx, up.Audit); err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, fmt.Errorf("commit nexus origins change: %w", err)
	}
	return next, up.Audit, nil
}
