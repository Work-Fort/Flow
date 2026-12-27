// SPDX-License-Identifier: Apache-2.0
package sqlquery

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Ceremonies implements domain.CeremonyStore for both backends.
type Ceremonies struct {
	DB       *sql.DB
	Postgres bool
	IsUnique func(error) bool
	// InsertAudit stores an audit event in a transaction.
	InsertAudit func(ctx context.Context, tx *sql.Tx, e *domain.AuditEvent) error
}

const (
	ceremonyPending    = int32(flowv1.CeremonyState_CEREMONY_STATE_PENDING)
	ceremonyInProgress = int32(flowv1.CeremonyState_CEREMONY_STATE_IN_PROGRESS)
	ceremonyReady      = int32(flowv1.CeremonyState_CEREMONY_STATE_READY)
)

func (c Ceremonies) q(q string) string {
	if c.Postgres {
		return dollarBind(q)
	}
	return q
}

// lock is the suffix that locks selected rows. SQLite transactions hold the
// write lock from the start.
func (c Ceremonies) lock() string {
	if c.Postgres {
		return " FOR UPDATE"
	}
	return ""
}

func (c Ceremonies) inTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := c.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// facts reads and locks what a decision on b depends on.
func (c Ceremonies) facts(ctx context.Context, tx *sql.Tx, b *flowv1.CeremonyBinding, receiptKey string) (*domain.CeremonyFacts, error) {
	reg, err := c.registry(ctx, tx, c.lock())
	if err != nil {
		return nil, err
	}
	f := &domain.CeremonyFacts{Registry: reg}
	if id := b.GetLinkedWorkItemId(); id != "" {
		if f.Gate, err = c.gate(ctx, tx, id, b.GetLinkedGateStepId()); err != nil {
			return nil, err
		}
	}
	if receiptKey != "" {
		err := tx.QueryRowContext(ctx, c.q(`SELECT id FROM ceremonies WHERE delivery_service_id = ? AND receipt_key = ?`),
			b.GetDeliveryServiceId(), receiptKey).Scan(&f.ReceiptKeyOwner)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("read receipt key: %w", err)
		}
	}
	return f, nil
}

// gate returns the subject saved when the item entered the step, if it is still
// there. Entering a gate changes the item's row, so the lock keeps it there.
func (c Ceremonies) gate(ctx context.Context, tx *sql.Tx, itemID, stepID string) (*domain.GateSubject, error) {
	var at string
	err := tx.QueryRowContext(ctx, c.q(`SELECT current_step_id FROM work_items WHERE id = ?`+c.lock()), itemID).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) || err == nil && at != stepID {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read linked item: %w", err)
	}
	g := &domain.GateSubject{WorkItemID: itemID, StepID: stepID}
	var details, action string
	err = tx.QueryRowContext(ctx, c.q(`SELECT id, kind, ref, digest, details_json, action_json FROM gate_subjects
		WHERE work_item_id = ? AND step_id = ? ORDER BY seq DESC LIMIT 1`), itemID, stepID).
		Scan(&g.ID, &g.Kind, &g.Ref, &g.Digest, &details, &action)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read linked gate: %w", err)
	}
	if err := json.Unmarshal([]byte(details), &g.Details); err != nil {
		return nil, fmt.Errorf("decode linked gate: %w", err)
	}
	if err := json.Unmarshal([]byte(action), &g.Action); err != nil {
		return nil, fmt.Errorf("decode linked gate: %w", err)
	}
	return g, nil
}

func (c Ceremonies) CreateCeremony(ctx context.Context, rec *domain.CeremonyRecord, check func(*domain.CeremonyFacts) error) error {
	r := rec.Request
	b := r.GetBinding()
	return c.inTx(ctx, func(tx *sql.Tx) error {
		f, err := c.facts(ctx, tx, b, "")
		if err != nil {
			return err
		}
		if err := check(f); err != nil {
			return err
		}
		body, err := wire.Marshal(r)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, c.q(`INSERT INTO ceremonies (id, state, request, requester_issuer, requester_subject,
			operator_issuer, operator_subject, delivery_service_id, work_item_id, step_id, gate_revision, expires_at, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
			b.GetRequestId(), int32(r.GetState()), string(body), r.GetRequester().GetIssuer(), r.GetRequester().GetSubject(),
			b.GetOperatorIssuer(), b.GetOperatorSubject(), b.GetDeliveryServiceId(), b.GetLinkedWorkItemId(), b.GetLinkedGateStepId(),
			b.GetLinkedGateRevision(), b.GetExpiresAt().GetSeconds(), r.GetCreatedAt().AsTime().UnixMilli())
		if err != nil {
			return c.mapErr("insert ceremony", err)
		}
		return c.InsertAudit(ctx, tx, rec.Audit)
	})
}

func (c Ceremonies) mapErr(what string, err error) error {
	if c.IsUnique(err) {
		return fmt.Errorf("%s: %w", what, domain.ErrCeremonyExists)
	}
	return fmt.Errorf("%s: %w", what, err)
}

const ceremonyCols = `request, end_code, COALESCE(receipt_key, ''), receipt_body, gate_pending`

func scanCeremony(row interface{ Scan(...any) error }) (*domain.CeremonyRecord, error) {
	rec := &domain.CeremonyRecord{Request: &flowv1.CeremonyRequest{}}
	var body string
	var end int32
	if err := row.Scan(&body, &end, &rec.ReceiptKey, &rec.ReceiptBody, &rec.GatePending); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: ceremony", domain.ErrNotFound)
		}
		return nil, fmt.Errorf("read ceremony: %w", err)
	}
	rec.EndCode = flowv1.CeremonyErrorCode(end)
	if err := wire.Unmarshal([]byte(body), rec.Request); err != nil {
		return nil, fmt.Errorf("decode ceremony: %w", err)
	}
	return rec, nil
}

func (c Ceremonies) UpdateCeremony(ctx context.Context, id, receiptKey string, decide func(*domain.CeremonyRecord, *domain.CeremonyFacts) error) (rec *domain.CeremonyRecord, changed bool, err error) {
	var refused error
	err = c.inTx(ctx, func(tx *sql.Tx) error {
		var err error
		if rec, err = scanCeremony(tx.QueryRowContext(ctx, c.q(`SELECT `+ceremonyCols+` FROM ceremonies WHERE id = ?`+c.lock()), id)); err != nil {
			return err
		}
		before := proto.Clone(rec.Request).(*flowv1.CeremonyRequest)
		f, err := c.facts(ctx, tx, rec.Request.GetBinding(), receiptKey)
		if err != nil {
			return err
		}
		refused = decide(rec, f)
		if proto.Equal(before, rec.Request) {
			return nil
		}
		if !proto.Equal(before.GetBinding(), rec.Request.GetBinding()) || rec.Audit == nil {
			return errors.New("a ceremony's binding never changes, and every change is audited")
		}
		body, err := wire.Marshal(rec.Request)
		if err != nil {
			return err
		}
		var key any
		if rec.ReceiptKey != "" {
			key = rec.ReceiptKey
		}
		res, err := tx.ExecContext(ctx, c.q(`UPDATE ceremonies SET state = ?, end_code = ?, request = ?, receipt_key = ?, receipt_body = ?, gate_pending = ?
			WHERE id = ? AND state = ?`), int32(rec.Request.GetState()), int32(rec.EndCode), string(body), key, rec.ReceiptBody, rec.GatePending,
			id, int32(before.GetState()))
		if err != nil {
			return c.mapErr("update ceremony", err)
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return errors.Join(domain.ErrStaleWrite, err)
		}
		changed = true
		return c.InsertAudit(ctx, tx, rec.Audit)
	})
	if err != nil {
		return nil, false, err
	}
	return rec, changed, refused
}

func (c Ceremonies) GetCeremony(ctx context.Context, id string) (*domain.CeremonyRecord, error) {
	return scanCeremony(c.DB.QueryRowContext(ctx, c.q(`SELECT `+ceremonyCols+` FROM ceremonies WHERE id = ?`), id))
}

func (c Ceremonies) list(ctx context.Context, q string, args ...any) ([]*domain.CeremonyRecord, error) {
	rows, err := c.DB.QueryContext(ctx, c.q(q), args...)
	if err != nil {
		return nil, fmt.Errorf("list ceremonies: %w", err)
	}
	defer rows.Close()
	var out []*domain.CeremonyRecord
	for rows.Next() {
		rec, err := scanCeremony(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (c Ceremonies) ListCeremonies(ctx context.Context, f domain.CeremonyFilter) ([]*domain.CeremonyRecord, error) {
	q := `SELECT ` + ceremonyCols + ` FROM ceremonies WHERE 1 = 1`
	var args []any
	and := func(cond string, vals ...any) {
		q += ` AND ` + cond
		args = append(args, vals...)
	}
	if !f.All {
		// Empty names match nothing.
		and(`((requester_issuer = ? AND requester_subject = ? AND requester_subject <> '')
			OR (operator_issuer = ? AND operator_subject = ? AND operator_issuer <> '')
			OR (delivery_service_id = ? AND delivery_service_id <> ''))`, f.Issuer, f.Subject, f.Issuer, f.Subject, f.Service)
	}
	if f.State != 0 {
		and(`state = ?`, int32(f.State))
	}
	if f.BeforeID != "" {
		and(`(created_at < ? OR (created_at = ? AND id < ?))`, f.BeforeCreated, f.BeforeCreated, f.BeforeID)
	}
	return c.list(ctx, q+` ORDER BY created_at DESC, id DESC LIMIT ?`, append(args, f.Limit)...)
}

func (c Ceremonies) ListDueCeremonies(ctx context.Context, now time.Time) ([]string, error) {
	rows, err := c.DB.QueryContext(ctx, c.q(`SELECT id FROM ceremonies WHERE state IN (?, ?) AND expires_at <= ? ORDER BY expires_at LIMIT 500`),
		ceremonyPending, ceremonyInProgress, now.Unix())
	if err != nil {
		return nil, fmt.Errorf("list due ceremonies: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (c Ceremonies) ListCeremonyGates(ctx context.Context) ([]*domain.CeremonyRecord, error) {
	return c.list(ctx, `SELECT `+ceremonyCols+` FROM ceremonies WHERE state = ? AND gate_pending ORDER BY created_at LIMIT 500`, ceremonyReady)
}

func (c Ceremonies) ClearCeremonyGate(ctx context.Context, id string) error {
	_, err := c.DB.ExecContext(ctx, c.q(`UPDATE ceremonies SET gate_pending = FALSE WHERE id = ?`), id)
	return err
}

func (c Ceremonies) CountCeremoniesFor(ctx context.Context, issuer, subject string, now time.Time) (int, error) {
	var n int
	err := c.DB.QueryRowContext(ctx, c.q(`SELECT COUNT(*) FROM ceremonies WHERE operator_issuer = ? AND operator_subject = ? AND state = ? AND expires_at > ?`),
		issuer, subject, ceremonyPending, now.Unix()).Scan(&n)
	return n, err
}

func (c Ceremonies) CeremonyGateReady(ctx context.Context, workItemID, stepID, gateRevision string) (bool, error) {
	if workItemID == "" || gateRevision == "" {
		return false, nil
	}
	var n int
	err := c.DB.QueryRowContext(ctx, c.q(`SELECT COUNT(*) FROM ceremonies WHERE work_item_id = ? AND step_id = ? AND gate_revision = ? AND state = ?`),
		workItemID, stepID, gateRevision, ceremonyReady).Scan(&n)
	return n > 0, err
}

func (c Ceremonies) registry(ctx context.Context, db queryer, lock string) (*domain.CeremonyRegistry, error) {
	var doc string
	if err := db.QueryRowContext(ctx, `SELECT document FROM ceremony_registry WHERE id = 1`+lock).Scan(&doc); err != nil {
		return nil, fmt.Errorf("read ceremony registry: %w", err)
	}
	reg := &domain.CeremonyRegistry{}
	if err := json.Unmarshal([]byte(doc), reg); err != nil {
		return nil, fmt.Errorf("decode ceremony registry: %w", err)
	}
	return reg, nil
}

func (c Ceremonies) GetCeremonyRegistry(ctx context.Context) (*domain.CeremonyRegistry, error) {
	return c.registry(ctx, c.DB, "")
}

func (c Ceremonies) SetCeremonyRegistry(ctx context.Context, r *domain.CeremonyRegistry, audit *domain.AuditEvent) error {
	if err := r.Validate(); err != nil {
		return err
	}
	doc, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return c.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, c.q(`UPDATE ceremony_registry SET document = ? WHERE id = 1`), string(doc)); err != nil {
			return fmt.Errorf("save ceremony registry: %w", err)
		}
		return c.InsertAudit(ctx, tx, audit)
	})
}
