// SPDX-License-Identifier: Apache-2.0
package postgres

// This file is shared word for word with the postgres package, apart from
// the package name: the dialects differ only in q (schedules_sql.go).

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

const scheduleColumns = `id, name, agent_id, project_id, instance_id, cron_expr, interval_ns, run_at,
	prompt, target, enabled, next_run_at, last_fired_at, labels_json, payload_json, metadata_json,
	work_item_json, work_item_id, only_in_step_id, created_by, created_at, updated_at`

const agentWakeColumns = `seq, wake_id, agent_id, schedule_id, work_item_id, name, reason, prompt, fired_at,
	labels_json, context_json, acked_at, expires_at, created_at`

func nullTime(t *time.Time) sql.NullTime {
	if t == nil || t.IsZero() {
		return sql.NullTime{}
	}
	return sql.NullTime{Time: domain.NormalizeTimestamp(*t), Valid: true}
}

func timePtr(n sql.NullTime) *time.Time {
	if !n.Valid {
		return nil
	}
	t := n.Time.UTC()
	return &t
}

func labelsText(m map[string]string) (string, error) {
	if len(m) == 0 {
		return "", nil
	}
	b, err := json.Marshal(m)
	return string(b), err
}

func labelsFromText(s string) (map[string]string, error) {
	if s == "" {
		return nil, nil
	}
	var m map[string]string
	err := json.Unmarshal([]byte(s), &m)
	return m, err
}

func rawFromText(s string) json.RawMessage {
	if s == "" {
		return nil
	}
	return json.RawMessage(s)
}

func scheduleArgs(sc *domain.Schedule) ([]any, error) {
	labels, err := labelsText(sc.Labels)
	if err != nil {
		return nil, fmt.Errorf("encode labels: %w", err)
	}
	workItem := ""
	if sc.WorkItem != nil {
		b, err := json.Marshal(sc.WorkItem)
		if err != nil {
			return nil, fmt.Errorf("encode work_item: %w", err)
		}
		workItem = string(b)
	}
	return []any{sc.Name, sc.AgentID, sc.ProjectID, sc.InstanceID, sc.CronExpr, int64(sc.Interval), nullTime(sc.RunAt),
		sc.Prompt, sc.Target, sc.Enabled, nullTime(sc.NextRunAt), nullTime(sc.LastFiredAt), labels,
		string(sc.Payload), string(sc.Metadata), workItem, sc.WorkItemID, sc.OnlyInStepID}, nil
}

func (s *Store) CreateSchedule(ctx context.Context, sc *domain.Schedule) error {
	now := domain.NormalizeTimestamp(time.Now())
	if sc.CreatedAt.IsZero() {
		sc.CreatedAt = now
	}
	sc.CreatedAt = domain.NormalizeTimestamp(sc.CreatedAt)
	sc.UpdatedAt = now
	args, err := scheduleArgs(sc)
	if err != nil {
		return fmt.Errorf("create schedule: %w", err)
	}
	args = append([]any{sc.ID}, args...)
	args = append(args, sc.CreatedBy, sc.CreatedAt, sc.UpdatedAt)
	_, err = s.db.ExecContext(ctx, q(`INSERT INTO schedules (`+scheduleColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`), args...)
	if isUniqueViolation(err) {
		return fmt.Errorf("%w: schedule %q", domain.ErrAlreadyExists, sc.ID)
	}
	if err != nil {
		return fmt.Errorf("create schedule: %w", err)
	}
	return nil
}

func (s *Store) UpdateSchedule(ctx context.Context, sc *domain.Schedule) error {
	sc.UpdatedAt = domain.NormalizeTimestamp(time.Now())
	args, err := scheduleArgs(sc)
	if err != nil {
		return fmt.Errorf("update schedule: %w", err)
	}
	args = append(args, sc.UpdatedAt, sc.ID)
	res, err := s.db.ExecContext(ctx, q(`UPDATE schedules SET
		name = ?, agent_id = ?, project_id = ?, instance_id = ?, cron_expr = ?, interval_ns = ?, run_at = ?,
		prompt = ?, target = ?, enabled = ?, next_run_at = ?, last_fired_at = ?, labels_json = ?,
		payload_json = ?, metadata_json = ?, work_item_json = ?, work_item_id = ?, only_in_step_id = ?, updated_at = ?
		WHERE id = ?`), args...)
	if err != nil {
		return fmt.Errorf("update schedule: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: schedule %q", domain.ErrNotFound, sc.ID)
	}
	return nil
}

func (s *Store) DeleteSchedule(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, q(`DELETE FROM schedules WHERE id = ?`), id)
	if err != nil {
		return fmt.Errorf("delete schedule: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: schedule %q", domain.ErrNotFound, id)
	}
	return nil
}

func scanSchedule(r rowScanner) (*domain.Schedule, error) {
	var sc domain.Schedule
	var interval int64
	var runAt, next, last sql.NullTime
	var labels, payload, metadata, workItem string
	if err := r.Scan(&sc.ID, &sc.Name, &sc.AgentID, &sc.ProjectID, &sc.InstanceID, &sc.CronExpr, &interval, &runAt,
		&sc.Prompt, &sc.Target, &sc.Enabled, &next, &last, &labels, &payload, &metadata,
		&workItem, &sc.WorkItemID, &sc.OnlyInStepID, &sc.CreatedBy, &sc.CreatedAt, &sc.UpdatedAt); err != nil {
		return nil, err
	}
	if workItem != "" {
		sc.WorkItem = &domain.ScheduleWorkItem{}
		if err := json.Unmarshal([]byte(workItem), sc.WorkItem); err != nil {
			return nil, fmt.Errorf("decode work_item of schedule %q: %w", sc.ID, err)
		}
	}
	sc.Interval = time.Duration(interval)
	sc.RunAt, sc.NextRunAt, sc.LastFiredAt = timePtr(runAt), timePtr(next), timePtr(last)
	sc.Payload, sc.Metadata = rawFromText(payload), rawFromText(metadata)
	sc.CreatedAt, sc.UpdatedAt = sc.CreatedAt.UTC(), sc.UpdatedAt.UTC()
	var err error
	if sc.Labels, err = labelsFromText(labels); err != nil {
		return nil, fmt.Errorf("decode labels of schedule %q: %w", sc.ID, err)
	}
	return &sc, nil
}

func (s *Store) GetSchedule(ctx context.Context, id string) (*domain.Schedule, error) {
	sc, err := scanSchedule(s.db.QueryRowContext(ctx, q(`SELECT `+scheduleColumns+` FROM schedules WHERE id = ?`), id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: schedule %q", domain.ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("get schedule: %w", err)
	}
	return sc, nil
}

func (s *Store) querySchedules(ctx context.Context, query string, args ...any) ([]*domain.Schedule, error) {
	rows, err := s.db.QueryContext(ctx, q(query), args...)
	if err != nil {
		return nil, fmt.Errorf("list schedules: %w", err)
	}
	defer rows.Close()
	var out []*domain.Schedule
	for rows.Next() {
		sc, err := scanSchedule(rows)
		if err != nil {
			return nil, fmt.Errorf("list schedules: %w", err)
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

func (s *Store) ListSchedules(ctx context.Context, f domain.ScheduleFilter) ([]*domain.Schedule, error) {
	var where []string
	var args []any
	for _, c := range []struct{ col, val string }{
		{"agent_id", f.AgentID}, {"project_id", f.ProjectID}, {"instance_id", f.InstanceID}, {"name", f.Name},
		{"work_item_id", f.WorkItemID},
	} {
		if c.val != "" {
			where = append(where, c.col+" = ?")
			args = append(args, c.val)
		}
	}
	if f.Enabled != nil {
		where = append(where, "enabled = ?")
		args = append(args, *f.Enabled)
	}
	query := `SELECT ` + scheduleColumns + ` FROM schedules`
	if len(where) > 0 {
		query += ` WHERE ` + strings.Join(where, " AND ")
	}
	return s.querySchedules(ctx, query+` ORDER BY created_at, id`, args...)
}

func (s *Store) ListDueSchedules(ctx context.Context, now time.Time, limit int) ([]*domain.Schedule, error) {
	if limit <= 0 {
		limit = 100
	}
	return s.querySchedules(ctx, `SELECT `+scheduleColumns+` FROM schedules
		WHERE enabled = ? AND next_run_at IS NOT NULL AND next_run_at <= ?
		ORDER BY next_run_at, id LIMIT ?`, true, domain.NormalizeTimestamp(now), limit)
}

func (s *Store) ClaimScheduleRun(ctx context.Context, id string, dueAt time.Time, next, lastFiredAt *time.Time, enabled bool) (bool, error) {
	res, err := s.db.ExecContext(ctx, q(`UPDATE schedules SET
		next_run_at = ?, enabled = ?, last_fired_at = COALESCE(?, last_fired_at), updated_at = ?
		WHERE id = ? AND enabled = ? AND next_run_at = ?`),
		nullTime(next), enabled, nullTime(lastFiredAt), domain.NormalizeTimestamp(time.Now()),
		id, true, domain.NormalizeTimestamp(dueAt))
	if err != nil {
		return false, fmt.Errorf("claim schedule run: %w", err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

func (s *Store) EnqueueAgentWake(ctx context.Context, w *domain.AgentWake, supersede bool) error {
	labels, err := labelsText(w.Labels)
	if err != nil {
		return fmt.Errorf("enqueue wake: encode labels: %w", err)
	}
	now := domain.NormalizeTimestamp(time.Now())
	w.CreatedAt = now
	w.FiredAt = domain.NormalizeTimestamp(w.FiredAt)
	w.ExpiresAt = domain.NormalizeTimestamp(w.ExpiresAt)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("enqueue wake: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	if supersede && w.ScheduleID != "" {
		if _, err := tx.ExecContext(ctx, q(`UPDATE agent_wakes SET acked_at = ?
			WHERE agent_id = ? AND schedule_id = ? AND work_item_id = ? AND acked_at IS NULL`),
			now, w.AgentID, w.ScheduleID, w.WorkItemID); err != nil {
			return fmt.Errorf("enqueue wake: supersede: %w", err)
		}
	}
	if err := tx.QueryRowContext(ctx, q(`INSERT INTO agent_wakes
		(wake_id, agent_id, schedule_id, work_item_id, name, reason, prompt, fired_at, labels_json, context_json, acked_at, expires_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, ?, ?) RETURNING seq`),
		w.WakeID, w.AgentID, w.ScheduleID, w.WorkItemID, w.Name, w.Reason, w.Prompt, w.FiredAt, labels, string(w.Context),
		w.ExpiresAt, w.CreatedAt).Scan(&w.Seq); err != nil {
		if isUniqueViolation(err) {
			return fmt.Errorf("%w: wake %q", domain.ErrAlreadyExists, w.WakeID)
		}
		return fmt.Errorf("enqueue wake: %w", err)
	}
	w.AckedAt = nil
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("enqueue wake: %w", err)
	}
	return nil
}

func scanAgentWake(r rowScanner) (*domain.AgentWake, error) {
	var w domain.AgentWake
	var labels, wctx string
	var acked sql.NullTime
	if err := r.Scan(&w.Seq, &w.WakeID, &w.AgentID, &w.ScheduleID, &w.WorkItemID, &w.Name, &w.Reason, &w.Prompt, &w.FiredAt,
		&labels, &wctx, &acked, &w.ExpiresAt, &w.CreatedAt); err != nil {
		return nil, err
	}
	w.AckedAt, w.Context = timePtr(acked), rawFromText(wctx)
	w.FiredAt, w.ExpiresAt, w.CreatedAt = w.FiredAt.UTC(), w.ExpiresAt.UTC(), w.CreatedAt.UTC()
	var err error
	if w.Labels, err = labelsFromText(labels); err != nil {
		return nil, fmt.Errorf("decode labels of wake %q: %w", w.WakeID, err)
	}
	return &w, nil
}

func (s *Store) GetAgentWake(ctx context.Context, wakeID string) (*domain.AgentWake, error) {
	w, err := scanAgentWake(s.db.QueryRowContext(ctx, q(`SELECT `+agentWakeColumns+` FROM agent_wakes WHERE wake_id = ?`), wakeID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: wake %q", domain.ErrNotFound, wakeID)
	}
	if err != nil {
		return nil, fmt.Errorf("get wake: %w", err)
	}
	return w, nil
}

func (s *Store) ListPendingAgentWakes(ctx context.Context, agentID string, afterSeq int64, now time.Time) ([]*domain.AgentWake, error) {
	rows, err := s.db.QueryContext(ctx, q(`SELECT `+agentWakeColumns+` FROM agent_wakes
		WHERE agent_id = ? AND acked_at IS NULL AND expires_at > ? AND seq > ?
		ORDER BY seq`), agentID, domain.NormalizeTimestamp(now), afterSeq)
	if err != nil {
		return nil, fmt.Errorf("list wakes: %w", err)
	}
	defer rows.Close()
	var out []*domain.AgentWake
	for rows.Next() {
		w, err := scanAgentWake(rows)
		if err != nil {
			return nil, fmt.Errorf("list wakes: %w", err)
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func (s *Store) ListAgentsWithPendingWakes(ctx context.Context, now time.Time) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, q(`SELECT DISTINCT agent_id FROM agent_wakes
		WHERE acked_at IS NULL AND expires_at > ? ORDER BY agent_id`), domain.NormalizeTimestamp(now))
	if err != nil {
		return nil, fmt.Errorf("list agents with pending wakes: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan agent with pending wakes: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (s *Store) AckAgentWake(ctx context.Context, wakeID string, now time.Time) (*domain.AgentWake, error) {
	if _, err := s.db.ExecContext(ctx, q(`UPDATE agent_wakes SET acked_at = ? WHERE wake_id = ? AND acked_at IS NULL`),
		domain.NormalizeTimestamp(now), wakeID); err != nil {
		return nil, fmt.Errorf("ack wake: %w", err)
	}
	return s.GetAgentWake(ctx, wakeID)
}

func (s *Store) PurgeAgentWakes(ctx context.Context, now, ackedBefore time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, q(`DELETE FROM agent_wakes WHERE expires_at <= ? OR (acked_at IS NOT NULL AND acked_at < ?)`),
		domain.NormalizeTimestamp(now), domain.NormalizeTimestamp(ackedBefore))
	if err != nil {
		return 0, fmt.Errorf("purge wakes: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}
