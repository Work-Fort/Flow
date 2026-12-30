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

const policyCols = "revision, groups_json, rules_json, source, actor, comment, sha256, created_at, document, rolled_back_from"

func scanPolicyRevision(row interface{ Scan(...any) error }) (*domain.PolicyRevision, error) {
	var r domain.PolicyRevision
	var groups, rules string
	if err := row.Scan(&r.Revision, &groups, &rules, &r.Source, &r.Actor, &r.Comment, &r.SHA256, &r.CreatedAt, &r.Document, &r.RolledBackFrom); err != nil {
		return nil, err
	}
	r.GroupsJSON, r.RulesJSON = json.RawMessage(groups), json.RawMessage(rules)
	return &r, nil
}

// GetLatestPolicyRevision returns the highest revision.
func (s *Store) GetLatestPolicyRevision(ctx context.Context) (*domain.PolicyRevision, error) {
	r, err := scanPolicyRevision(s.db.QueryRowContext(ctx,
		`SELECT `+policyCols+` FROM policy_revisions ORDER BY revision DESC LIMIT 1`))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: no policy revision", domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get latest policy revision: %w", err)
	}
	return r, nil
}

// GetPolicyRevision returns one revision.
func (s *Store) GetPolicyRevision(ctx context.Context, revision int64) (*domain.PolicyRevision, error) {
	r, err := scanPolicyRevision(s.db.QueryRowContext(ctx,
		`SELECT `+policyCols+` FROM policy_revisions WHERE revision = $1::bigint`, revision))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: policy revision %d", domain.ErrNotFound, revision)
	}
	if err != nil {
		return nil, fmt.Errorf("get policy revision: %w", err)
	}
	return r, nil
}

// ListPolicyRevisions returns revisions newest first.
func (s *Store) ListPolicyRevisions(ctx context.Context, limit, offset int) ([]*domain.PolicyRevision, error) {
	query := `SELECT ` + policyCols + ` FROM policy_revisions ORDER BY revision DESC`
	var args []any
	if limit > 0 {
		query += ` LIMIT $1 OFFSET $2`
		args = append(args, limit, offset)
	}
	return s.queryPolicyRevisions(ctx, query, args...)
}

// ListPolicyRevisionsBefore returns at most limit revisions older than before,
// newest first.
func (s *Store) ListPolicyRevisionsBefore(ctx context.Context, before int64, limit int) ([]*domain.PolicyRevision, error) {
	return s.queryPolicyRevisions(ctx,
		`SELECT `+policyCols+` FROM policy_revisions WHERE revision < $1::bigint ORDER BY revision DESC LIMIT $2`, before, limit)
}

func (s *Store) queryPolicyRevisions(ctx context.Context, query string, args ...any) ([]*domain.PolicyRevision, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list policy revisions: %w", err)
	}
	defer rows.Close()
	var out []*domain.PolicyRevision
	for rows.Next() {
		r, err := scanPolicyRevision(rows)
		if err != nil {
			return nil, fmt.Errorf("scan policy revision: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// AppendPolicyRevision stores rev as expectedRevision+1. A concurrent writer
// that wins the race trips the primary key.
func (s *Store) AppendPolicyRevision(ctx context.Context, expectedRevision int64, rev *domain.PolicyRevision) (*domain.PolicyRevision, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin policy append: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	out, err := insertPolicyRevision(ctx, tx, expectedRevision, rev)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit policy revision: %w", err)
	}
	return out, nil
}

// CreateFirstPolicyRevision implements domain.PolicyStore.
func (s *Store) CreateFirstPolicyRevision(ctx context.Context, rev *domain.PolicyRevision, event *domain.AuditEvent) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin first policy revision: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// First, so that the loser of a race stops here.
	if _, err := insertPolicyRevision(ctx, tx, 0, rev); err != nil {
		return err
	}
	if err := insertAuditEvent(ctx, tx, event); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit first policy revision: %w", err)
	}
	return nil
}

func insertPolicyRevision(ctx context.Context, tx *sql.Tx, expectedRevision int64, rev *domain.PolicyRevision) (*domain.PolicyRevision, error) {
	var latest int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(revision), 0) FROM policy_revisions`).Scan(&latest); err != nil {
		return nil, fmt.Errorf("read latest policy revision: %w", err)
	}
	conflict := fmt.Errorf("%w: policy revision conflict (expected %d)", domain.ErrInvalidState, expectedRevision)
	if latest != expectedRevision {
		return nil, conflict
	}

	out := *rev
	out.Revision = latest + 1
	if out.CreatedAt.IsZero() {
		out.CreatedAt = time.Now().UTC()
	}
	_, err := tx.ExecContext(ctx,
		`INSERT INTO policy_revisions (`+policyCols+`) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		out.Revision, string(out.GroupsJSON), string(out.RulesJSON), out.Source, out.Actor, out.Comment, out.SHA256, out.CreatedAt.UTC(), out.Document, out.RolledBackFrom)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, conflict
		}
		return nil, fmt.Errorf("insert policy revision: %w", err)
	}
	return &out, nil
}
