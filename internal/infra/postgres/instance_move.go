// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"
	"fmt"

	"github.com/Work-Fort/Flow/internal/domain"
)

// moveInstance changes the team and project of an instance whose row tx has
// already updated, and so locked: writers that put its items in milestones wait
// for that lock (see instanceScope) and then check against the new scope.
func moveInstance(ctx context.Context, tx queryer, id string, mv *domain.InstanceMove) error {
	cur, err := instanceScope(ctx, tx, id)
	if err != nil {
		return err
	}
	if cur.TeamID != mv.FromTeamID || cur.ProjectID != mv.FromProjectID {
		return fmt.Errorf("%w: instance %q was moved to team %q, project %q", domain.ErrStaleWrite, id, cur.TeamID, cur.ProjectID)
	}
	blockers, err := moveBlockers(ctx, tx, &domain.WorkflowInstance{ID: id, TeamID: mv.TeamID, ProjectID: mv.ProjectID})
	if err != nil {
		return err
	}
	if len(blockers) > 0 {
		return &domain.MoveBlockedError{InstanceID: id, Items: blockers}
	}
	if _, err := tx.ExecContext(ctx, q(`UPDATE workflow_instances SET team_id = ?, project_id = ? WHERE id = ?`),
		mv.TeamID, orNull(mv.ProjectID), id); err != nil {
		return fmt.Errorf("move instance: %w", err)
	}
	return nil
}

// moveBlockers returns the open items (those not at a terminal step) of
// moved.ID that are in milestones which don't accept items of moved.
func moveBlockers(ctx context.Context, tx queryer, moved *domain.WorkflowInstance) ([]domain.MoveBlocker, error) {
	rows, err := tx.QueryContext(ctx, q(`SELECT w.id, m.id, m.key, m.scope_type, m.scope_id
		FROM work_items w JOIN milestones m ON m.id = w.milestone_id
		WHERE w.instance_id = ? AND EXISTS (SELECT 1 FROM transitions t WHERE t.from_step_id = w.current_step_id)
		ORDER BY m.key, m.id, w.rank, w.id`), moved.ID)
	if err != nil {
		return nil, fmt.Errorf("list items in milestones: %w", err)
	}
	defer rows.Close()
	var out []domain.MoveBlocker
	for rows.Next() {
		var m domain.Milestone
		var itemID string
		if err := rows.Scan(&itemID, &m.ID, &m.Key, &m.ScopeType, &m.ScopeID); err != nil {
			return nil, fmt.Errorf("scan item in milestone: %w", err)
		}
		if domain.MilestoneAccepts(&m, moved) != nil {
			out = append(out, domain.MoveBlocker{ItemID: itemID, MilestoneID: m.ID, MilestoneKey: m.Key})
		}
	}
	return out, rows.Err()
}
