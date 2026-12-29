// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

const notificationColumns = `id, kind, recipient_principal, target_role, project_id, instance_id, work_item_id, channel,
	title, body, urgency, route, action, step_id, up_to_id, sent_at, dismissed_at`

// CreateNotification stores n and sets n.ID.
func (s *Store) CreateNotification(ctx context.Context, n *domain.Notification) error {
	if n.SentAt.IsZero() {
		n.SentAt = time.Now()
	}
	n.SentAt = domain.NormalizeTimestamp(n.SentAt)
	var dismissed any
	if n.DismissedAt != nil {
		dismissed = domain.NormalizeTimestamp(*n.DismissedAt)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("create notification: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// One insert at a time, so that rows become visible in the order of their
	// IDs: a reader whose cursor passed an ID never looks for it again.
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('flow-notifications', 0))`); err != nil {
		return fmt.Errorf("create notification: %w", err)
	}
	err = tx.QueryRowContext(ctx, q(`INSERT INTO notifications (kind, recipient_principal, target_role, project_id, instance_id,
		work_item_id, channel, title, body, urgency, route, action, step_id, up_to_id, sent_at, dismissed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`),
		n.Kind, n.RecipientPrincipal, n.TargetRole, n.ProjectID, n.InstanceID, n.WorkItemID, n.Channel,
		n.Title, n.Body, n.Urgency, n.Route, n.Action, n.StepID, n.UpToID, n.SentAt, dismissed).Scan(&n.ID)
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		return fmt.Errorf("create notification: %w", err)
	}
	return nil
}

// dismissWhere is the condition selecting the active notifications f selects.
func dismissWhere(f domain.NotificationDismissFilter) (string, []any) {
	where := []string{"kind = ?", "dismissed_at IS NULL", "work_item_id = ?"}
	args := []any{domain.NotificationKindNotification, f.WorkItemID}
	if len(f.Principals) > 0 {
		marks := make([]string, len(f.Principals))
		for i, p := range f.Principals {
			marks[i] = "?"
			args = append(args, strings.ToLower(p))
		}
		where = append(where, "recipient_principal <> ''", "LOWER(recipient_principal) IN ("+strings.Join(marks, ", ")+")")
	}
	if f.RolesOnly {
		where = append(where, "target_role <> ''")
	}
	return strings.Join(where, " AND "), args
}

// DismissNotifications marks the active notifications f selects dismissed.
func (s *Store) DismissNotifications(ctx context.Context, f domain.NotificationDismissFilter, at time.Time) (int64, error) {
	if f.WorkItemID == "" {
		return 0, fmt.Errorf("%w: dismiss notifications: no work item", domain.ErrValidation)
	}
	at = domain.NormalizeTimestamp(at)
	where, args := dismissWhere(f)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("dismiss notifications: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var upTo sql.NullInt64
	if err := tx.QueryRowContext(ctx, q(`SELECT MAX(id) FROM notifications WHERE `+where), args...).Scan(&upTo); err != nil {
		return 0, fmt.Errorf("dismiss notifications: %w", err)
	}
	if !upTo.Valid {
		return 0, nil
	}
	if _, err := tx.ExecContext(ctx, q(`UPDATE notifications SET dismissed_at = ? WHERE `+where+` AND id <= ?`),
		append(append([]any{at}, args...), upTo.Int64)...); err != nil {
		return 0, fmt.Errorf("dismiss notifications: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("dismiss notifications: %w", err)
	}
	return upTo.Int64, nil
}

// ListNotifications returns the rows q selects, ascending by ID.
func (s *Store) ListNotifications(ctx context.Context, nq domain.NotificationQuery) ([]*domain.Notification, error) {
	where := []string{"id > ?"}
	args := []any{nq.AfterID}
	if nq.ActiveOnly {
		where = append(where, "kind = ?", "dismissed_at IS NULL")
		args = append(args, domain.NotificationKindNotification)
	}
	if nq.WorkItemID != "" {
		where = append(where, "work_item_id = ?")
		args = append(args, nq.WorkItemID)
	}
	if len(nq.Recipients)+len(nq.Roles) > 0 {
		var to []string
		for _, p := range nq.Recipients {
			to = append(to, "LOWER(recipient_principal) = ?")
			args = append(args, strings.ToLower(p))
		}
		for _, r := range nq.Roles {
			to = append(to, "target_role = ?")
			args = append(args, r)
		}
		where = append(where, "("+strings.Join(to, " OR ")+")")
	}
	query := `SELECT ` + notificationColumns + ` FROM notifications WHERE ` + strings.Join(where, " AND ") + ` ORDER BY id`
	if nq.Limit > 0 {
		query += ` LIMIT ?`
		args = append(args, nq.Limit)
	}
	rows, err := s.db.QueryContext(ctx, q(query), args...)
	if err != nil {
		return nil, fmt.Errorf("list notifications: %w", err)
	}
	defer rows.Close()
	var out []*domain.Notification
	for rows.Next() {
		var (
			n         domain.Notification
			dismissed sql.NullTime
		)
		if err := rows.Scan(&n.ID, &n.Kind, &n.RecipientPrincipal, &n.TargetRole, &n.ProjectID, &n.InstanceID, &n.WorkItemID,
			&n.Channel, &n.Title, &n.Body, &n.Urgency, &n.Route, &n.Action, &n.StepID, &n.UpToID, &n.SentAt, &dismissed); err != nil {
			return nil, fmt.Errorf("scan notification: %w", err)
		}
		n.SentAt = n.SentAt.UTC()
		if dismissed.Valid {
			t := dismissed.Time.UTC()
			n.DismissedAt = &t
		}
		out = append(out, &n)
	}
	return out, rows.Err()
}

// LatestNotificationID returns the greatest ID, 0 without rows.
func (s *Store) LatestNotificationID(ctx context.Context) (int64, error) {
	var id int64
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM notifications`).Scan(&id); err != nil {
		return 0, fmt.Errorf("latest notification: %w", err)
	}
	return id, nil
}
