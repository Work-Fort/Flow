// SPDX-License-Identifier: Apache-2.0
package postgres

// This file is identical in the sqlite and postgres packages except for the
// package clause: queries go through q() and lock with forUpdate.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlquery"
)

const milestoneColumns = `id, key, name, description, scope_type, scope_id, status, position, target_date, completed_at, created_at, updated_at`

// workItemColumns is every work_items column a domain.WorkItem holds, in the
// order scanWorkItem reads them. Prefix with "w." through workItemColumnsW.
const workItemColumns = `id, instance_id, title, description, current_step_id, assigned_agent_id, priority, fields, approved_commit, tags, milestone_id, bucket, rank, created_at, updated_at`

var workItemColumnsW = "w." + strings.ReplaceAll(workItemColumns, ", ", ", w.")

// queryer is what *sql.DB and *sql.Tx have in common.
type queryer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// nullStr scans a nullable text column into a string ("" for NULL).
type nullStr struct{ p *string }

func (n nullStr) Scan(src any) error {
	switch v := src.(type) {
	case nil:
		*n.p = ""
	case string:
		*n.p = v
	case []byte:
		*n.p = string(v)
	default:
		return fmt.Errorf("nullStr: unsupported type %T", src)
	}
	return nil
}

// tagsColumn scans the tags column, a JSON array of strings.
type tagsColumn struct{ p *[]string }

func (c tagsColumn) Scan(src any) error {
	var text string
	if err := (nullStr{&text}).Scan(src); err != nil {
		return err
	}
	tags, err := sqlquery.DecodeTags(text)
	*c.p = tags
	return err
}

// orNull stores "" as SQL NULL.
func orNull(s string) sql.NullString {
	return sql.NullString{String: s, Valid: s != ""}
}

// scanWorkItem reads a row selected with workItemColumns plus extra
// destinations after them.
func scanWorkItem(row rowScanner, extra ...any) (*domain.WorkItem, error) {
	var w domain.WorkItem
	var fieldsStr string
	dest := []any{&w.ID, &w.InstanceID, &w.Title, &w.Description, &w.CurrentStepID, &w.AssignedAgentID, &w.Priority,
		&fieldsStr, &w.ApprovedCommit, tagsColumn{&w.Tags}, nullStr{&w.MilestoneID}, &w.Bucket, &w.Rank, &w.CreatedAt, &w.UpdatedAt}
	if err := row.Scan(append(dest, extra...)...); err != nil {
		return nil, err
	}
	w.Fields = []byte(fieldsStr)
	return &w, nil
}

func collectWorkItems(rows *sql.Rows) ([]*domain.WorkItem, error) {
	defer rows.Close()
	var items []*domain.WorkItem
	for rows.Next() {
		w, err := scanWorkItem(rows)
		if err != nil {
			return nil, fmt.Errorf("scan work_item: %w", err)
		}
		items = append(items, w)
	}
	return items, rows.Err()
}

func scanMilestone(row rowScanner) (*domain.Milestone, error) {
	var m domain.Milestone
	var target, completed sql.NullTime
	if err := row.Scan(&m.ID, &m.Key, &m.Name, &m.Description, &m.ScopeType, &m.ScopeID, &m.Status, &m.Position,
		&target, &completed, &m.CreatedAt, &m.UpdatedAt); err != nil {
		return nil, err
	}
	m.TargetDate, m.CompletedAt = timePtr(target), timePtr(completed)
	return &m, nil
}

func getMilestone(ctx context.Context, db queryer, id string, lock bool) (*domain.Milestone, error) {
	query := `SELECT ` + milestoneColumns + ` FROM milestones WHERE id = ?`
	if lock {
		query += forUpdate
	}
	m, err := scanMilestone(db.QueryRowContext(ctx, q(query), id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: milestone %q", domain.ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("get milestone: %w", err)
	}
	return m, nil
}

// scopeOrder is the active and planned milestones of a scope, each by
// position.
type scopeOrder struct {
	scopeType domain.MilestoneScopeType
	scopeID   string
	active    []*domain.Milestone
	planned   []*domain.Milestone
	// was holds each milestone's stored status and position.
	was map[string][2]any
}

// lockScopes takes the scope locks of ms in one fixed order, so that two
// transactions locking the same scopes never wait on each other in a cycle.
func lockScopes(ctx context.Context, tx queryer, ms ...*domain.Milestone) error {
	type scope struct{ typ, id string }
	var scopes []scope
	for _, m := range ms {
		if m != nil {
			scopes = append(scopes, scope{string(m.ScopeType), m.ScopeID})
		}
	}
	slices.SortFunc(scopes, func(a, b scope) int { return strings.Compare(a.typ+"\x00"+a.id, b.typ+"\x00"+b.id) })
	for _, sc := range slices.Compact(scopes) {
		if err := lockMilestoneScope(ctx, tx, sc.typ, sc.id); err != nil {
			return err
		}
	}
	return nil
}

// lockedMilestone locks the scope of milestone id and then the milestone row.
// A milestone never changes scope, so the scope read before the lock holds.
func lockedMilestone(ctx context.Context, tx queryer, id string) (*domain.Milestone, error) {
	m, err := getMilestone(ctx, tx, id, false)
	if err != nil {
		return nil, err
	}
	if err := lockScopes(ctx, tx, m); err != nil {
		return nil, err
	}
	return getMilestone(ctx, tx, id, true)
}

// loadScope reads and locks the active and planned milestones of a scope.
// Callers hold the scope lock. Rows are locked in id order, which no
// transaction changes, and sorted by status and position here.
func loadScope(ctx context.Context, tx queryer, scopeType domain.MilestoneScopeType, scopeID string) (*scopeOrder, error) {
	rows, err := tx.QueryContext(ctx, q(`SELECT `+milestoneColumns+` FROM milestones
		WHERE scope_type = ? AND scope_id = ? AND status IN ('active', 'planned')
		ORDER BY id`+forUpdate), string(scopeType), scopeID)
	if err != nil {
		return nil, fmt.Errorf("load milestone scope: %w", err)
	}
	defer rows.Close()
	o := &scopeOrder{scopeType: scopeType, scopeID: scopeID, was: map[string][2]any{}}
	for rows.Next() {
		m, err := scanMilestone(rows)
		if err != nil {
			return nil, fmt.Errorf("scan milestone: %w", err)
		}
		o.was[m.ID] = [2]any{m.Status, m.Position}
		if m.Status == domain.MilestoneStatusActive {
			o.active = append(o.active, m)
		} else {
			o.planned = append(o.planned, m)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	byPosition := func(a, b *domain.Milestone) int {
		if a.Position != b.Position {
			return a.Position - b.Position
		}
		return strings.Compare(a.ID, b.ID)
	}
	slices.SortFunc(o.active, byPosition)
	slices.SortFunc(o.planned, byPosition)
	return o, nil
}

// remove takes id out of the order; it reports whether it was there.
func (o *scopeOrder) remove(id string) bool {
	for _, list := range []*[]*domain.Milestone{&o.active, &o.planned} {
		if i := slices.IndexFunc(*list, func(m *domain.Milestone) bool { return m.ID == id }); i >= 0 {
			*list = slices.Delete(*list, i, i+1)
			return true
		}
	}
	return false
}

// write stores the order: first every row of the scope moves to a negative
// position, then each gets its final status and position, so that no
// statement collides with the unique position index on either backend.
func (o *scopeOrder) write(ctx context.Context, tx queryer) error {
	if _, err := tx.ExecContext(ctx, q(`UPDATE milestones SET position = -position - 1
		WHERE scope_type = ? AND scope_id = ? AND status IN ('active', 'planned')`),
		string(o.scopeType), o.scopeID); err != nil {
		return fmt.Errorf("park milestone positions: %w", err)
	}
	set := func(list []*domain.Milestone, status domain.MilestoneStatus) error {
		for i, m := range list {
			m.Status, m.Position = status, i+1
			if o.was[m.ID] != [2]any{m.Status, m.Position} {
				m.UpdatedAt = domain.NextUpdatedAt(m.UpdatedAt)
			}
			if _, err := tx.ExecContext(ctx, q(`UPDATE milestones SET status = ?, position = ?, updated_at = ? WHERE id = ?`),
				string(m.Status), m.Position, m.UpdatedAt, m.ID); err != nil {
				return fmt.Errorf("set milestone position: %w", err)
			}
		}
		return nil
	}
	if err := set(o.active, domain.MilestoneStatusActive); err != nil {
		return err
	}
	return set(o.planned, domain.MilestoneStatusPlanned)
}

func (s *Store) CreateMilestone(ctx context.Context, m *domain.Milestone) error {
	if err := m.Validate(); err != nil {
		return err
	}
	if m.ID == "" {
		m.ID = "mst_" + strings.ReplaceAll(uuid.New().String(), "-", "")[:8]
	}
	now := domain.NormalizeTimestamp(time.Now())
	m.CreatedAt, m.UpdatedAt, m.CompletedAt = now, now, nil
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()
	if err := lockScopes(ctx, tx, m); err != nil {
		return err
	}
	o, err := loadScope(ctx, tx, m.ScopeType, m.ScopeID)
	if err != nil {
		return err
	}
	if m.Status == domain.MilestoneStatusActive {
		m.Position = len(o.active) + 1
	} else {
		m.Position = len(o.planned) + 1
	}
	if _, err := tx.ExecContext(ctx, q(`INSERT INTO milestones (`+milestoneColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		m.ID, m.Key, m.Name, m.Description, string(m.ScopeType), m.ScopeID, string(m.Status), m.Position,
		nullTime(m.TargetDate), nullTime(nil), m.CreatedAt, m.UpdatedAt); err != nil {
		if isUniqueViolation(err) {
			return fmt.Errorf("%w: milestone %q in %s %q", domain.ErrAlreadyExists, m.Key, m.ScopeType, m.ScopeID)
		}
		return fmt.Errorf("insert milestone: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

func (s *Store) GetMilestone(ctx context.Context, id string) (*domain.Milestone, error) {
	return getMilestone(ctx, s.db, id, false)
}

func (s *Store) ListMilestones(ctx context.Context, f domain.MilestoneFilter) ([]*domain.Milestone, error) {
	query := `SELECT ` + milestoneColumns + ` FROM milestones WHERE 1 = 1`
	var args []any
	if f.ScopeType != "" {
		query += ` AND scope_type = ?`
		args = append(args, string(f.ScopeType))
	}
	if f.ScopeID != "" {
		query += ` AND scope_id = ?`
		args = append(args, f.ScopeID)
	}
	if f.Status != "" {
		query += ` AND status = ?`
		args = append(args, string(f.Status))
	}
	query += milestoneOrder
	rows, err := s.db.QueryContext(ctx, q(query), args...)
	if err != nil {
		return nil, fmt.Errorf("list milestones: %w", err)
	}
	defer rows.Close()
	var out []*domain.Milestone
	for rows.Next() {
		m, err := scanMilestone(rows)
		if err != nil {
			return nil, fmt.Errorf("scan milestone: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) UpdateMilestone(ctx context.Context, id string, p *domain.MilestonePatch) (*domain.Milestone, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()
	m, err := getMilestone(ctx, tx, id, true)
	if err != nil {
		return nil, err
	}
	if p.Key != nil {
		m.Key = *p.Key
	}
	if p.Name != nil {
		m.Name = *p.Name
	}
	if p.Description != nil {
		m.Description = *p.Description
	}
	if p.TargetDate != nil {
		t := domain.NormalizeTimestamp(*p.TargetDate)
		m.TargetDate = &t
	}
	if p.ClearTargetDate {
		m.TargetDate = nil
	}
	m.UpdatedAt = domain.NextUpdatedAt(m.UpdatedAt)
	if _, err := tx.ExecContext(ctx, q(`UPDATE milestones SET key = ?, name = ?, description = ?, target_date = ?, updated_at = ? WHERE id = ?`),
		m.Key, m.Name, m.Description, nullTime(m.TargetDate), m.UpdatedAt, m.ID); err != nil {
		if isUniqueViolation(err) {
			return nil, fmt.Errorf("%w: milestone %q in %s %q", domain.ErrAlreadyExists, m.Key, m.ScopeType, m.ScopeID)
		}
		return nil, fmt.Errorf("update milestone: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	return m, nil
}

func (s *Store) DeleteMilestone(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()
	m, err := lockedMilestone(ctx, tx, id)
	if err != nil {
		return err
	}
	o, err := loadScope(ctx, tx, m.ScopeType, m.ScopeID)
	if err != nil {
		return err
	}
	o.remove(m.ID)
	// Its items go to the end of their instance's unassigned backlog, in
	// their order.
	items, err := groupItems(ctx, tx, m.ID, domain.BucketBacklog, "", "")
	if err != nil {
		return err
	}
	next := map[string]int64{}
	for _, it := range items {
		rank, ok := next[it.instanceID]
		if !ok {
			if rank, err = appendRank(ctx, tx, "", domain.BucketBacklog, it.instanceID, ""); err != nil {
				return err
			}
		}
		next[it.instanceID] = rank + domain.RankStep
		if err := setPlace(ctx, tx, it.id, "", domain.BucketBacklog, rank, it.updatedAt); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, q(`DELETE FROM milestones WHERE id = ?`), m.ID); err != nil {
		return fmt.Errorf("delete milestone: %w", err)
	}
	if err := o.write(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ActivateMilestone(ctx context.Context, id string, position int) (*domain.Milestone, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()
	m, err := lockedMilestone(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if m.Status == domain.MilestoneStatusCompleted {
		return nil, fmt.Errorf("%w: milestone %s is completed", domain.ErrInvalidState, m.Key)
	}
	o, err := loadScope(ctx, tx, m.ScopeType, m.ScopeID)
	if err != nil {
		return nil, err
	}
	o.remove(m.ID)
	if n := len(o.active); position == 0 || position > n+1 {
		position = n + 1
	}
	position = max(position, 1)
	o.active = slices.Insert(o.active, position-1, m)
	if err := o.write(ctx, tx); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	return m, nil
}

func (s *Store) ReorderMilestones(ctx context.Context, scopeType domain.MilestoneScopeType, scopeID string, status domain.MilestoneStatus, ids []string) ([]*domain.Milestone, error) {
	scopeID, err := domain.NormalizeMilestoneScope(scopeType, scopeID)
	if err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()
	if err := lockMilestoneScope(ctx, tx, string(scopeType), scopeID); err != nil {
		return nil, err
	}
	o, err := loadScope(ctx, tx, scopeType, scopeID)
	if err != nil {
		return nil, err
	}
	if status == "" && len(ids) > 0 {
		for _, m := range append(slices.Clone(o.active), o.planned...) {
			if m.ID == ids[0] {
				status = m.Status
			}
		}
	}
	var list *[]*domain.Milestone
	switch status {
	case domain.MilestoneStatusActive:
		list = &o.active
	case domain.MilestoneStatusPlanned:
		list = &o.planned
	default:
		return nil, fmt.Errorf("%w: reorder takes the active or the planned milestones of a scope", domain.ErrValidation)
	}
	byID := map[string]*domain.Milestone{}
	for _, m := range *list {
		byID[m.ID] = m
	}
	if len(ids) != len(*list) {
		return nil, fmt.Errorf("%w: give all %d %s milestones of %s %q, got %d", domain.ErrValidation, len(*list), status, scopeType, scopeID, len(ids))
	}
	ordered := make([]*domain.Milestone, 0, len(ids))
	for _, id := range ids {
		m, ok := byID[id]
		if !ok {
			return nil, fmt.Errorf("%w: %q is not one of the %s milestones of %s %q, or is given twice", domain.ErrValidation, id, status, scopeType, scopeID)
		}
		delete(byID, id)
		ordered = append(ordered, m)
	}
	*list = ordered
	if err := o.write(ctx, tx); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	return ordered, nil
}

func (s *Store) CompleteMilestone(ctx context.Context, id string, req domain.CompleteMilestoneRequest) (*domain.MilestoneCompletion, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()
	if req.CarryOverMilestoneID == id {
		return nil, fmt.Errorf("%w: a milestone cannot carry over into itself", domain.ErrValidation)
	}
	// Lock the scopes of the milestone and of an explicit carry-over target
	// (it may be in another scope) together, before any row lock.
	m, err := getMilestone(ctx, tx, id, false)
	if err != nil {
		return nil, err
	}
	var dest *domain.Milestone
	if req.CarryOverMilestoneID != "" {
		if dest, err = getMilestone(ctx, tx, req.CarryOverMilestoneID, false); errors.Is(err, domain.ErrNotFound) {
			return nil, fmt.Errorf("%w: carry-over milestone %q does not exist", domain.ErrValidation, req.CarryOverMilestoneID)
		} else if err != nil {
			return nil, err
		}
	}
	if err := lockScopes(ctx, tx, m, dest); err != nil {
		return nil, err
	}
	if m, err = getMilestone(ctx, tx, id, true); err != nil {
		return nil, err
	}
	if m.Status == domain.MilestoneStatusCompleted {
		return nil, fmt.Errorf("%w: milestone %s is already completed", domain.ErrInvalidState, m.Key)
	}
	o, err := loadScope(ctx, tx, m.ScopeType, m.ScopeID)
	if err != nil {
		return nil, err
	}
	o.remove(m.ID)

	// Where the open items go.
	switch {
	case dest != nil:
		if dest, err = getMilestone(ctx, tx, dest.ID, true); err != nil {
			return nil, err
		}
		if dest.Status == domain.MilestoneStatusCompleted {
			return nil, fmt.Errorf("%w: carry-over milestone %s is completed", domain.ErrValidation, dest.Key)
		}
	case len(o.active) > 0:
		dest = o.active[0]
	case len(o.planned) > 0:
		dest = o.planned[0]
	}

	// Which planned milestone becomes active.
	var promoted *domain.Milestone
	promote := len(o.active) == 0
	if req.PromoteNext != nil {
		promote = *req.PromoteNext
	}
	if promote && len(o.planned) > 0 {
		promoted = o.planned[0]
		o.planned = o.planned[1:]
		o.active = append(o.active, promoted)
	}

	now := domain.NormalizeTimestamp(time.Now())
	m.UpdatedAt = domain.NextUpdatedAt(m.UpdatedAt)
	m.Status, m.Position, m.CompletedAt = domain.MilestoneStatusCompleted, 0, &now
	if _, err := tx.ExecContext(ctx, q(`UPDATE milestones SET status = 'completed', position = 0, completed_at = ?, updated_at = ? WHERE id = ?`),
		now, m.UpdatedAt, m.ID); err != nil {
		return nil, fmt.Errorf("complete milestone: %w", err)
	}
	if err := o.write(ctx, tx); err != nil {
		return nil, err
	}

	// Carry the open items (those not at a terminal step) to the top of
	// the destination, keeping their order.
	open, err := groupItems(ctx, tx, m.ID, domain.BucketBacklog, "", `AND EXISTS (SELECT 1 FROM transitions t WHERE t.from_step_id = w.current_step_id)`)
	if err != nil {
		return nil, err
	}
	res := &domain.MilestoneCompletion{Milestone: m, CarriedItems: len(open)}
	destID := ""
	if dest != nil {
		destID = dest.ID
		res.CarryOverMilestoneID = dest.ID
		if err := checkScopeMembership(ctx, tx, dest, open); err != nil {
			return nil, err
		}
	}
	// A milestone is one group across instances; the unassigned backlog is
	// one group per instance.
	groupOf := func(it groupItem) string {
		if destID == "" {
			return it.instanceID
		}
		return ""
	}
	count := map[string]int64{}
	for _, it := range open {
		count[groupOf(it)]++
	}
	tops := map[string]int64{}
	for g := range count {
		if tops[g], err = topRank(ctx, tx, destID, domain.BucketBacklog, g); err != nil {
			return nil, err
		}
	}
	for _, it := range open {
		g := groupOf(it)
		rank := tops[g] - count[g]*domain.RankStep
		count[g]--
		if err := setPlace(ctx, tx, it.id, destID, domain.BucketBacklog, rank, it.updatedAt); err != nil {
			return nil, err
		}
	}
	if promoted != nil {
		res.PromotedMilestoneID = promoted.ID
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	return res, nil
}

// stackBand is the band of the default stack an item is in: 0 active
// milestones (above the cutline), 1 planned milestones, 2 unassigned backlog,
// 3 completed milestones, 4 icebox.
const stackBand = `CASE WHEN w.bucket = 'icebox' THEN 4
	WHEN w.milestone_id IS NULL THEN 2
	WHEN m.status = 'active' THEN 0
	WHEN m.status = 'planned' THEN 1
	ELSE 3 END`

var bandHorizons = [...]domain.WorkItemHorizon{domain.HorizonActive, domain.HorizonPlanned, domain.HorizonUnassigned, "completed", domain.HorizonIcebox}

func (s *Store) ListWorkItemsStacked(ctx context.Context, f domain.WorkItemFilter) ([]*domain.WorkItem, error) {
	if !domain.ValidHorizon(f.Horizon) {
		return nil, fmt.Errorf("%w: horizon %q must be active, planned, unassigned, icebox or all", domain.ErrValidation, f.Horizon)
	}
	query := `SELECT ` + workItemColumnsW + `, ` + stackBand + ` AS band
		FROM work_items w LEFT JOIN milestones m ON m.id = w.milestone_id
		WHERE w.instance_id = ?`
	args := []any{f.InstanceID}
	add := func(cond string, v any) {
		query += ` AND ` + cond
		args = append(args, v)
	}
	if f.StepID != "" {
		add(`w.current_step_id = ?`, f.StepID)
	}
	if f.AgentID != "" {
		add(`w.assigned_agent_id = ?`, f.AgentID)
	}
	if f.Priority != "" {
		add(`w.priority = ?`, string(f.Priority))
	}
	if f.MilestoneID != "" {
		add(`w.milestone_id = ?`, f.MilestoneID)
	}
	if f.Bucket != "" {
		add(`w.bucket = ?`, string(f.Bucket))
	}
	for _, tag := range f.Tags {
		add(`w.`+sqlquery.HasTag, sqlquery.TagPattern(tag))
	}
	switch f.Horizon {
	case domain.HorizonActive:
		query += ` AND ` + stackBand + ` = 0`
	case domain.HorizonPlanned:
		query += ` AND ` + stackBand + ` = 1`
	case domain.HorizonUnassigned:
		query += ` AND ` + stackBand + ` = 2`
	case domain.HorizonIcebox:
		query += ` AND ` + stackBand + ` = 4`
	case domain.HorizonAll:
	default:
		if !f.IncludeIcebox && f.Bucket != domain.BucketIcebox {
			query += ` AND w.bucket <> 'icebox'`
		}
	}
	query += ` ORDER BY band, m.position, m.scope_type, m.id, w.rank, w.created_at, w.id`
	rows, err := s.db.QueryContext(ctx, q(query), args...)
	if err != nil {
		return nil, fmt.Errorf("list work_items: %w", err)
	}
	defer rows.Close()
	var items []*domain.WorkItem
	for rows.Next() {
		var band int
		w, err := scanWorkItem(rows, &band)
		if err != nil {
			return nil, fmt.Errorf("scan work_item: %w", err)
		}
		if band >= 0 && band < len(bandHorizons) {
			w.Horizon = bandHorizons[band]
		}
		items = append(items, w)
	}
	return items, rows.Err()
}

func (s *Store) PlaceWorkItem(ctx context.Context, id string, p *domain.WorkItemPlacement) (*domain.WorkItem, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()
	w, err := scanWorkItem(tx.QueryRowContext(ctx, q(`SELECT `+workItemColumns+` FROM work_items WHERE id = ?`+forUpdate), id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: work_item %q", domain.ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("get work_item: %w", err)
	}
	if err := applyPlacement(ctx, tx, w, p); err != nil {
		return nil, err
	}
	if err := setPlace(ctx, tx, w.ID, w.MilestoneID, w.Bucket, w.Rank, w.UpdatedAt); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	return s.GetWorkItem(ctx, id)
}

// applyPlacement applies p to w, a stored item locked by tx: it sets w's
// milestone, bucket and rank, re-spacing w's new group when needed. The
// caller writes w's own row. Any error leaves tx to be rolled back.
func applyPlacement(ctx context.Context, tx queryer, w *domain.WorkItem, p *domain.WorkItemPlacement) error {
	moved, err := domain.ApplyPlacement(w, p)
	if err != nil {
		return err
	}
	if p.Empty() {
		return nil
	}
	if p.MilestoneID != nil && w.MilestoneID != "" {
		if err := checkMilestoneTarget(ctx, tx, w.MilestoneID, w.InstanceID); err != nil {
			return err
		}
	}
	switch {
	case p.Rank != nil:
		w.Rank = *p.Rank
	case p.BeforeItemID != "" || p.AfterItemID != "":
		if w.Rank, err = placeNextTo(ctx, tx, w, p.BeforeItemID, p.AfterItemID); err != nil {
			return err
		}
	case moved:
		if w.Rank, err = appendRank(ctx, tx, w.MilestoneID, w.Bucket, w.InstanceID, w.ID); err != nil {
			return err
		}
	}
	return nil
}

// checkMilestoneTarget checks that items of instanceID may be put in
// milestoneID.
func checkMilestoneTarget(ctx context.Context, tx queryer, milestoneID, instanceID string) error {
	m, err := getMilestone(ctx, tx, milestoneID, false)
	if errors.Is(err, domain.ErrNotFound) {
		return fmt.Errorf("%w: milestone %q does not exist", domain.ErrValidation, milestoneID)
	}
	if err != nil {
		return err
	}
	if m.Status == domain.MilestoneStatusCompleted {
		return fmt.Errorf("%w: milestone %s is completed", domain.ErrValidation, m.Key)
	}
	inst, err := instanceScope(ctx, tx, instanceID)
	if err != nil {
		return err
	}
	return domain.MilestoneAccepts(m, inst)
}

// instanceScope reads the team and project of an instance and keeps them from
// changing until the transaction ends.
func instanceScope(ctx context.Context, tx queryer, instanceID string) (*domain.WorkflowInstance, error) {
	inst := &domain.WorkflowInstance{ID: instanceID}
	err := tx.QueryRowContext(ctx, q(`SELECT team_id, COALESCE(project_id, '') FROM workflow_instances WHERE id = ?`+forShare), instanceID).
		Scan(&inst.TeamID, &inst.ProjectID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: instance %q", domain.ErrNotFound, instanceID)
	}
	if err != nil {
		return nil, fmt.Errorf("get instance scope: %w", err)
	}
	return inst, nil
}

func checkScopeMembership(ctx context.Context, tx queryer, dest *domain.Milestone, items []groupItem) error {
	seen := map[string]bool{}
	for _, it := range items {
		if seen[it.instanceID] {
			continue
		}
		seen[it.instanceID] = true
		inst, err := instanceScope(ctx, tx, it.instanceID)
		if err != nil {
			return err
		}
		if err := domain.MilestoneAccepts(dest, inst); err != nil {
			return fmt.Errorf("cannot carry item %s over: %w", it.id, err)
		}
	}
	return nil
}

type groupItem struct {
	id, instanceID string
	rank           int64
	updatedAt      time.Time
}

// groupWhere selects a ranking group. The items of a milestone form one
// group across instances (team and org milestones span instances); the
// unassigned backlog and the icebox are one group per instance, so that
// ranking an item there never reads or moves another instance's items.
// instanceID is ignored for milestone groups.
func groupWhere(milestoneID string, bucket domain.Bucket, instanceID string) (string, []any) {
	if milestoneID != "" {
		return `w.milestone_id = ? AND w.bucket = ?`, []any{milestoneID, string(bucket)}
	}
	if instanceID != "" {
		return `w.milestone_id IS NULL AND w.bucket = ? AND w.instance_id = ?`, []any{string(bucket), instanceID}
	}
	return `w.milestone_id IS NULL AND w.bucket = ?`, []any{string(bucket)}
}

// groupItems returns the items of a group in order, with extra conditions.
func groupItems(ctx context.Context, tx queryer, milestoneID string, bucket domain.Bucket, instanceID, extra string) ([]groupItem, error) {
	where, args := groupWhere(milestoneID, bucket, instanceID)
	rows, err := tx.QueryContext(ctx, q(`SELECT w.id, w.instance_id, w.rank, w.updated_at FROM work_items w
		WHERE `+where+` `+extra+` ORDER BY w.rank, w.created_at, w.id`), args...)
	if err != nil {
		return nil, fmt.Errorf("list group items: %w", err)
	}
	defer rows.Close()
	var out []groupItem
	for rows.Next() {
		var it groupItem
		if err := rows.Scan(&it.id, &it.instanceID, &it.rank, &it.updatedAt); err != nil {
			return nil, fmt.Errorf("scan group item: %w", err)
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// appendRank is the rank after the last item of a group, ignoring except.
func appendRank(ctx context.Context, tx queryer, milestoneID string, bucket domain.Bucket, instanceID, except string) (int64, error) {
	where, args := groupWhere(milestoneID, bucket, instanceID)
	var last sql.NullInt64
	if err := tx.QueryRowContext(ctx, q(`SELECT MAX(w.rank) FROM work_items w WHERE `+where+` AND w.id <> ?`),
		append(args, except)...).Scan(&last); err != nil {
		return 0, fmt.Errorf("last rank: %w", err)
	}
	return last.Int64 + domain.RankStep, nil
}

// topRank is the rank of the first item of a group, or RankStep when the
// group is empty: items ranked below it come first.
func topRank(ctx context.Context, tx queryer, milestoneID string, bucket domain.Bucket, instanceID string) (int64, error) {
	where, args := groupWhere(milestoneID, bucket, instanceID)
	var first sql.NullInt64
	if err := tx.QueryRowContext(ctx, q(`SELECT MIN(w.rank) FROM work_items w WHERE `+where), args...).Scan(&first); err != nil {
		return 0, fmt.Errorf("first rank: %w", err)
	}
	if !first.Valid {
		return domain.RankStep * 2, nil
	}
	return first.Int64, nil
}

// placeNextTo returns a rank that puts w right before (or after) a neighbour
// in w's group, re-spacing the whole group when there is no room.
func placeNextTo(ctx context.Context, tx queryer, w *domain.WorkItem, beforeID, afterID string) (int64, error) {
	neighbour := beforeID + afterID
	if neighbour == w.ID {
		return 0, fmt.Errorf("%w: an item cannot be placed next to itself", domain.ErrValidation)
	}
	items, err := groupItems(ctx, tx, w.MilestoneID, w.Bucket, w.InstanceID, "")
	if err != nil {
		return 0, err
	}
	items = slices.DeleteFunc(items, func(it groupItem) bool { return it.id == w.ID })
	i := slices.IndexFunc(items, func(it groupItem) bool { return it.id == neighbour })
	if i < 0 {
		return 0, fmt.Errorf("%w: item %q is not in the same milestone and bucket as %s", domain.ErrValidation, neighbour, w.ID)
	}
	at := i // insertion index in items
	if afterID != "" {
		at = i + 1
	}
	var lo, hi int64
	switch {
	case at > 0 && at < len(items):
		lo, hi = items[at-1].rank, items[at].rank
	case at == 0:
		hi = items[0].rank
		lo = hi - 2*domain.RankStep
	default:
		lo = items[len(items)-1].rank
		hi = lo + 2*domain.RankStep
	}
	if hi-lo >= 2 {
		return lo + (hi-lo)/2, nil
	}
	// No room: re-space the group with w in its new place.
	var rank int64
	for j := 0; j <= len(items); j++ {
		r := int64(j+1) * domain.RankStep
		switch {
		case j == at:
			rank = r
		case j < at:
			if err := setRank(ctx, tx, items[j], r); err != nil {
				return 0, err
			}
		default:
			if err := setRank(ctx, tx, items[j-1], r); err != nil {
				return 0, err
			}
		}
	}
	return rank, nil
}

func setRank(ctx context.Context, tx queryer, it groupItem, rank int64) error {
	if it.rank == rank {
		return nil
	}
	if _, err := tx.ExecContext(ctx, q(`UPDATE work_items SET rank = ? WHERE id = ?`), rank, it.id); err != nil {
		return fmt.Errorf("re-space ranks: %w", err)
	}
	return nil
}

func setPlace(ctx context.Context, tx queryer, id, milestoneID string, bucket domain.Bucket, rank int64, prevUpdatedAt time.Time) error {
	if _, err := tx.ExecContext(ctx, q(`UPDATE work_items SET milestone_id = ?, bucket = ?, rank = ?, updated_at = ? WHERE id = ?`),
		orNull(milestoneID), string(bucket), rank, domain.NextUpdatedAt(prevUpdatedAt), id); err != nil {
		return fmt.Errorf("place work_item: %w", err)
	}
	return nil
}
