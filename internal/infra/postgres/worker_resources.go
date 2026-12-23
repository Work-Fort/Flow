// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// ListWorkerResources implements domain.WorkerResourceStore.
func (s *Store) ListWorkerResources(ctx context.Context) ([]*domain.WorkerResource, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT r.kind, r.name, r.updated_by, r.updated_at, o.owner_kind, o.owner_id
		FROM worker_resources r LEFT JOIN worker_resource_owners o ON o.kind = r.kind AND o.name = r.name
		ORDER BY r.kind, r.name, o.owner_kind, o.owner_id`)
	if err != nil {
		return nil, fmt.Errorf("list worker resources: %w", err)
	}
	defer rows.Close()
	var out []*domain.WorkerResource
	for rows.Next() {
		var r domain.WorkerResource
		var ownerKind, ownerID sql.NullString
		if err := rows.Scan(&r.Kind, &r.Name, &r.UpdatedBy, &r.UpdatedAt, &ownerKind, &ownerID); err != nil {
			return nil, fmt.Errorf("scan worker resource: %w", err)
		}
		if n := len(out); n == 0 || out[n-1].WorkerResourceRef != r.WorkerResourceRef {
			out = append(out, &r)
		}
		if ownerKind.Valid {
			last := out[len(out)-1]
			last.Owners = append(last.Owners, domain.WorkerResourceOwner{Kind: domain.WorkerResourceOwnerKind(ownerKind.String), ID: ownerID.String})
		}
	}
	return out, rows.Err()
}

// PutWorkerResource implements domain.WorkerResourceStore.
func (s *Store) PutWorkerResource(ctx context.Context, r *domain.WorkerResource) ([]domain.WorkerResourceOwner, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin worker resource change: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `LOCK TABLE worker_resources IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return nil, fmt.Errorf("lock worker resources: %w", err)
	}
	previous, err := workerResourceOwners(ctx, tx, r.WorkerResourceRef)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM worker_resources WHERE kind = $1 AND name = $2`, string(r.Kind), r.Name); err != nil {
		return nil, fmt.Errorf("replace worker resource: %w", err)
	}
	if len(r.Owners) > 0 {
		if err := insertWorkerResource(ctx, tx, r); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit worker resource change: %w", err)
	}
	return previous, nil
}

func workerResourceOwners(ctx context.Context, tx *sql.Tx, ref domain.WorkerResourceRef) ([]domain.WorkerResourceOwner, error) {
	rows, err := tx.QueryContext(ctx, `SELECT owner_kind, owner_id FROM worker_resource_owners WHERE kind = $1 AND name = $2 ORDER BY owner_kind, owner_id`, string(ref.Kind), ref.Name)
	if err != nil {
		return nil, fmt.Errorf("get worker resource owners: %w", err)
	}
	defer rows.Close()
	var out []domain.WorkerResourceOwner
	for rows.Next() {
		var o domain.WorkerResourceOwner
		if err := rows.Scan(&o.Kind, &o.ID); err != nil {
			return nil, fmt.Errorf("scan worker resource owner: %w", err)
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func insertWorkerResource(ctx context.Context, tx *sql.Tx, r *domain.WorkerResource) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO worker_resources (kind, name, updated_by, updated_at) VALUES ($1, $2, $3, $4)`,
		string(r.Kind), r.Name, r.UpdatedBy, r.UpdatedAt.UTC()); err != nil {
		return fmt.Errorf("store worker resource %s: %w", r.WorkerResourceRef, err)
	}
	for _, o := range domain.SortWorkerResourceOwners(r.Owners) {
		if _, err := tx.ExecContext(ctx, `INSERT INTO worker_resource_owners (kind, name, owner_kind, owner_id) VALUES ($1, $2, $3, $4)`,
			string(r.Kind), r.Name, string(o.Kind), o.ID); err != nil {
			return fmt.Errorf("store owner of worker resource %s: %w", r.WorkerResourceRef, err)
		}
	}
	return nil
}

// WorkerResourcesImported implements domain.WorkerResourceStore.
func (s *Store) WorkerResourcesImported(ctx context.Context) (bool, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM worker_resource_import`).Scan(&n); err != nil {
		return false, fmt.Errorf("get worker resource import: %w", err)
	}
	return n > 0, nil
}

// ImportWorkerResources implements domain.WorkerResourceStore.
func (s *Store) ImportWorkerResources(ctx context.Context, list []*domain.WorkerResource) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin worker resource import: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `LOCK TABLE worker_resources IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return false, fmt.Errorf("lock worker resources: %w", err)
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO worker_resource_import (id, imported_at) VALUES (1, $1) ON CONFLICT (id) DO NOTHING`, time.Now().UTC())
	if err != nil {
		return false, fmt.Errorf("mark worker resource import: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	for _, r := range list {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM worker_resources WHERE kind = $1 AND name = $2`, string(r.Kind), r.Name).Scan(&n); err != nil {
			return false, fmt.Errorf("look up worker resource %s: %w", r.WorkerResourceRef, err)
		}
		if n > 0 {
			continue
		}
		if err := insertWorkerResource(ctx, tx, r); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit worker resource import: %w", err)
	}
	return true, nil
}
