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

const gateCardColumns = `id, work_item_id, instance_id, step_id, channel, question_message_id, question_seq, question,
	options_json, allow_other, other_action, allowed_responders_json, status,
	resolved_reply_message_id, resolved_by, resolved_at, created_at, subject_id, subject_digest`

// CreateGateCard stores c.
func (s *Store) CreateGateCard(ctx context.Context, c *domain.GateCard) error {
	if c.CreatedAt.IsZero() {
		c.CreatedAt = domain.NormalizeTimestamp(time.Now())
	}
	if c.Status == "" {
		c.Status = domain.GateCardOpen
	}
	opts, err := json.Marshal(gateCardOptions(c.Options))
	if err != nil {
		return fmt.Errorf("encode gate card options: %w", err)
	}
	responders, err := json.Marshal(gateCardStrings(c.AllowedResponders))
	if err != nil {
		return fmt.Errorf("encode gate card responders: %w", err)
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO gate_cards (`+gateCardColumns+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, NULL, NULL, NULL, $14, $15, $16)`,
		c.ID, c.WorkItemID, c.InstanceID, c.StepID, c.Channel, c.QuestionMessageID, c.QuestionSeq, c.Question,
		string(opts), c.AllowOther, c.OtherAction, string(responders), c.Status, c.CreatedAt, c.SubjectID, c.SubjectDigest)
	if err != nil {
		if isUniqueViolation(err) {
			return fmt.Errorf("%w: gate card for message %d", domain.ErrAlreadyExists, c.QuestionMessageID)
		}
		return fmt.Errorf("create gate card: %w", err)
	}
	return nil
}

func gateCardOptions(o []domain.GateCardOption) []domain.GateCardOption {
	if o == nil {
		return []domain.GateCardOption{}
	}
	return o
}

func gateCardStrings(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}

func scanGateCard(row interface{ Scan(...any) error }) (*domain.GateCard, error) {
	var (
		c                domain.GateCard
		opts, responders string
		reply            sql.NullInt64
		by               sql.NullString
		at               sql.NullTime
	)
	if err := row.Scan(&c.ID, &c.WorkItemID, &c.InstanceID, &c.StepID, &c.Channel, &c.QuestionMessageID, &c.QuestionSeq, &c.Question,
		&opts, &c.AllowOther, &c.OtherAction, &responders, &c.Status, &reply, &by, &at, &c.CreatedAt, &c.SubjectID, &c.SubjectDigest); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(opts), &c.Options); err != nil {
		return nil, fmt.Errorf("decode gate card options: %w", err)
	}
	if err := json.Unmarshal([]byte(responders), &c.AllowedResponders); err != nil {
		return nil, fmt.Errorf("decode gate card responders: %w", err)
	}
	if len(c.AllowedResponders) == 0 {
		c.AllowedResponders = nil
	}
	c.ResolvedReplyMessageID, c.ResolvedBy = reply.Int64, by.String
	if at.Valid {
		t := at.Time.UTC()
		c.ResolvedAt = &t
	}
	c.CreatedAt = c.CreatedAt.UTC()
	return &c, nil
}

// GetGateCardByMessageID returns the card of a question message.
func (s *Store) GetGateCardByMessageID(ctx context.Context, questionMessageID int64) (*domain.GateCard, error) {
	c, err := scanGateCard(s.db.QueryRowContext(ctx,
		`SELECT `+gateCardColumns+` FROM gate_cards WHERE question_message_id = $1`, questionMessageID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: gate card for message %d", domain.ErrNotFound, questionMessageID)
	}
	if err != nil {
		return nil, fmt.Errorf("get gate card: %w", err)
	}
	return c, nil
}

// ListGateCardsByWorkItem returns an item's cards, newest first.
func (s *Store) ListGateCardsByWorkItem(ctx context.Context, workItemID string) ([]*domain.GateCard, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+gateCardColumns+` FROM gate_cards WHERE work_item_id = $1 ORDER BY created_at DESC, question_message_id DESC`, workItemID)
	if err != nil {
		return nil, fmt.Errorf("list gate cards: %w", err)
	}
	defer rows.Close()
	var out []*domain.GateCard
	for rows.Next() {
		c, err := scanGateCard(rows)
		if err != nil {
			return nil, fmt.Errorf("scan gate card: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ResolveGateCard marks an open card resolved.
func (s *Store) ResolveGateCard(ctx context.Context, id string, replyMessageID int64, resolvedBy string, at time.Time) error {
	at = domain.NormalizeTimestamp(at)
	res, err := s.db.ExecContext(ctx, `UPDATE gate_cards SET status = $1, resolved_reply_message_id = $2, resolved_by = $3, resolved_at = $4
		WHERE id = $5 AND status = $6`,
		domain.GateCardResolved, replyMessageID, resolvedBy, at, id, domain.GateCardOpen)
	if err != nil {
		return fmt.Errorf("resolve gate card: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("resolve gate card: %w", err)
	}
	if n == 0 {
		var status string
		err := s.db.QueryRowContext(ctx, `SELECT status FROM gate_cards WHERE id = $1`, id).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: gate card %s", domain.ErrNotFound, id)
		}
		if err != nil {
			return fmt.Errorf("resolve gate card: %w", err)
		}
		return fmt.Errorf("%w: gate card %s is %s", domain.ErrInvalidState, id, status)
	}
	return nil
}

// SupersedeOpenGateCards marks the open cards of an item at a step superseded.
func (s *Store) SupersedeOpenGateCards(ctx context.Context, workItemID, stepID string) (int64, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE gate_cards SET status = $1 WHERE work_item_id = $2 AND step_id = $3 AND status = $4`,
		domain.GateCardSuperseded, workItemID, stepID, domain.GateCardOpen)
	if err != nil {
		return 0, fmt.Errorf("supersede gate cards: %w", err)
	}
	return res.RowsAffected()
}

// SupersedeGateCard marks a card superseded if it is open.
func (s *Store) SupersedeGateCard(ctx context.Context, id string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE gate_cards SET status = $1 WHERE id = $2 AND status = $3`,
		domain.GateCardSuperseded, id, domain.GateCardOpen)
	if err != nil {
		return false, fmt.Errorf("supersede gate card: %w", err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
