// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlquery"
)

func (s *Store) setupGrants() sqlquery.SetupGrants {
	return sqlquery.SetupGrants{DB: s.db, Postgres: true, InsertAudit: func(ctx context.Context, tx sqlquery.Execer, e *domain.AuditEvent) error {
		return insertAuditEvent(ctx, tx, e)
	}}
}

func (s *Store) ListSetupGrantRules(ctx context.Context) ([]domain.SetupGrantRule, int64, error) {
	return s.setupGrants().Rules(ctx)
}

func (s *Store) GetSetupGrantRule(ctx context.Context, service, operation string) (*domain.SetupGrantRule, error) {
	return s.setupGrants().Rule(ctx, service, operation)
}

func (s *Store) GetSetupGrantReplay(ctx context.Context, key domain.SetupGrantReplayKey) (string, string, error) {
	return s.setupGrants().Replay(ctx, key)
}

func (s *Store) ChangeSetupGrantRules(ctx context.Context, in domain.SetupGrantRuleChange) (string, *domain.AuditEvent, error) {
	return s.setupGrants().Change(ctx, in)
}

func (s *Store) SuspendSetupGrantRule(ctx context.Context, in domain.SetupGrantSuspend) (bool, error) {
	return s.setupGrants().Suspend(ctx, in)
}

func (s *Store) HasSetupGrantPath(ctx context.Context, service, operation string) (bool, error) {
	return s.setupGrants().HasPath(ctx, service, operation)
}

func (s *Store) GetSetupGrantState(ctx context.Context, key domain.SetupGrantKey) (domain.SetupGrantState, error) {
	return s.setupGrants().State(ctx, key)
}

func (s *Store) IssueSetupGrant(ctx context.Context, in domain.SetupGrantIssue) (domain.SetupGrantState, bool, error) {
	return s.setupGrants().Issue(ctx, in)
}

func (s *Store) ListSetupGrants(ctx context.Context, f domain.SetupGrantFilter) ([]domain.SetupGrant, error) {
	return s.setupGrants().List(ctx, f)
}

func (s *Store) RevokeSetupGrants(ctx context.Context, in domain.SetupGrantRevocation) ([]domain.SetupGrantKey, *domain.AuditEvent, error) {
	return s.setupGrants().Revoke(ctx, in)
}
