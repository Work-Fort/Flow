// SPDX-License-Identifier: Apache-2.0
package postgres

// This file is identical in the sqlite and postgres packages except for the
// package clause: queries go through q().

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// milestoneOrder is the ListMilestones order.
const milestoneOrder = ` ORDER BY CASE status WHEN 'active' THEN 0 WHEN 'planned' THEN 1 ELSE 2 END,
		scope_type, scope_id, position, completed_at DESC, created_at, id`

// milestoneTree selects id ($1) and every milestone linked below it,
// transitively, as tree(id). UNION drops repeats, so it ends even on a
// cyclic graph.
const milestoneTree = `WITH RECURSIVE tree(id) AS (
		SELECT CAST(? AS TEXT)
		UNION
		SELECT l.child_id FROM milestone_links l JOIN tree t ON l.parent_id = t.id
	)`

// lockMilestoneLinks serialises the transactions that add links, so two
// concurrent links cannot close a cycle that neither sees alone.
func lockMilestoneLinks(ctx context.Context, tx queryer) error {
	return lockMilestoneScope(ctx, tx, "links", "graph")
}

func (s *Store) LinkMilestone(ctx context.Context, parentID, childID string) error {
	if parentID == childID {
		return fmt.Errorf("%w: a milestone cannot link itself", domain.ErrValidation)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()
	if err := lockMilestoneLinks(ctx, tx); err != nil {
		return err
	}
	parent, err := getMilestone(ctx, tx, parentID, false)
	if err != nil {
		return err
	}
	child, err := getMilestone(ctx, tx, childID, false)
	if err != nil {
		return err
	}
	var exists int
	err = tx.QueryRowContext(ctx, q(`SELECT 1 FROM milestone_links WHERE parent_id = ? AND child_id = ?`), parentID, childID).Scan(&exists)
	if err == nil {
		return fmt.Errorf("%w: milestone %s already links %s", domain.ErrAlreadyExists, parent.Key, child.Key)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("check milestone link: %w", err)
	}
	// The link closes a cycle if the parent is already below the child.
	err = tx.QueryRowContext(ctx, q(milestoneTree+` SELECT 1 FROM tree WHERE id = ?`), childID, parentID).Scan(&exists)
	if err == nil {
		return fmt.Errorf("%w: linking %s below %s would create a cycle", domain.ErrValidation, child.Key, parent.Key)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("check milestone link cycle: %w", err)
	}
	if _, err := tx.ExecContext(ctx, q(`INSERT INTO milestone_links (parent_id, child_id, created_at) VALUES (?, ?, ?)`),
		parentID, childID, domain.NormalizeTimestamp(time.Now())); err != nil {
		if isUniqueViolation(err) {
			return fmt.Errorf("%w: milestone %s already links %s", domain.ErrAlreadyExists, parent.Key, child.Key)
		}
		return fmt.Errorf("insert milestone link: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

func (s *Store) UnlinkMilestone(ctx context.Context, parentID, childID string) error {
	res, err := s.db.ExecContext(ctx, q(`DELETE FROM milestone_links WHERE parent_id = ? AND child_id = ?`), parentID, childID)
	if err != nil {
		return fmt.Errorf("delete milestone link: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete milestone link: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("%w: milestone %q does not link %q", domain.ErrNotFound, parentID, childID)
	}
	return nil
}

func (s *Store) ListLinkedMilestones(ctx context.Context, id string) (children, parents []*domain.Milestone, err error) {
	if _, err := getMilestone(ctx, s.db, id, false); err != nil {
		return nil, nil, err
	}
	children, err = s.queryMilestones(ctx, `SELECT `+milestoneColumns+` FROM milestones
		WHERE id IN (SELECT child_id FROM milestone_links WHERE parent_id = ?)`+milestoneOrder, id)
	if err != nil {
		return nil, nil, err
	}
	parents, err = s.queryMilestones(ctx, `SELECT `+milestoneColumns+` FROM milestones
		WHERE id IN (SELECT parent_id FROM milestone_links WHERE child_id = ?)`+milestoneOrder, id)
	if err != nil {
		return nil, nil, err
	}
	return children, parents, nil
}

func (s *Store) queryMilestones(ctx context.Context, query string, args ...any) ([]*domain.Milestone, error) {
	rows, err := s.db.QueryContext(ctx, q(query), args...)
	if err != nil {
		return nil, fmt.Errorf("list milestones: %w", err)
	}
	defer rows.Close()
	out := []*domain.Milestone{}
	for rows.Next() {
		m, err := scanMilestone(rows)
		if err != nil {
			return nil, fmt.Errorf("scan milestone: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) ListMilestoneItems(ctx context.Context, id string, includeLinked bool) ([]*domain.WorkItem, error) {
	if _, err := getMilestone(ctx, s.db, id, false); err != nil {
		return nil, err
	}
	query := `SELECT ` + workItemColumns + ` FROM work_items WHERE milestone_id = ? ORDER BY rank, created_at, id`
	if includeLinked {
		query = milestoneTree + ` SELECT ` + workItemColumns + ` FROM work_items
		WHERE milestone_id IN (SELECT id FROM tree) ORDER BY rank, created_at, id`
	}
	rows, err := s.db.QueryContext(ctx, q(query), id)
	if err != nil {
		return nil, fmt.Errorf("list milestone items: %w", err)
	}
	return collectWorkItems(rows)
}
