// SPDX-License-Identifier: Apache-2.0
package sqlite

import (
	"context"
	"fmt"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

var _ domain.WebhookOutboxStore = (*Store)(nil)

// EnqueueWebhooks implements domain.WebhookOutboxStore.
func (s *Store) EnqueueWebhooks(ctx context.Context, msgs []*domain.WebhookMessage) error {
	if len(msgs) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("enqueue webhooks: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, m := range msgs {
		m.CreatedAt = domain.NormalizeTimestamp(m.CreatedAt)
		m.NextAttemptAt = domain.NormalizeTimestamp(m.NextAttemptAt)
		m.Status = domain.WebhookPending
		res, err := tx.ExecContext(ctx, `INSERT INTO webhook_outbox
			(webhook_id, subscriber_id, order_key, event_type, body, status, attempts, next_attempt_at, last_error, created_at)
			VALUES (?, ?, ?, ?, ?, 'pending', 0, ?, '', ?)`,
			m.WebhookID, m.SubscriberID, m.OrderKey, m.EventType, m.Body, m.NextAttemptAt, m.CreatedAt)
		if err != nil {
			return fmt.Errorf("enqueue webhooks: %w", err)
		}
		if m.Seq, err = res.LastInsertId(); err != nil {
			return fmt.Errorf("enqueue webhooks: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("enqueue webhooks: %w", err)
	}
	return nil
}

// DueWebhooks implements domain.WebhookOutboxStore.
func (s *Store) DueWebhooks(ctx context.Context, now time.Time, limit int) ([]*domain.WebhookMessage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT o.seq, o.webhook_id, o.subscriber_id, o.order_key, o.event_type, o.body,
		o.status, o.attempts, o.next_attempt_at, o.last_error, o.created_at
		FROM webhook_outbox o
		WHERE o.status = 'pending' AND o.next_attempt_at <= ?
		AND NOT EXISTS (SELECT 1 FROM webhook_outbox p WHERE p.status = 'pending'
			AND p.subscriber_id = o.subscriber_id AND p.order_key = o.order_key AND p.seq < o.seq)
		ORDER BY o.seq LIMIT ?`, domain.NormalizeTimestamp(now), limit)
	if err != nil {
		return nil, fmt.Errorf("due webhooks: %w", err)
	}
	defer rows.Close()
	var out []*domain.WebhookMessage
	for rows.Next() {
		var m domain.WebhookMessage
		if err := rows.Scan(&m.Seq, &m.WebhookID, &m.SubscriberID, &m.OrderKey, &m.EventType, &m.Body,
			&m.Status, &m.Attempts, &m.NextAttemptAt, &m.LastError, &m.CreatedAt); err != nil {
			return nil, fmt.Errorf("due webhooks: %w", err)
		}
		m.NextAttemptAt, m.CreatedAt = m.NextAttemptAt.UTC(), m.CreatedAt.UTC()
		out = append(out, &m)
	}
	return out, rows.Err()
}

// FinishWebhook implements domain.WebhookOutboxStore.
func (s *Store) FinishWebhook(ctx context.Context, seq int64, status, lastError string, attempts int) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE webhook_outbox SET status = ?, last_error = ?, attempts = ? WHERE seq = ?`,
		status, lastError, attempts, seq); err != nil {
		return fmt.Errorf("finish webhook: %w", err)
	}
	return nil
}

// RetryWebhook implements domain.WebhookOutboxStore.
func (s *Store) RetryWebhook(ctx context.Context, seq int64, attempts int, next time.Time, lastError string) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE webhook_outbox SET attempts = ?, next_attempt_at = ?, last_error = ? WHERE seq = ?`,
		attempts, domain.NormalizeTimestamp(next), lastError, seq); err != nil {
		return fmt.Errorf("retry webhook: %w", err)
	}
	return nil
}

// PruneWebhooks implements domain.WebhookOutboxStore.
func (s *Store) PruneWebhooks(ctx context.Context, before time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM webhook_outbox WHERE status IN ('delivered', 'failed') AND created_at < ?`,
		domain.NormalizeTimestamp(before))
	if err != nil {
		return 0, fmt.Errorf("prune webhooks: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("prune webhooks: %w", err)
	}
	return n, nil
}
