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
	"github.com/Work-Fort/Flow/internal/infra/sqlquery"
)

// nullableJSON maps an opaque JSON value to a nullable column: nil, empty
// or the JSON literal null are stored as SQL NULL.
func nullableJSON(raw json.RawMessage) sql.NullString {
	if len(raw) == 0 || domain.IsJSONNull(raw) {
		return sql.NullString{}
	}
	return sql.NullString{String: string(raw), Valid: true}
}

// rawJSON is the inverse of nullableJSON.
func rawJSON(ns sql.NullString) json.RawMessage {
	if !ns.Valid || ns.String == "" {
		return nil
	}
	return json.RawMessage(ns.String)
}

// PatchWorkItem reads, checks, patches and writes a work item in one
// transaction so concurrent writers cannot interleave with the merge.
func (s *Store) PatchWorkItem(ctx context.Context, id string, p *domain.WorkItemPatch) (*domain.WorkItem, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()
	if err := lockMaxWIP(ctx, tx, p.MaxWIP); err != nil {
		return nil, err
	}
	if err := lockDependencies(ctx, tx, p.DependsOn, p.RemoveDependsOn); err != nil {
		return nil, err
	}

	var w domain.WorkItem
	var fieldsStr string
	err = tx.QueryRowContext(ctx,
		`SELECT `+workItemColumns+`
		FROM work_items WHERE id = $1 FOR UPDATE`, id,
	).Scan(&w.ID, &w.InstanceID, &w.Title, &w.Description, &w.CurrentStepID, &w.AssignedAgentID, &w.Priority, &fieldsStr, &w.ApprovedCommit, tagsColumn{&w.Tags}, nullStr{&w.MilestoneID}, &w.Bucket, &w.Rank, &w.CreatedAt, &w.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: work_item %q", domain.ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("get work_item: %w", err)
	}
	w.Fields = json.RawMessage(fieldsStr)

	if p.ExpectedUpdatedAt != nil && !domain.SameTimestamp(*p.ExpectedUpdatedAt, w.UpdatedAt) {
		return nil, fmt.Errorf("%w: work_item %q updated_at is %s, expected %s", domain.ErrStaleWrite, id,
			w.UpdatedAt.UTC().Format(time.RFC3339Nano), p.ExpectedUpdatedAt.UTC().Format(time.RFC3339Nano))
	}
	if p.ExpectedStepID != nil && *p.ExpectedStepID != w.CurrentStepID {
		return nil, fmt.Errorf("%w: work_item %q is at step %q, expected %q", domain.ErrStaleWrite, id,
			w.CurrentStepID, *p.ExpectedStepID)
	}
	if p.ExpectedSubjectID != nil {
		cur, err := latestGateSubject(ctx, tx, id, w.CurrentStepID)
		if err != nil && !errors.Is(err, domain.ErrNotFound) {
			return nil, err
		}
		if cur == nil || cur.ID != *p.ExpectedSubjectID {
			return nil, fmt.Errorf("%w: work_item %q entered its gate again", domain.ErrStaleWrite, id)
		}
	}
	if err := checkMaxWIP(ctx, tx, p.MaxWIP); err != nil {
		return nil, err
	}
	if err := p.Apply(&w); err != nil {
		return nil, err
	}
	if err := applyPlacement(ctx, tx, &w, p.Placement); err != nil {
		return nil, err
	}
	fields := w.Fields
	if fields == nil {
		fields = json.RawMessage("{}")
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE work_items SET title = $1, description = $2, current_step_id = $3, assigned_agent_id = $4, priority = $5, fields = $6, approved_commit = $7,
		tags = $8, milestone_id = $9, bucket = $10, rank = $11, updated_at = $12
		WHERE id = $13`,
		w.Title, w.Description, w.CurrentStepID, w.AssignedAgentID, string(w.Priority), string(fields), w.ApprovedCommit, sqlquery.EncodeTags(w.Tags),
		orNull(w.MilestoneID), string(w.Bucket), w.Rank, domain.NextUpdatedAt(w.UpdatedAt), w.ID); err != nil {
		return nil, fmt.Errorf("update work_item: %w", err)
	}
	if err := changeDependencies(ctx, tx, w.ID, p.DependsOn, p.RemoveDependsOn); err != nil {
		return nil, err
	}
	if p.GateSubject != nil {
		if err := insertGateSubject(ctx, tx, p.GateSubject); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	return s.GetWorkItem(ctx, id)
}
