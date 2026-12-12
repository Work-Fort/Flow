// SPDX-License-Identifier: GPL-2.0-only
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

const botCols = "id, project_id, api_key_hash, api_key_id, hive_role_assignments, created_at, updated_at"

func (s *Store) CreateBot(ctx context.Context, b *domain.Bot) error {
	now := time.Now().UTC()
	if b.CreatedAt.IsZero() {
		b.CreatedAt = now
	}
	if b.UpdatedAt.IsZero() {
		b.UpdatedAt = now
	}
	rolesJSON, _ := json.Marshal(b.HiveRoleAssignments)
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO bots (`+botCols+`) VALUES ($1,$2,$3,$4,$5::jsonb,$6,$7)`,
		b.ID, b.ProjectID, b.APIKeyHash, b.APIKeyID,
		string(rolesJSON), b.CreatedAt, b.UpdatedAt)
	if err != nil {
		if isUniqueViolation(err) {
			return fmt.Errorf("%w: bot for project %s", domain.ErrAlreadyExists, b.ProjectID)
		}
		return fmt.Errorf("insert bot: %w", err)
	}
	return nil
}

func (s *Store) GetBotByID(ctx context.Context, id string) (*domain.Bot, error) {
	return s.scanBot(ctx, `SELECT `+botCols+` FROM bots WHERE id = $1`, id, "bot "+id)
}

func (s *Store) GetBotByProject(ctx context.Context, projectID string) (*domain.Bot, error) {
	return s.scanBot(ctx, `SELECT `+botCols+` FROM bots WHERE project_id = $1`, projectID, "bot for project "+projectID)
}

func (s *Store) GetBotByKeyHash(ctx context.Context, keyHash string) (*domain.Bot, error) {
	return s.scanBot(ctx, `SELECT `+botCols+` FROM bots WHERE api_key_hash = $1`, keyHash, "bot for key hash")
}

func (s *Store) scanBot(ctx context.Context, query, arg, notFoundLabel string) (*domain.Bot, error) {
	var b domain.Bot
	var roles string
	var created, updated time.Time
	err := s.db.QueryRowContext(ctx, query, arg).Scan(
		&b.ID, &b.ProjectID, &b.APIKeyHash, &b.APIKeyID,
		&roles, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: %s", domain.ErrNotFound, notFoundLabel)
	}
	if err != nil {
		return nil, fmt.Errorf("get %s: %w", notFoundLabel, err)
	}
	_ = json.Unmarshal([]byte(roles), &b.HiveRoleAssignments)
	b.CreatedAt = created
	b.UpdatedAt = updated
	return &b, nil
}

func (s *Store) UpdateBot(ctx context.Context, b *domain.Bot) error {
	b.UpdatedAt = time.Now().UTC()
	rolesJSON, _ := json.Marshal(b.HiveRoleAssignments)
	res, err := s.db.ExecContext(ctx,
		`UPDATE bots SET api_key_hash=$1, api_key_id=$2, hive_role_assignments=$3::jsonb, updated_at=$4 WHERE id=$5`,
		b.APIKeyHash, b.APIKeyID, string(rolesJSON), b.UpdatedAt, b.ID)
	if err != nil {
		return fmt.Errorf("update bot: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("%w: bot %s", domain.ErrNotFound, b.ID)
	}
	return nil
}

func (s *Store) DeleteBotByProject(ctx context.Context, projectID string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM bots WHERE project_id = $1`, projectID)
	if err != nil {
		return fmt.Errorf("delete bot: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("%w: bot for project %s", domain.ErrNotFound, projectID)
	}
	return nil
}
