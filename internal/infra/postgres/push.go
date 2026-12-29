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

// PushSenderKey returns the sender key; the first call makes it.
func (s *Store) PushSenderKey(ctx context.Context) (domain.PushSenderKey, error) {
	k, err := s.readPushSenderKey(ctx)
	if !errors.Is(err, sql.ErrNoRows) {
		return k, err
	}
	fresh, err := domain.NewPushSenderKey()
	if err != nil {
		return domain.PushSenderKey{}, err
	}
	// Whoever comes first wins; everyone reads that key.
	if _, err := s.db.ExecContext(ctx, q(`INSERT INTO push_sender_key (singleton, key_id, seed, created_at) VALUES (1, ?, ?, ?)
		ON CONFLICT (singleton) DO NOTHING`), fresh.ID, fresh.Seed.Reveal(), fresh.CreatedAt); err != nil {
		return domain.PushSenderKey{}, fmt.Errorf("store push sender key: %w", err)
	}
	return s.readPushSenderKey(ctx)
}

func (s *Store) readPushSenderKey(ctx context.Context) (domain.PushSenderKey, error) {
	var k domain.PushSenderKey
	var seed string
	if err := s.db.QueryRowContext(ctx, `SELECT key_id, seed, created_at FROM push_sender_key`).Scan(&k.ID, &seed, &k.CreatedAt); err != nil {
		return domain.PushSenderKey{}, fmt.Errorf("get push sender key: %w", err)
	}
	k.Seed, k.CreatedAt = domain.Secret(seed), k.CreatedAt.UTC()
	return k, nil
}

const pushColumns = `issuer, subject, username, project, groups_json, registration_id, generation, transport,
	COALESCE(wake_token, endpoint_url), device_label, created_at, expires_at, woken_id, wake_key, wake_up_to`

func scanPushRegistration(row interface{ Scan(...any) error }) (*domain.PushRegistration, error) {
	var r domain.PushRegistration
	var target, groups string
	var expires sql.NullTime
	if err := row.Scan(&r.Owner.Issuer, &r.Owner.Subject, &r.Owner.Username, &r.Owner.Project, &groups, &r.ID, &r.Generation, &r.Transport,
		&target, &r.DeviceLabel, &r.CreatedAt, &expires, &r.WokenID, &r.WakeKey, &r.WakeUpTo); err != nil {
		return nil, err
	}
	r.Target = domain.Secret(target)
	r.CreatedAt = r.CreatedAt.UTC()
	if expires.Valid {
		t := expires.Time.UTC()
		r.ExpiresAt = &t
	}
	if err := json.Unmarshal([]byte(groups), &r.Owner.Groups); err != nil {
		return nil, fmt.Errorf("groups: %w", err)
	}
	return &r, nil
}

func (s *Store) queryPushRegistrations(ctx context.Context, query string, args ...any) ([]domain.PushRegistration, error) {
	rows, err := s.db.QueryContext(ctx, q(query), args...)
	if err != nil {
		return nil, fmt.Errorf("list push registrations: %w", err)
	}
	defer rows.Close()
	var out []domain.PushRegistration
	for rows.Next() {
		r, err := scanPushRegistration(rows)
		if err != nil {
			return nil, fmt.Errorf("scan push registration: %w", err)
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

func pushGroups(o domain.PushOwner) (string, error) {
	if o.Groups == nil {
		o.Groups = []string{}
	}
	b, err := json.Marshal(o.Groups)
	return string(b), err
}

// SavePushRegistration adds or replaces a registration of its owner.
func (s *Store) SavePushRegistration(ctx context.Context, r domain.PushRegistration, now time.Time) (*domain.PushRegistration, error) {
	fail := func(err error) (*domain.PushRegistration, error) {
		return nil, fmt.Errorf("save push registration: %w", err)
	}
	groups, err := pushGroups(r.Owner)
	if err != nil {
		return fail(err)
	}
	var wakeToken, endpoint, expires any
	if r.Transport == domain.PushTransportUnifiedPush {
		endpoint = r.Target.Reveal()
	} else {
		wakeToken = r.Target.Reveal()
	}
	if r.ExpiresAt != nil {
		expires = domain.NormalizeTimestamp(*r.ExpiresAt)
	}
	now = domain.NormalizeTimestamp(now)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fail(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, q(`DELETE FROM push_registrations WHERE issuer = ? AND subject = ? AND expires_at <= ?`),
		r.Owner.Issuer, r.Owner.Subject, now); err != nil {
		return fail(err)
	}
	var others int
	if err := tx.QueryRowContext(ctx, q(`SELECT COUNT(*) FROM push_registrations WHERE issuer = ? AND subject = ? AND registration_id <> ?`),
		r.Owner.Issuer, r.Owner.Subject, r.ID).Scan(&others); err != nil {
		return fail(err)
	}
	if others >= domain.MaxPushRegistrations {
		return nil, domain.ErrTooManyPushRegistrations
	}
	stored, err := scanPushRegistration(tx.QueryRowContext(ctx, q(`INSERT INTO push_registrations AS r
		(issuer, subject, registration_id, username, project, groups_json, generation, transport, wake_token, endpoint_url,
			device_label, created_at, expires_at, woken_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, (SELECT COALESCE(MAX(id), 0) FROM notifications))
		ON CONFLICT (issuer, subject, registration_id) DO UPDATE SET
			username = excluded.username,
			project = excluded.project,
			groups_json = excluded.groups_json,
			generation = excluded.generation,
			transport = excluded.transport,
			wake_token = excluded.wake_token,
			endpoint_url = excluded.endpoint_url,
			device_label = excluded.device_label,
			expires_at = excluded.expires_at,
			suspended_at = CASE WHEN COALESCE(r.wake_token, r.endpoint_url) = COALESCE(excluded.wake_token, excluded.endpoint_url)
				THEN r.suspended_at END
		WHERE r.generation <= excluded.generation
		RETURNING `+pushColumns),
		r.Owner.Issuer, r.Owner.Subject, r.ID, r.Owner.Username, r.Owner.Project, groups, int64(r.Generation), string(r.Transport), wakeToken, endpoint,
		r.DeviceLabel, now, expires))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrPushStaleGeneration
	}
	if err != nil {
		return fail(err)
	}
	if err := tx.Commit(); err != nil {
		return fail(err)
	}
	return stored, nil
}

// ListPushRegistrations returns the owner's unexpired registrations, oldest
// first.
func (s *Store) ListPushRegistrations(ctx context.Context, o domain.PushOwner, now time.Time) ([]domain.PushRegistration, error) {
	return s.queryPushRegistrations(ctx, `SELECT `+pushColumns+` FROM push_registrations
		WHERE issuer = ? AND subject = ? AND (expires_at IS NULL OR expires_at > ?)
		ORDER BY created_at, registration_id`, o.Issuer, o.Subject, domain.NormalizeTimestamp(now))
}

// DeletePushRegistration removes a registration of its owner, if there is one.
func (s *Store) DeletePushRegistration(ctx context.Context, o domain.PushOwner, id string) error {
	if _, err := s.db.ExecContext(ctx, q(`DELETE FROM push_registrations WHERE issuer = ? AND subject = ? AND registration_id = ?`),
		o.Issuer, o.Subject, id); err != nil {
		return fmt.Errorf("delete push registration: %w", err)
	}
	return nil
}

// RefreshPushOwner stores the owner's latest sign-in in their registrations.
func (s *Store) RefreshPushOwner(ctx context.Context, o domain.PushOwner) error {
	groups, err := pushGroups(o)
	if err == nil {
		_, err = s.db.ExecContext(ctx, q(`UPDATE push_registrations SET username = ?, project = ?, groups_json = ?
			WHERE issuer = ? AND subject = ? AND (username <> ? OR project <> ? OR groups_json <> ?)`),
			o.Username, o.Project, groups, o.Issuer, o.Subject, o.Username, o.Project, groups)
	}
	if err != nil {
		return fmt.Errorf("refresh push owner: %w", err)
	}
	return nil
}

const pushTargets = `SELECT ` + pushColumns + ` FROM push_registrations
	WHERE suspended_at IS NULL AND (expires_at IS NULL OR expires_at > ?)`

// ListPushTargets returns the registrations that may be woken, by owner.
func (s *Store) ListPushTargets(ctx context.Context, now time.Time) ([]domain.PushRegistration, error) {
	return s.queryPushRegistrations(ctx, pushTargets+` ORDER BY issuer, subject, registration_id`, domain.NormalizeTimestamp(now))
}

// GetPushTarget returns a registration that may be woken.
func (s *Store) GetPushTarget(ctx context.Context, o domain.PushOwner, id string, now time.Time) (*domain.PushRegistration, error) {
	r, err := scanPushRegistration(s.db.QueryRowContext(ctx, q(pushTargets+` AND issuer = ? AND subject = ? AND registration_id = ?`),
		domain.NormalizeTimestamp(now), o.Issuer, o.Subject, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrPushRegistrationNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get push target: %w", err)
	}
	return r, nil
}

// BeginPushWake stores that a wake is under way, unless one already is.
func (s *Store) BeginPushWake(ctx context.Context, r domain.PushRegistration, key string, upTo int64) error {
	if _, err := s.db.ExecContext(ctx, q(`UPDATE push_registrations SET wake_key = ?, wake_up_to = ?
		WHERE issuer = ? AND subject = ? AND registration_id = ? AND generation = ? AND wake_key = ''`),
		key, upTo, r.Owner.Issuer, r.Owner.Subject, r.ID, int64(r.Generation)); err != nil {
		return fmt.Errorf("begin push wake: %w", err)
	}
	return nil
}

// FinishPushWake ends the wake with key.
func (s *Store) FinishPushWake(ctx context.Context, r domain.PushRegistration, key string) error {
	if _, err := s.db.ExecContext(ctx, q(`UPDATE push_registrations
		SET woken_id = CASE WHEN wake_up_to > woken_id THEN wake_up_to ELSE woken_id END, wake_key = '', wake_up_to = 0
		WHERE issuer = ? AND subject = ? AND registration_id = ? AND wake_key = ? AND wake_key <> ''`),
		r.Owner.Issuer, r.Owner.Subject, r.ID, key); err != nil {
		return fmt.Errorf("finish push wake: %w", err)
	}
	return nil
}

// DeletePushGrant removes r if its generation is still the stored one.
func (s *Store) DeletePushGrant(ctx context.Context, r domain.PushRegistration) (bool, error) {
	res, err := s.db.ExecContext(ctx, q(`DELETE FROM push_registrations
		WHERE issuer = ? AND subject = ? AND registration_id = ? AND generation = ?`),
		r.Owner.Issuer, r.Owner.Subject, r.ID, int64(r.Generation))
	if err != nil {
		return false, fmt.Errorf("delete push grant: %w", err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// SuspendPushGrant stops wakes with r's target if it is still the stored one.
func (s *Store) SuspendPushGrant(ctx context.Context, r domain.PushRegistration, now time.Time) error {
	if _, err := s.db.ExecContext(ctx, q(`UPDATE push_registrations SET suspended_at = ?
		WHERE issuer = ? AND subject = ? AND registration_id = ? AND generation = ? AND COALESCE(wake_token, endpoint_url) = ?`),
		domain.NormalizeTimestamp(now), r.Owner.Issuer, r.Owner.Subject, r.ID, int64(r.Generation), r.Target.Reveal()); err != nil {
		return fmt.Errorf("suspend push grant: %w", err)
	}
	return nil
}

// PruneExpiredPushRegistrations removes what expired before now.
func (s *Store) PruneExpiredPushRegistrations(ctx context.Context, now time.Time) error {
	if _, err := s.db.ExecContext(ctx, q(`DELETE FROM push_registrations WHERE expires_at <= ?`), domain.NormalizeTimestamp(now)); err != nil {
		return fmt.Errorf("prune push registrations: %w", err)
	}
	return nil
}
