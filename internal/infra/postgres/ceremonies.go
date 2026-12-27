// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"
	"database/sql"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlquery"
)

func newCeremonies(db *sql.DB) sqlquery.Ceremonies {
	return sqlquery.Ceremonies{DB: db, Postgres: true, IsUnique: isUniqueViolation,
		InsertAudit: func(ctx context.Context, tx *sql.Tx, e *domain.AuditEvent) error { return insertAuditEvent(ctx, tx, e) }}
}
