// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

func (s *Store) RecordApproval(ctx context.Context, a *domain.Approval) error {
	if a.Timestamp.IsZero() {
		a.Timestamp = time.Now().UTC()
	}
	signature, err := domain.EncodeApprovalSignature(a.Signature)
	if err != nil {
		return fmt.Errorf("record approval: %w", err)
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO approvals (id, work_item_id, step_id, agent_id, on_behalf_of, decision, comment, timestamp, approver_kind, approver_principal, subject_id, subject_digest, signature_json)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
		a.ID, a.WorkItemID, a.StepID, a.AgentID, a.OnBehalfOf, string(a.Decision), a.Comment, a.Timestamp.UTC(),
		a.ApproverKind, a.ApproverPrincipal, a.SubjectID, a.SubjectDigest, signature)
	if err != nil {
		return fmt.Errorf("record approval: %w", err)
	}
	return nil
}

func (s *Store) ListApprovals(ctx context.Context, workItemID, stepID string) ([]*domain.Approval, error) {
	query := `SELECT id, work_item_id, step_id, agent_id, on_behalf_of, decision, comment, timestamp, approver_kind, approver_principal, subject_id, subject_digest, signature_json
		FROM approvals WHERE work_item_id = $1`
	args := []any{workItemID}

	if stepID != "" {
		query += " AND step_id = $2"
		args = append(args, stepID)
	}
	query += " ORDER BY timestamp ASC"

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list approvals: %w", err)
	}
	defer rows.Close()

	var approvals []*domain.Approval
	for rows.Next() {
		var a domain.Approval
		var signature string
		if err := rows.Scan(&a.ID, &a.WorkItemID, &a.StepID, &a.AgentID, &a.OnBehalfOf, &a.Decision, &a.Comment, &a.Timestamp,
			&a.ApproverKind, &a.ApproverPrincipal, &a.SubjectID, &a.SubjectDigest, &signature); err != nil {
			return nil, fmt.Errorf("scan approval: %w", err)
		}
		if a.Signature, err = domain.DecodeApprovalSignature(signature); err != nil {
			return nil, fmt.Errorf("approval %s: %w", a.ID, err)
		}
		approvals = append(approvals, &a)
	}
	return approvals, rows.Err()
}
