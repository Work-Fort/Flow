// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/Work-Fort/Flow/internal/domain"
)

// replaceStepsAndTransitions makes t's steps and transitions the template's
// own, in place: rows whose ID stays are updated, new ones inserted and
// dropped ones deleted. Work items, history and approvals refer to steps and
// transitions by ID, so they stay valid. Dropping a step that holds work
// items, or a step or transition that work item history refers to, fails
// with ErrHasDependencies and changes nothing.
func replaceStepsAndTransitions(ctx context.Context, tx *sql.Tx, t *domain.WorkflowTemplate) error {
	oldSteps, err := idKeys(ctx, tx, `SELECT id, key FROM steps WHERE template_id = $1`, t.ID)
	if err != nil {
		return fmt.Errorf("list steps: %w", err)
	}
	oldTrans, err := idKeys(ctx, tx, `SELECT id, key FROM transitions WHERE template_id = $1`, t.ID)
	if err != nil {
		return fmt.Errorf("list transitions: %w", err)
	}
	keepSteps := map[string]bool{}
	for _, s := range t.Steps {
		keepSteps[s.ID] = true
	}
	keepTrans := map[string]bool{}
	for _, tr := range t.Transitions {
		keepTrans[tr.ID] = true
	}

	for id, key := range oldSteps {
		if keepSteps[id] {
			continue
		}
		var items int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_items WHERE current_step_id = $1`, id).Scan(&items); err != nil {
			return fmt.Errorf("count work items at step: %w", err)
		}
		if items > 0 {
			return fmt.Errorf("%w: step %q holds %d work item(s); move them to another step before removing it", domain.ErrHasDependencies, key, items)
		}
		var refs int
		if err := tx.QueryRowContext(ctx,
			`SELECT (SELECT COUNT(*) FROM transition_history WHERE from_step_id = $1 OR to_step_id = $2) + (SELECT COUNT(*) FROM approvals WHERE step_id = $3)`,
			id, id, id).Scan(&refs); err != nil {
			return fmt.Errorf("count step history: %w", err)
		}
		if refs > 0 {
			return fmt.Errorf("%w: step %q is referenced by work item history and approvals; it can't be removed", domain.ErrHasDependencies, key)
		}
	}
	for id, key := range oldTrans {
		if keepTrans[id] {
			continue
		}
		var refs int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM transition_history WHERE transition_id = $1`, id).Scan(&refs); err != nil {
			return fmt.Errorf("count transition history: %w", err)
		}
		if refs > 0 {
			return fmt.Errorf("%w: transition %q is referenced by work item history; it can't be removed", domain.ErrHasDependencies, key)
		}
	}

	// Park every existing key on the row's ID so renames, swaps and reuse
	// of a dropped row's key don't collide with UNIQUE (template_id, key).
	if _, err := tx.ExecContext(ctx, `UPDATE transitions SET key = id WHERE template_id = $1`, t.ID); err != nil {
		return fmt.Errorf("park transition keys: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE steps SET key = id WHERE template_id = $1`, t.ID); err != nil {
		return fmt.Errorf("park step keys: %w", err)
	}

	for _, step := range t.Steps {
		var mode, roleID, rejection sql.NullString
		var required sql.NullInt64
		noSelf := false
		signed, openClose, humanOnly := false, false, false
		if a := step.Approval; a != nil {
			signed, openClose, humanOnly = a.RequireSignature, a.AllowNonApproverClose, a.HumanOnly
			mode = sql.NullString{String: string(a.Mode), Valid: true}
			required = sql.NullInt64{Int64: int64(a.RequiredApprovers), Valid: true}
			roleID = sql.NullString{String: a.ApproverRoleID, Valid: true}
			if a.RejectionStepID != "" {
				rejection = sql.NullString{String: a.RejectionStepID, Valid: true}
			}
			noSelf = a.NoSelfApproval
		}
		if _, ok := oldSteps[step.ID]; ok {
			_, err = tx.ExecContext(ctx,
				`UPDATE steps SET key = $1, name = $2, type = $3, position = $4, approval_mode = $5, approval_required = $6,
				approval_approver_role_id = $7, approval_rejection_step_id = $8, approval_no_self_approval = $9, timed_wake_json = $10, approval_subject_json = $11,
				approval_require_signature = $12, approval_allow_non_approver_close = $13, approval_human_only = $14, approval_allowed_approvers_json = $15
				WHERE id = $16 AND template_id = $17`,
				step.Key, step.Name, string(step.Type), step.Position, mode, required, roleID, rejection, noSelf, timedWakeText(step.TimedWake), gateSubjectConfigText(step.Approval), signed, openClose, humanOnly, allowedApproversText(step.Approval), step.ID, t.ID)
		} else {
			_, err = tx.ExecContext(ctx,
				`INSERT INTO steps (id, template_id, key, name, type, position,
				approval_mode, approval_required, approval_approver_role_id, approval_rejection_step_id, approval_no_self_approval, timed_wake_json, approval_subject_json, approval_require_signature, approval_allow_non_approver_close, approval_human_only, approval_allowed_approvers_json)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)`,
				step.ID, t.ID, step.Key, step.Name, string(step.Type), step.Position, mode, required, roleID, rejection, noSelf, timedWakeText(step.TimedWake), gateSubjectConfigText(step.Approval), signed, openClose, humanOnly, allowedApproversText(step.Approval))
		}
		if err != nil {
			if isUniqueViolation(err) {
				return fmt.Errorf("%w: step %q: its key or ID is already used", domain.ErrValidation, step.Key)
			}
			return fmt.Errorf("write step %q: %w", step.Key, err)
		}
	}

	for _, tr := range t.Transitions {
		if _, ok := oldTrans[tr.ID]; ok {
			_, err = tx.ExecContext(ctx,
				`UPDATE transitions SET key = $1, name = $2, from_step_id = $3, to_step_id = $4, guard = $5, required_role_id = $6
				WHERE id = $7 AND template_id = $8`,
				tr.Key, tr.Name, tr.FromStepID, tr.ToStepID, tr.Guard, tr.RequiredRoleID, tr.ID, t.ID)
		} else {
			_, err = tx.ExecContext(ctx,
				`INSERT INTO transitions (id, template_id, key, name, from_step_id, to_step_id, guard, required_role_id)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
				tr.ID, t.ID, tr.Key, tr.Name, tr.FromStepID, tr.ToStepID, tr.Guard, tr.RequiredRoleID)
		}
		if err != nil {
			if isUniqueViolation(err) {
				return fmt.Errorf("%w: transition %q: its key or ID is already used", domain.ErrValidation, tr.Key)
			}
			return fmt.Errorf("write transition %q: %w", tr.Key, err)
		}
	}

	for id := range oldTrans {
		if !keepTrans[id] {
			if _, err := tx.ExecContext(ctx, `DELETE FROM transitions WHERE id = $1`, id); err != nil {
				return fmt.Errorf("delete transition: %w", err)
			}
		}
	}
	for id := range oldSteps {
		if !keepSteps[id] {
			if _, err := tx.ExecContext(ctx, `DELETE FROM steps WHERE id = $1`, id); err != nil {
				return fmt.Errorf("delete step: %w", err)
			}
		}
	}
	return nil
}

func idKeys(ctx context.Context, tx *sql.Tx, query, arg string) (map[string]string, error) {
	rows, err := tx.QueryContext(ctx, query, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, key string
		if err := rows.Scan(&id, &key); err != nil {
			return nil, err
		}
		out[id] = key
	}
	return out, rows.Err()
}
