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

const apiKeyCols = "id, name, principal, project, groups, key_hash, expires_at, revoked_at, created_at, agent"

func (s *Store) CreateAPIKey(ctx context.Context, k *domain.APIKey) error {
	return insertAPIKey(ctx, s.db, k)
}

func insertAPIKey(ctx context.Context, q execer, k *domain.APIKey) error {
	if k.CreatedAt.IsZero() {
		k.CreatedAt = time.Now().UTC()
	}
	groups := k.Groups
	if groups == nil {
		groups = []string{}
	}
	groupsJSON, _ := json.Marshal(groups)

	var expires, revoked sql.NullTime
	if k.ExpiresAt != nil {
		expires = sql.NullTime{Time: k.ExpiresAt.UTC(), Valid: true}
	}
	if k.RevokedAt != nil {
		revoked = sql.NullTime{Time: k.RevokedAt.UTC(), Valid: true}
	}

	_, err := q.ExecContext(ctx,
		`INSERT INTO api_keys (`+apiKeyCols+`) VALUES ($1,$2,$3,$4,$5::jsonb,$6,$7,$8,$9,$10)`,
		k.ID, k.Name, k.Principal, k.Project, string(groupsJSON), k.KeyHash, expires, revoked, k.CreatedAt.UTC(), k.Agent)
	if err != nil {
		if isUniqueViolation(err) {
			return fmt.Errorf("%w: api key %s", domain.ErrAlreadyExists, k.ID)
		}
		return fmt.Errorf("insert api key: %w", err)
	}
	return nil
}

func (s *Store) GetAPIKeyByHash(ctx context.Context, keyHash string) (*domain.APIKey, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+apiKeyCols+` FROM api_keys WHERE key_hash = $1`, keyHash)
	k, err := scanAPIKey(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: api key", domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get api key: %w", err)
	}
	return k, nil
}

func (s *Store) ListAPIKeys(ctx context.Context) ([]*domain.APIKey, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+apiKeyCols+` FROM api_keys ORDER BY created_at DESC, id ASC`)
	if err != nil {
		return nil, fmt.Errorf("list api keys: %w", err)
	}
	defer rows.Close()
	var out []*domain.APIKey
	for rows.Next() {
		k, err := scanAPIKey(rows)
		if err != nil {
			return nil, fmt.Errorf("scan api key: %w", err)
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

func (s *Store) RevokeAPIKey(ctx context.Context, id string, revokedAt time.Time) error {
	if revokedAt.IsZero() {
		revokedAt = time.Now().UTC()
	}
	res, err := s.db.ExecContext(ctx, `UPDATE api_keys SET revoked_at = $1 WHERE id = $2`, revokedAt.UTC(), id)
	if err != nil {
		return fmt.Errorf("revoke api key: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("%w: api key %s", domain.ErrNotFound, id)
	}
	return nil
}

type apiKeyScanner interface {
	Scan(dest ...any) error
}

func scanAPIKey(sc apiKeyScanner) (*domain.APIKey, error) {
	var (
		k          domain.APIKey
		groupsJSON string
		expires    sql.NullTime
		revoked    sql.NullTime
	)
	if err := sc.Scan(&k.ID, &k.Name, &k.Principal, &k.Project, &groupsJSON, &k.KeyHash, &expires, &revoked, &k.CreatedAt, &k.Agent); err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(groupsJSON), &k.Groups)
	if expires.Valid {
		t := expires.Time
		k.ExpiresAt = &t
	}
	if revoked.Valid {
		t := revoked.Time
		k.RevokedAt = &t
	}
	return &k, nil
}
