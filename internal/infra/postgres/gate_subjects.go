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

// gateSubjectConfigText encodes a gate's subject config for the
// approval_subject_json column.
func gateSubjectConfigText(a *domain.ApprovalConfig) string {
	if a == nil || a.Subject == nil {
		return ""
	}
	b, _ := json.Marshal(a.Subject)
	return string(b)
}

func gateSubjectConfigFromText(s string) (*domain.GateSubjectConfig, error) {
	if s == "" {
		return nil, nil
	}
	var c domain.GateSubjectConfig
	if err := json.Unmarshal([]byte(s), &c); err != nil {
		return nil, fmt.Errorf("decode approval subject: %w", err)
	}
	return &c, nil
}

// insertGateSubject saves g as the newest subject of its work item, with its
// action inputs for searches. seq orders
// an item's subjects, because two can have the same time.
func insertGateSubject(ctx context.Context, tx *sql.Tx, g *domain.GateSubject) error {
	if g.CreatedAt.IsZero() {
		g.CreatedAt = domain.NormalizeTimestamp(time.Now())
	}
	details, err := json.Marshal(g.Details)
	if err != nil {
		return fmt.Errorf("save gate subject: %w", err)
	}
	action, err := json.Marshal(g.Action)
	if err != nil {
		return fmt.Errorf("save gate subject: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO gate_subjects (id, work_item_id, seq, step_id, kind, ref, digest, details_json, action_json, created_at)
		VALUES ($1, $2, (SELECT COALESCE(MAX(seq), 0) + 1 FROM gate_subjects WHERE work_item_id = $3), $4, $5, $6, $7, $8, $9, $10)`,
		g.ID, g.WorkItemID, g.WorkItemID, g.StepID, g.Kind, g.Ref, g.Digest, string(details), string(action), g.CreatedAt); err != nil {
		return fmt.Errorf("save gate subject: %w", err)
	}
	for k, v := range g.Action {
		if !domain.SearchableAction(k, v) {
			continue
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO gate_subject_actions (subject_id, key, value) VALUES ($1, $2, $3)`, g.ID, k, v); err != nil {
			return fmt.Errorf("save gate subject action: %w", err)
		}
	}
	return nil
}

func latestGateSubject(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, workItemID, stepID string) (*domain.GateSubject, error) {
	var g domain.GateSubject
	var details, action string
	err := q.QueryRowContext(ctx,
		`SELECT id, work_item_id, step_id, kind, ref, digest, details_json, action_json, created_at
		FROM gate_subjects WHERE work_item_id = $1 AND step_id = $2 ORDER BY seq DESC LIMIT 1`, workItemID, stepID,
	).Scan(&g.ID, &g.WorkItemID, &g.StepID, &g.Kind, &g.Ref, &g.Digest, &details, &action, &g.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: gate subject of work_item %q", domain.ErrNotFound, workItemID)
	}
	if err != nil {
		return nil, fmt.Errorf("get gate subject: %w", err)
	}
	if err := json.Unmarshal([]byte(details), &g.Details); err != nil {
		return nil, fmt.Errorf("decode gate subject details: %w", err)
	}
	if err := json.Unmarshal([]byte(action), &g.Action); err != nil {
		return nil, fmt.Errorf("decode gate subject action: %w", err)
	}
	return &g, nil
}

// LatestGateSubject implements domain.GateSubjectStore.
func (s *Store) LatestGateSubject(ctx context.Context, workItemID, stepID string) (*domain.GateSubject, error) {
	return latestGateSubject(ctx, s.db, workItemID, stepID)
}

// allowedApproversText encodes a gate's allowed approvers for the
// approval_allowed_approvers_json column.
func allowedApproversText(a *domain.ApprovalConfig) string {
	if a == nil || len(a.AllowedApprovers) == 0 {
		return ""
	}
	b, _ := json.Marshal(a.AllowedApprovers)
	return string(b)
}

func allowedApproversFromText(s string) ([]string, error) {
	if s == "" {
		return nil, nil
	}
	var names []string
	if err := json.Unmarshal([]byte(s), &names); err != nil {
		return nil, fmt.Errorf("decode allowed approvers: %w", err)
	}
	return names, nil
}
