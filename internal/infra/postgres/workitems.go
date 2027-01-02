// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlquery"
)

func (s *Store) CreateWorkItem(ctx context.Context, w *domain.WorkItem) error {
	return s.CreatePlacedWorkItem(ctx, w, nil)
}

func (s *Store) CreatePlacedWorkItem(ctx context.Context, w *domain.WorkItem, p *domain.WorkItemPlacement) error {
	if err := prepareWorkItem(w, p); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()
	if p != nil && p.Once != nil {
		if err := takeCreateOnce(ctx, tx, w, p.Once); err != nil {
			return err
		}
	}
	if err := insertWorkItem(ctx, tx, w, p); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

// prepareWorkItem checks a new item and fills in its defaults.
func prepareWorkItem(w *domain.WorkItem, p *domain.WorkItemPlacement) error {
	if err := p.Validate(); err != nil {
		return err
	}
	if p != nil && (p.MilestoneID != nil || p.Bucket != nil) {
		return fmt.Errorf("%w: a new item takes its milestone and bucket from the item, not the placement", domain.ErrValidation)
	}
	if p != nil && p.Rank != nil {
		w.Rank = *p.Rank
	}
	now := domain.NormalizeTimestamp(time.Now())
	if w.CreatedAt.IsZero() {
		w.CreatedAt = now
	}
	if w.UpdatedAt.IsZero() {
		w.UpdatedAt = now
	}
	if w.Priority == "" {
		w.Priority = domain.PriorityNormal
	}
	if w.Bucket == "" {
		w.Bucket = domain.BucketBacklog
	}
	if !domain.ValidBucket(w.Bucket) {
		return fmt.Errorf("%w: bucket %q must be backlog or icebox", domain.ErrValidation, w.Bucket)
	}
	if w.MilestoneID != "" && w.Bucket == domain.BucketIcebox {
		return fmt.Errorf("%w: an icebox item cannot be in a milestone", domain.ErrValidation)
	}

	var err error
	if w.Tags, err = domain.CheckedTags(w.Tags); err != nil {
		return err
	}
	return nil
}

// insertWorkItem stores an item that prepareWorkItem accepted.
func insertWorkItem(ctx context.Context, tx *sql.Tx, w *domain.WorkItem, p *domain.WorkItemPlacement) error {
	fields := w.Fields
	if fields == nil {
		fields = json.RawMessage("{}")
	}
	var err error
	var dependsOn []string
	if p != nil {
		dependsOn = p.DependsOn
	}
	if err := lockDependencies(ctx, tx, dependsOn); err != nil {
		return err
	}
	if w.MilestoneID != "" {
		if err := checkMilestoneTarget(ctx, tx, w.MilestoneID, w.InstanceID); err != nil {
			return err
		}
	}
	if w.Rank == 0 {
		if w.Rank, err = appendRank(ctx, tx, w.MilestoneID, w.Bucket, w.InstanceID, w.ID); err != nil {
			return err
		}
	}
	if p != nil && (p.BeforeItemID != "" || p.AfterItemID != "") {
		if w.Rank, err = placeNextTo(ctx, tx, w, p.BeforeItemID, p.AfterItemID); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, q(`INSERT INTO work_items (id, instance_id, title, description, current_step_id, assigned_agent_id, priority, fields, tags, milestone_id, bucket, rank, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		w.ID, w.InstanceID, w.Title, w.Description, w.CurrentStepID, w.AssignedAgentID, string(w.Priority), string(fields), sqlquery.EncodeTags(w.Tags),
		orNull(w.MilestoneID), string(w.Bucket), w.Rank, w.CreatedAt.UTC(), w.UpdatedAt.UTC())
	if err != nil {
		if isUniqueViolation(err) {
			return fmt.Errorf("%w: work_item %q", domain.ErrAlreadyExists, w.ID)
		}
		return fmt.Errorf("insert work_item: %w", err)
	}
	if err := changeDependencies(ctx, tx, w.ID, dependsOn, nil); err != nil {
		return err
	}
	return nil
}

func (s *Store) GetWorkItem(ctx context.Context, id string) (*domain.WorkItem, error) {
	var w domain.WorkItem
	var fieldsStr string
	err := s.db.QueryRowContext(ctx,
		`SELECT `+workItemColumns+`
		FROM work_items WHERE id = $1`, id,
	).Scan(&w.ID, &w.InstanceID, &w.Title, &w.Description, &w.CurrentStepID, &w.AssignedAgentID, &w.Priority, &fieldsStr, &w.ApprovedCommit, tagsColumn{&w.Tags}, nullStr{&w.MilestoneID}, &w.Bucket, &w.Rank, &w.CreatedAt, &w.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: work_item %q", domain.ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("get work_item: %w", err)
	}
	w.Fields = json.RawMessage(fieldsStr)

	// External links
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, work_item_id, service_type, adapter, external_id, url, required_approval FROM external_links WHERE work_item_id = $1`, id)
	if err != nil {
		return nil, fmt.Errorf("list external_links: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var link domain.ExternalLink
		if err := rows.Scan(&link.ID, &link.WorkItemID, &link.ServiceType, &link.Adapter, &link.ExternalID, &link.URL, &link.RequiredApproval); err != nil {
			return nil, fmt.Errorf("scan external_link: %w", err)
		}
		w.ExternalLinks = append(w.ExternalLinks, link)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate external_links: %w", err)
	}

	return &w, nil
}

func (s *Store) ListWorkItems(ctx context.Context, instanceID, stepID, agentID string, priority domain.Priority) ([]*domain.WorkItem, error) {
	query := `SELECT ` + workItemColumns + `
		FROM work_items WHERE instance_id = $1`
	args := []any{instanceID}
	n := 1

	if stepID != "" {
		n++
		query += fmt.Sprintf(" AND current_step_id = $%d", n)
		args = append(args, stepID)
	}
	if agentID != "" {
		n++
		query += fmt.Sprintf(" AND assigned_agent_id = $%d", n)
		args = append(args, agentID)
	}
	if priority != "" {
		n++
		query += fmt.Sprintf(" AND priority = $%d", n)
		args = append(args, string(priority))
	}
	query += " ORDER BY created_at DESC"

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list work_items: %w", err)
	}
	defer rows.Close()

	var items []*domain.WorkItem
	for rows.Next() {
		var w domain.WorkItem
		var fieldsStr string
		if err := rows.Scan(&w.ID, &w.InstanceID, &w.Title, &w.Description, &w.CurrentStepID, &w.AssignedAgentID, &w.Priority, &fieldsStr, &w.ApprovedCommit, tagsColumn{&w.Tags}, nullStr{&w.MilestoneID}, &w.Bucket, &w.Rank, &w.CreatedAt, &w.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan work_item: %w", err)
		}
		w.Fields = json.RawMessage(fieldsStr)
		items = append(items, &w)
	}
	return items, rows.Err()
}

func (s *Store) ListWorkItemsByAgent(ctx context.Context, agentID string) ([]*domain.WorkItem, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+workItemColumns+`
		FROM work_items
		WHERE assigned_agent_id = $1
		ORDER BY updated_at DESC, id ASC`, agentID)
	if err != nil {
		return nil, fmt.Errorf("query work_items by agent: %w", err)
	}
	defer rows.Close()
	var items []*domain.WorkItem
	for rows.Next() {
		var w domain.WorkItem
		var fieldsStr string
		if err := rows.Scan(&w.ID, &w.InstanceID, &w.Title, &w.Description, &w.CurrentStepID, &w.AssignedAgentID, &w.Priority, &fieldsStr, &w.ApprovedCommit, tagsColumn{&w.Tags}, nullStr{&w.MilestoneID}, &w.Bucket, &w.Rank, &w.CreatedAt, &w.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan work_item: %w", err)
		}
		w.Fields = json.RawMessage(fieldsStr)
		items = append(items, &w)
	}
	return items, rows.Err()
}

func (s *Store) ListWorkItemsByProject(ctx context.Context, projectID string) ([]*domain.WorkItem, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+workItemColumnsW+`
		FROM work_items w
		JOIN workflow_instances i ON i.id = w.instance_id
		WHERE i.project_id = $1
		ORDER BY w.updated_at DESC, w.id ASC`, projectID)
	if err != nil {
		return nil, fmt.Errorf("query work_items by project: %w", err)
	}
	defer rows.Close()
	var items []*domain.WorkItem
	for rows.Next() {
		var w domain.WorkItem
		var fieldsStr string
		if err := rows.Scan(&w.ID, &w.InstanceID, &w.Title, &w.Description, &w.CurrentStepID, &w.AssignedAgentID, &w.Priority, &fieldsStr, &w.ApprovedCommit, tagsColumn{&w.Tags}, nullStr{&w.MilestoneID}, &w.Bucket, &w.Rank, &w.CreatedAt, &w.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan work_item: %w", err)
		}
		w.Fields = json.RawMessage(fieldsStr)
		items = append(items, &w)
	}
	return items, rows.Err()
}

func (s *Store) UpdateWorkItem(ctx context.Context, w *domain.WorkItem) error {
	fields := w.Fields
	if fields == nil {
		fields = json.RawMessage("{}")
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE work_items SET title = $1, description = $2, current_step_id = $3, assigned_agent_id = $4, priority = $5, fields = $6, updated_at = $7
		WHERE id = $8`,
		w.Title, w.Description, w.CurrentStepID, w.AssignedAgentID, string(w.Priority), string(fields),
		domain.NormalizeTimestamp(time.Now()), w.ID)
	if err != nil {
		return fmt.Errorf("update work_item: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("%w: work_item %q", domain.ErrNotFound, w.ID)
	}
	return nil
}

func (s *Store) RecordTransition(ctx context.Context, h *domain.TransitionHistory) error {
	if h.Timestamp.IsZero() {
		h.Timestamp = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO transition_history (id, work_item_id, from_step_id, to_step_id, transition_id, triggered_by, on_behalf_of, reason, report, timestamp, principal_kind, principal)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
		h.ID, h.WorkItemID, h.FromStepID, h.ToStepID, h.TransitionID, h.TriggeredBy, h.OnBehalfOf, h.Reason, h.Report, h.Timestamp.UTC(), h.PrincipalKind, h.Principal)
	if err != nil {
		return fmt.Errorf("record transition: %w", err)
	}
	return nil
}

func (s *Store) GetTransitionHistory(ctx context.Context, workItemID string) ([]*domain.TransitionHistory, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, work_item_id, from_step_id, to_step_id, transition_id, triggered_by, on_behalf_of, reason, report, timestamp, principal_kind, principal
		FROM transition_history WHERE work_item_id = $1 ORDER BY timestamp ASC`, workItemID)
	if err != nil {
		return nil, fmt.Errorf("get transition_history: %w", err)
	}
	defer rows.Close()

	var history []*domain.TransitionHistory
	for rows.Next() {
		var h domain.TransitionHistory
		if err := rows.Scan(&h.ID, &h.WorkItemID, &h.FromStepID, &h.ToStepID, &h.TransitionID, &h.TriggeredBy, &h.OnBehalfOf, &h.Reason, &h.Report, &h.Timestamp, &h.PrincipalKind, &h.Principal); err != nil {
			return nil, fmt.Errorf("scan transition_history: %w", err)
		}
		history = append(history, &h)
	}
	return history, rows.Err()
}

func (s *Store) UpsertExternalLink(ctx context.Context, link *domain.ExternalLink) error {
	return upsertExternalLink(ctx, s.db, link)
}

func upsertExternalLink(ctx context.Context, db queryer, link *domain.ExternalLink) error {
	if link.ID == "" {
		link.ID = "ext_" + strings.ReplaceAll(uuid.New().String(), "-", "")[:12]
	}
	_, err := db.ExecContext(ctx, `
		INSERT INTO external_links (id, work_item_id, service_type, adapter, external_id, url, required_approval)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (work_item_id, adapter, service_type, external_id) DO UPDATE SET url = EXCLUDED.url`,
		link.ID, link.WorkItemID, link.ServiceType, link.Adapter, link.ExternalID, link.URL, link.RequiredApproval)
	if err != nil {
		return fmt.Errorf("upsert external_link: %w", err)
	}
	return nil
}

func (s *Store) ListExternalLinks(ctx context.Context, workItemID string) ([]domain.ExternalLink, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, work_item_id, service_type, adapter, external_id, url, required_approval
		FROM external_links WHERE work_item_id = $1 ORDER BY id`, workItemID)
	if err != nil {
		return nil, fmt.Errorf("list external_links: %w", err)
	}
	defer rows.Close()
	return scanExternalLinks(rows)
}

func (s *Store) FindWorkItemByExternalLink(ctx context.Context, adapter, serviceType, externalID string) (*domain.WorkItem, error) {
	var workItemID string
	err := s.db.QueryRowContext(ctx, `
		SELECT work_item_id FROM external_links
		WHERE adapter = $1 AND service_type = $2 AND external_id = $3
		ORDER BY id DESC LIMIT 1`,
		adapter, serviceType, externalID).Scan(&workItemID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: external link %s/%s/%s", domain.ErrNotFound, adapter, serviceType, externalID)
	}
	if err != nil {
		return nil, fmt.Errorf("find work_item by external_link: %w", err)
	}
	return s.GetWorkItem(ctx, workItemID)
}

func (s *Store) ListExternalLinksByAdapter(ctx context.Context, adapter, serviceType string) ([]domain.ExternalLink, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, work_item_id, service_type, adapter, external_id, url, required_approval
		FROM external_links WHERE adapter = $1 AND service_type = $2 ORDER BY id`,
		adapter, serviceType)
	if err != nil {
		return nil, fmt.Errorf("list external_links by adapter: %w", err)
	}
	defer rows.Close()
	return scanExternalLinks(rows)
}

func scanExternalLinks(rows *sql.Rows) ([]domain.ExternalLink, error) {
	var links []domain.ExternalLink
	for rows.Next() {
		var link domain.ExternalLink
		if err := rows.Scan(&link.ID, &link.WorkItemID, &link.ServiceType, &link.Adapter, &link.ExternalID, &link.URL, &link.RequiredApproval); err != nil {
			return nil, fmt.Errorf("scan external_link: %w", err)
		}
		links = append(links, link)
	}
	return links, rows.Err()
}

func (s *Store) SearchWorkItems(ctx context.Context, f domain.WorkItemSearchFilter) ([]*domain.WorkItem, error) {
	items := []*domain.WorkItem{}
	query, args, ok := sqlquery.WorkItemSearchSQL(sqlquery.PostgresDialect, workItemColumns, f)
	if !ok {
		return items, nil
	}
	rows, err := s.db.QueryContext(ctx, q(query), args...)
	if err != nil {
		return nil, fmt.Errorf("search work_items: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		w, err := scanWorkItem(rows)
		if err != nil {
			return nil, fmt.Errorf("scan work_item: %w", err)
		}
		items = append(items, w)
	}
	return items, rows.Err()
}

func (s *Store) CountWorkItems(ctx context.Context, f domain.WorkItemSearchFilter) (int, error) {
	query, args, ok := sqlquery.WorkItemCountSQL(f)
	if !ok {
		return 0, nil
	}
	var n int
	if err := s.db.QueryRowContext(ctx, q(query), args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("count work_items: %w", err)
	}
	return n, nil
}

func (s *Store) CountWorkItemsByStep(ctx context.Context, instanceIDs []string) ([]domain.WorkItemStepCount, error) {
	query, args, ok := sqlquery.WorkItemStepCountSQL(instanceIDs)
	if !ok {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, q(query), args...)
	if err != nil {
		return nil, fmt.Errorf("count work_items by step: %w", err)
	}
	defer rows.Close()
	var out []domain.WorkItemStepCount
	for rows.Next() {
		var c domain.WorkItemStepCount
		if err := rows.Scan(&c.InstanceID, &c.StepID, &c.Count, &c.LastUpdatedAt); err != nil {
			return nil, fmt.Errorf("scan work_item step count: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) CountTags(ctx context.Context, instanceID string) ([]domain.TagCount, error) {
	rows, err := s.db.QueryContext(ctx, q(sqlquery.TagSetCountSQL), instanceID)
	if err != nil {
		return nil, fmt.Errorf("count tags: %w", err)
	}
	return sqlquery.CountTags(rows)
}
