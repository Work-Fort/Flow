// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlquery"
)

func (s *Store) provisioning() sqlquery.Provisioning {
	return sqlquery.Provisioning{DB: s.db, Postgres: true, InsertProject: insertProject, InsertInstance: insertInstance}
}

func (s *Store) GetProvisioningOperation(ctx context.Context, key domain.ProvisioningKey) (*domain.ProvisioningOperation, error) {
	return s.provisioning().Operation(ctx, key)
}

func (s *Store) ProvisionResource(ctx context.Context, in *domain.ProvisionInput) (*domain.ProvisioningOperation, bool, error) {
	return s.provisioning().Create(ctx, in)
}

func (s *Store) DeleteProvisioned(ctx context.Context, in domain.ConditionalDelete) (bool, error) {
	return s.provisioning().Delete(ctx, in)
}

func (s *Store) EnableProvisionedInstance(ctx context.Context, instanceID string) error {
	return s.provisioning().Enable(ctx, instanceID)
}

func (s *Store) HiveProjectOf(ctx context.Context, projectID string) (string, error) {
	return s.provisioning().HiveProjectOf(ctx, projectID)
}
