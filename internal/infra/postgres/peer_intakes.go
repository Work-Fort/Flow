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

const peerIntakeColumns = `seq, id, instance_id, sender_principal, handoff_id, kind, state, source_fort_id, target_fort_id, payload_sha256,
	title, summary, severity, source_ref, revision_offer, public_note, work_item_id, revision_binding, decided_by, decided_by_kind,
	decided_at, received_at, updated_at`

func scanPeerIntake(row interface{ Scan(...any) error }) (*domain.PeerIntake, error) {
	var in domain.PeerIntake
	var offer, item, binding sql.NullString
	var decided, received, updated int64
	p := &in.Submission
	err := row.Scan(&in.Seq, &in.ID, &in.InstanceID, &in.SenderPrincipal, &p.HandoffID, &p.Kind, &in.State, &in.SourceFortID, &in.TargetFortID, &in.PayloadSHA256,
		&p.Title, &p.Summary, &p.Severity, &p.SourceRef, &offer, &in.PublicNote, &item, &binding, &in.DecidedBy, &in.DecidedByKind,
		&decided, &received, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: peer intake", domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("scan peer intake: %w", err)
	}
	if offer.Valid {
		if err := json.Unmarshal([]byte(offer.String), &p.Offer); err != nil {
			return nil, fmt.Errorf("decode the offer of peer intake %s: %w", in.ID, err)
		}
	}
	if binding.Valid {
		if err := json.Unmarshal([]byte(binding.String), &in.Binding); err != nil {
			return nil, fmt.Errorf("decode the binding of peer intake %s: %w", in.ID, err)
		}
	}
	in.WorkItemID = item.String
	if decided != 0 {
		in.DecidedAt = time.UnixMicro(decided).UTC()
	}
	in.ReceivedAt, in.UpdatedAt = time.UnixMicro(received).UTC(), time.UnixMicro(updated).UTC()
	return &in, nil
}

// CreatePeerIntake implements domain.PeerIntakeStore.
func (s *Store) CreatePeerIntake(ctx context.Context, in *domain.PeerIntake) (*domain.PeerIntake, bool, error) {
	p := in.Submission
	var offer any
	if p.Offer != nil {
		raw, err := json.Marshal(p.Offer)
		if err != nil {
			return nil, false, fmt.Errorf("encode the offer: %w", err)
		}
		offer = string(raw)
	}
	res, err := s.db.ExecContext(ctx, q(`INSERT INTO peer_intakes (id, instance_id, sender_principal, handoff_id, kind, state, source_fort_id, target_fort_id, payload_sha256,
			title, summary, severity, source_ref, revision_offer, received_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (sender_principal, instance_id, handoff_id) DO NOTHING`),
		in.ID, in.InstanceID, in.SenderPrincipal, p.HandoffID, int32(p.Kind), int32(domain.PeerIntakePending), in.SourceFortID, in.TargetFortID, in.PayloadSHA256,
		p.Title, p.Summary, p.Severity, p.SourceRef, offer, in.ReceivedAt.UnixMicro(), in.ReceivedAt.UnixMicro())
	if err != nil {
		return nil, false, fmt.Errorf("insert peer intake: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, false, fmt.Errorf("insert peer intake: %w", err)
	}
	stored, err := s.GetPeerIntakeByHandoff(ctx, in.SenderPrincipal, in.InstanceID, p.HandoffID)
	return stored, n == 1, err
}

// GetPeerIntake implements domain.PeerIntakeStore.
func (s *Store) GetPeerIntake(ctx context.Context, instanceID, intakeID string) (*domain.PeerIntake, error) {
	return scanPeerIntake(s.db.QueryRowContext(ctx, q(`SELECT `+peerIntakeColumns+` FROM peer_intakes WHERE id = ? AND instance_id = ?`), intakeID, instanceID))
}

// GetPeerIntakeByHandoff implements domain.PeerIntakeStore.
func (s *Store) GetPeerIntakeByHandoff(ctx context.Context, sender, instanceID, handoffID string) (*domain.PeerIntake, error) {
	return scanPeerIntake(s.db.QueryRowContext(ctx, q(`SELECT `+peerIntakeColumns+` FROM peer_intakes
		WHERE sender_principal = ? AND instance_id = ? AND handoff_id = ?`), sender, instanceID, handoffID))
}

// GetPeerIntakeByWorkItem implements domain.PeerIntakeStore.
func (s *Store) GetPeerIntakeByWorkItem(ctx context.Context, workItemID string) (*domain.PeerIntake, error) {
	return scanPeerIntake(s.db.QueryRowContext(ctx, q(`SELECT `+peerIntakeColumns+` FROM peer_intakes WHERE work_item_id = ?`), workItemID))
}

// ListPeerIntakes implements domain.PeerIntakeStore.
func (s *Store) ListPeerIntakes(ctx context.Context, f domain.PeerIntakeFilter) ([]*domain.PeerIntake, error) {
	query, args := `SELECT `+peerIntakeColumns+` FROM peer_intakes WHERE instance_id = ?`, []any{f.InstanceID}
	if f.State != 0 {
		query, args = query+` AND state = ?`, append(args, int32(f.State))
	}
	if f.BeforeSeq != 0 {
		query, args = query+` AND seq < ?`, append(args, f.BeforeSeq)
	}
	rows, err := s.db.QueryContext(ctx, q(query+` ORDER BY seq DESC LIMIT ?`), append(args, f.Limit)...)
	if err != nil {
		return nil, fmt.Errorf("list peer intakes: %w", err)
	}
	defer rows.Close()
	var out []*domain.PeerIntake
	for rows.Next() {
		in, err := scanPeerIntake(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, in)
	}
	return out, rows.Err()
}

// AcceptPeerIntake implements domain.PeerIntakeStore. The update comes first: it
// makes concurrent decisions wait for each other, and only one finds the intake
// pending.
func (s *Store) AcceptPeerIntake(ctx context.Context, d *domain.PeerIntakeDecision) error {
	if err := prepareWorkItem(d.Item, nil); err != nil {
		return err
	}
	var binding any
	if d.Binding != nil {
		raw, err := json.Marshal(d.Binding)
		if err != nil {
			return fmt.Errorf("encode the binding: %w", err)
		}
		binding = string(raw)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, q(`UPDATE peer_intakes SET state = ?, work_item_id = ?, revision_binding = ?, decided_by = ?, decided_by_kind = ?, decided_at = ?, updated_at = ?
		WHERE id = ? AND instance_id = ? AND state = ?`),
		int32(domain.PeerIntakeAccepted), d.Item.ID, binding, d.By, d.ByKind, d.At.UnixMicro(), d.At.UnixMicro(),
		d.IntakeID, d.Item.InstanceID, int32(domain.PeerIntakePending))
	if err := decidedOnce(res, err); err != nil {
		return err
	}
	if err := insertWorkItem(ctx, tx, d.Item, nil); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

func decidedOnce(res sql.Result, err error) error {
	if err != nil {
		return fmt.Errorf("decide peer intake: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errors.Join(domain.ErrPeerIntakeDecided, err)
	}
	return nil
}

// DeclinePeerIntake implements domain.PeerIntakeStore.
func (s *Store) DeclinePeerIntake(ctx context.Context, d *domain.PeerIntakeDecision) error {
	res, err := s.db.ExecContext(ctx, q(`UPDATE peer_intakes SET state = ?, public_note = ?, decided_by = ?, decided_by_kind = ?, decided_at = ?, updated_at = ?
		WHERE id = ? AND state = ?`),
		int32(domain.PeerIntakeDeclined), d.PublicNote, d.By, d.ByKind, d.At.UnixMicro(), d.At.UnixMicro(), d.IntakeID, int32(domain.PeerIntakePending))
	return decidedOnce(res, err)
}

// SetPeerIntakeProgress implements domain.PeerIntakeStore.
func (s *Store) SetPeerIntakeProgress(ctx context.Context, intakeID string, from, to domain.PeerIntakeState, at time.Time) error {
	_, err := s.db.ExecContext(ctx, q(`UPDATE peer_intakes SET state = ?, updated_at = ? WHERE id = ? AND state = ? AND work_item_id IS NOT NULL`),
		int32(to), at.UnixMicro(), intakeID, int32(from))
	if err != nil {
		return fmt.Errorf("update peer intake: %w", err)
	}
	return nil
}

// ListIntegrationConfigs implements domain.PeerIntakeStore.
func (s *Store) ListIntegrationConfigs(ctx context.Context, adapterType string) ([]domain.IntegrationConfig, error) {
	rows, err := s.db.QueryContext(ctx, q(`SELECT id, instance_id, adapter_type, config FROM integration_configs WHERE LOWER(adapter_type) = LOWER(?) ORDER BY instance_id, id`), adapterType)
	if err != nil {
		return nil, fmt.Errorf("list integration configs: %w", err)
	}
	defer rows.Close()
	var out []domain.IntegrationConfig
	for rows.Next() {
		var c domain.IntegrationConfig
		var raw sql.NullString
		if err := rows.Scan(&c.ID, &c.InstanceID, &c.AdapterType, &raw); err != nil {
			return nil, fmt.Errorf("scan integration config: %w", err)
		}
		c.Config = json.RawMessage(raw.String)
		out = append(out, c)
	}
	return out, rows.Err()
}
