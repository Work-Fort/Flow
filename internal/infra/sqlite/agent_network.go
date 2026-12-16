// SPDX-License-Identifier: Apache-2.0
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/Work-Fort/Flow/internal/domain"
)

func getAgentNetwork(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}) (domain.AgentNetwork, error) {
	var n domain.AgentNetwork
	err := q.QueryRowContext(ctx, `SELECT http_proxy, https_proxy, no_proxy, ca_bundle FROM agent_network`).
		Scan(&n.HTTPProxy, &n.HTTPSProxy, &n.NoProxy, &n.CABundle)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return domain.AgentNetwork{}, fmt.Errorf("get network settings: %w", err)
	}
	return n, nil
}

// GetAgentNetwork implements domain.AgentNetworkStore.
func (s *Store) GetAgentNetwork(ctx context.Context) (domain.AgentNetwork, error) {
	return getAgentNetwork(ctx, s.db)
}

// PutAgentNetwork implements domain.AgentNetworkStore. Transactions take the
// write lock when they begin, so previous is what this call replaced.
func (s *Store) PutAgentNetwork(ctx context.Context, n domain.AgentNetwork) (domain.AgentNetwork, error) {
	if err := s.restrictFiles(ctx); err != nil { // before a password is written
		return domain.AgentNetwork{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.AgentNetwork{}, fmt.Errorf("begin network settings change: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	previous, err := getAgentNetwork(ctx, tx)
	if err != nil {
		return domain.AgentNetwork{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO agent_network (id, http_proxy, https_proxy, no_proxy, ca_bundle) VALUES (1, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET http_proxy = excluded.http_proxy, https_proxy = excluded.https_proxy, no_proxy = excluded.no_proxy, ca_bundle = excluded.ca_bundle`,
		n.HTTPProxy.Reveal(), n.HTTPSProxy.Reveal(), n.NoProxy, n.CABundle); err != nil {
		return domain.AgentNetwork{}, fmt.Errorf("store network settings: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return domain.AgentNetwork{}, fmt.Errorf("commit network settings change: %w", err)
	}
	return previous, nil
}
