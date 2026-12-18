// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

const agentProviderCols = "id, name, kind, model, base_url, auth, ca_cert, secret, generation, status, status_changed_at, is_default, created_at, updated_at"

func scanAgentProvider(row interface{ Scan(...any) error }) (*domain.AgentProvider, error) {
	var p domain.AgentProvider
	err := row.Scan(&p.ID, &p.Name, &p.Kind, &p.Model, &p.BaseURL, &p.Auth, &p.CACert, &p.Secret, &p.Generation, &p.Status, &p.StatusChangedAt, &p.IsDefault, &p.CreatedAt, &p.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// agentProviderTx runs fn in a transaction that holds off other writers, so that
// fn sees no concurrent change.
func (s *Store) agentProviderTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin agent provider change: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `LOCK TABLE agent_providers IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return fmt.Errorf("lock agent providers: %w", err)
	}
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit agent provider change: %w", err)
	}
	return nil
}

func getAgentProvider(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, id string) (*domain.AgentProvider, error) {
	p, err := scanAgentProvider(q.QueryRowContext(ctx, `SELECT `+agentProviderCols+` FROM agent_providers WHERE id = $1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: agent provider %q", domain.ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("get agent provider: %w", err)
	}
	return p, nil
}

// CreateAgentProvider implements domain.AgentProviderStore.
func (s *Store) CreateAgentProvider(ctx context.Context, p *domain.AgentProvider) error {
	return s.agentProviderTx(ctx, func(tx *sql.Tx) error {
		var others int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM agent_providers`).Scan(&others); err != nil {
			return fmt.Errorf("count agent providers: %w", err)
		}
		p.IsDefault = others == 0
		p.CreatedAt = domain.NormalizeTimestamp(time.Now())
		p.UpdatedAt = p.CreatedAt
		p.Status, p.StatusChangedAt = p.Kind.InitialStatus(), p.CreatedAt
		_, err := tx.ExecContext(ctx, `INSERT INTO agent_providers (`+agentProviderCols+`) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)`,
			p.ID, p.Name, string(p.Kind), p.Model, p.BaseURL, string(p.Auth), p.CACert, p.Secret.Reveal(), p.Generation, string(p.Status), p.StatusChangedAt, p.IsDefault, p.CreatedAt, p.UpdatedAt)
		if isUniqueViolation(err) {
			return fmt.Errorf("%w: agent provider %q", domain.ErrAlreadyExists, p.Name)
		}
		if err != nil {
			return fmt.Errorf("insert agent provider: %w", err)
		}
		return nil
	})
}

// GetAgentProvider implements domain.AgentProviderStore.
func (s *Store) GetAgentProvider(ctx context.Context, id string) (*domain.AgentProvider, error) {
	return getAgentProvider(ctx, s.db, id)
}

// ListAgentProviders implements domain.AgentProviderStore.
func (s *Store) ListAgentProviders(ctx context.Context) ([]*domain.AgentProvider, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+agentProviderCols+` FROM agent_providers ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("list agent providers: %w", err)
	}
	defer rows.Close()
	var out []*domain.AgentProvider
	for rows.Next() {
		p, err := scanAgentProvider(rows)
		if err != nil {
			return nil, fmt.Errorf("scan agent provider: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// UpdateAgentProvider implements domain.AgentProviderStore.
func (s *Store) UpdateAgentProvider(ctx context.Context, id string, patch *domain.AgentProviderPatch) (*domain.AgentProvider, error) {
	var p *domain.AgentProvider
	err := s.agentProviderTx(ctx, func(tx *sql.Tx) (err error) {
		if p, err = getAgentProvider(ctx, tx, id); err != nil {
			return err
		}
		status := p.Status
		if err := patch.Apply(p); err != nil {
			return err
		}
		p.UpdatedAt = domain.NextUpdatedAt(p.UpdatedAt)
		if p.Status != status {
			p.StatusChangedAt = p.UpdatedAt
		}
		_, err = tx.ExecContext(ctx,
			`UPDATE agent_providers SET name = $1, model = $2, base_url = $3, auth = $4, ca_cert = $5, secret = $6, generation = $7, status = $8, status_changed_at = $9, updated_at = $10 WHERE id = $11`,
			p.Name, p.Model, p.BaseURL, string(p.Auth), p.CACert, p.Secret.Reveal(), p.Generation, string(p.Status), p.StatusChangedAt, p.UpdatedAt, id)
		if isUniqueViolation(err) {
			return fmt.Errorf("%w: agent provider %q", domain.ErrAlreadyExists, p.Name)
		}
		if err != nil {
			return fmt.Errorf("update agent provider: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return p, nil
}

// SetAgentProviderStatus implements domain.AgentProviderStore.
func (s *Store) SetAgentProviderStatus(ctx context.Context, id string, generation int64, status domain.AgentProviderStatus) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE agent_providers SET status = $1, status_changed_at = $2 WHERE id = $3 AND generation = $4 AND status <> $5`,
		string(status), domain.NormalizeTimestamp(time.Now()), id, generation, string(status))
	if err != nil {
		return false, fmt.Errorf("set agent provider status: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("set agent provider status: %w", err)
	}
	return n > 0, nil
}

// MarkAgentProviderSignedIn implements domain.AgentProviderStore.
func (s *Store) MarkAgentProviderSignedIn(ctx context.Context, id string) (*domain.AgentProvider, error) {
	var p *domain.AgentProvider
	err := s.agentProviderTx(ctx, func(tx *sql.Tx) (err error) {
		if p, err = getAgentProvider(ctx, tx, id); err != nil {
			return err
		}
		if !p.Kind.IsSignIn() {
			return fmt.Errorf("%w: agent provider %q is a %s provider, which has no sign-in", domain.ErrValidation, p.Name, p.Kind)
		}
		p.UpdatedAt = domain.NextUpdatedAt(p.UpdatedAt)
		p.Generation++
		p.Status, p.StatusChangedAt = domain.AgentProviderReady, p.UpdatedAt
		if _, err := tx.ExecContext(ctx, `UPDATE agent_providers SET generation = generation + 1, status = $1, status_changed_at = $2, updated_at = $3 WHERE id = $4`,
			string(p.Status), p.StatusChangedAt, p.UpdatedAt, id); err != nil {
			return fmt.Errorf("mark agent provider signed in: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return p, nil
}

// DeleteAgentProvider implements domain.AgentProviderStore.
func (s *Store) DeleteAgentProvider(ctx context.Context, id string) error {
	return s.agentProviderTx(ctx, func(tx *sql.Tx) error {
		p, err := getAgentProvider(ctx, tx, id)
		if err != nil {
			return err
		}
		if p.IsDefault {
			var all int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM agent_providers`).Scan(&all); err != nil {
				return fmt.Errorf("count agent providers: %w", err)
			}
			if all > 1 {
				return fmt.Errorf("%w: agent provider %q is the default; make another one the default first", domain.ErrHasDependencies, p.Name)
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM agent_providers WHERE id = $1`, id); err != nil {
			return fmt.Errorf("delete agent provider: %w", err)
		}
		return nil
	})
}

// SetDefaultAgentProvider implements domain.AgentProviderStore.
func (s *Store) SetDefaultAgentProvider(ctx context.Context, id string) error {
	return s.agentProviderTx(ctx, func(tx *sql.Tx) error {
		if _, err := getAgentProvider(ctx, tx, id); err != nil {
			return err
		}
		// Two statements: the index allows one default at any moment.
		if _, err := tx.ExecContext(ctx, `UPDATE agent_providers SET is_default = FALSE WHERE is_default`); err != nil {
			return fmt.Errorf("clear default agent provider: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE agent_providers SET is_default = TRUE WHERE id = $1`, id); err != nil {
			return fmt.Errorf("set default agent provider: %w", err)
		}
		return nil
	})
}
