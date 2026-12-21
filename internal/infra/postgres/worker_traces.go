// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

func (s *Store) GetWorkerTracePolicy(ctx context.Context, instanceID string) (*domain.WorkerTracePolicy, error) {
	p := domain.WorkerTracePolicy{InstanceID: instanceID}
	var images string
	err := s.db.QueryRowContext(ctx, `SELECT enabled, repo, work_item_id, images, max_bytes, retention_days,
		incomplete_retention_days, updated_at FROM worker_trace_policies WHERE instance_id = $1`, instanceID,
	).Scan(&p.Enabled, &p.Repo, &p.WorkItemID, &images, &p.MaxBytes, &p.RetentionDays, &p.IncompleteRetentionDays, &p.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: worker trace policy of instance %q", domain.ErrNotFound, instanceID)
	}
	if err != nil {
		return nil, fmt.Errorf("get worker trace policy: %w", err)
	}
	if err := json.Unmarshal([]byte(images), &p.Images); err != nil {
		return nil, fmt.Errorf("get worker trace policy: images: %w", err)
	}
	return &p, nil
}

func (s *Store) PutWorkerTracePolicy(ctx context.Context, p *domain.WorkerTracePolicy) error {
	images, err := json.Marshal(append([]domain.TraceImage{}, p.Images...))
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO worker_trace_policies (instance_id, enabled, repo, work_item_id, images, max_bytes,
			retention_days, incomplete_retention_days, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (instance_id) DO UPDATE SET enabled = excluded.enabled, repo = excluded.repo,
			work_item_id = excluded.work_item_id, images = excluded.images, max_bytes = excluded.max_bytes,
			retention_days = excluded.retention_days, incomplete_retention_days = excluded.incomplete_retention_days,
			updated_at = excluded.updated_at`,
		p.InstanceID, p.Enabled, p.Repo, p.WorkItemID, string(images), p.MaxBytes, p.RetentionDays,
		p.IncompleteRetentionDays, domain.NormalizeTimestamp(time.Now()))
	if err != nil {
		return fmt.Errorf("put worker trace policy: %w", err)
	}
	return nil
}

const traceAttemptColumns = `attempt_id, work_item_id, instance_id, capability_hash, isolation, max_bytes, redactions,
	accepted_seq, bytes, end_event, end_complete, marked_partial, incomplete, retention_days,
	incomplete_retention_days, created_at, closed_at`

func scanTraceAttempt(r rowScanner) (*domain.WorkerTraceAttempt, error) {
	var a domain.WorkerTraceAttempt
	var redactions string
	var iso string
	var closed sql.NullTime
	if err := r.Scan(&a.AttemptID, &a.WorkItemID, &a.InstanceID, &a.CapabilityHash, &iso, &a.MaxBytes, &redactions,
		&a.AcceptedSeq, &a.Bytes, &a.EndEvent, &a.EndComplete, &a.MarkedPartial, &a.Incomplete, &a.RetentionDays,
		&a.IncompleteRetentionDays, &a.CreatedAt, &closed); err != nil {
		return nil, err
	}
	a.Isolation = domain.TraceIsolationStatus(iso)
	if closed.Valid {
		t := closed.Time
		a.ClosedAt = &t
	}
	if err := json.Unmarshal([]byte(redactions), &a.Redactions); err != nil {
		return nil, fmt.Errorf("redactions: %w", err)
	}
	return &a, nil
}

func (s *Store) CreateWorkerTraceAttempt(ctx context.Context, a *domain.WorkerTraceAttempt) error {
	redactions, _ := json.Marshal(map[string]int{})
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("create worker trace attempt: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	now := domain.NormalizeTimestamp(time.Now())
	if err := closeTraceAttempts(ctx, tx, a.WorkItemID, now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO worker_trace_attempts (attempt_id, work_item_id, instance_id, capability_hash, isolation, max_bytes,
			redactions, retention_days, incomplete_retention_days, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		a.AttemptID, a.WorkItemID, a.InstanceID, a.CapabilityHash, string(a.Isolation), a.MaxBytes, string(redactions),
		a.RetentionDays, a.IncompleteRetentionDays, now); err != nil {
		return fmt.Errorf("create worker trace attempt: %w", err)
	}
	return tx.Commit()
}

// closeTraceAttempts closes the open attempts of an item.
func closeTraceAttempts(ctx context.Context, tx *sql.Tx, itemID string, at time.Time) error {
	if _, err := tx.ExecContext(ctx, `UPDATE worker_trace_attempts
		SET closed_at = $1, incomplete = CASE WHEN end_event AND end_complete AND NOT marked_partial THEN incomplete ELSE TRUE END
		WHERE work_item_id = $2 AND closed_at IS NULL`, domain.NormalizeTimestamp(at), itemID); err != nil {
		return fmt.Errorf("close worker trace attempts: %w", err)
	}
	return nil
}

func (s *Store) getAttempt(ctx context.Context, where string, args ...any) (*domain.WorkerTraceAttempt, error) {
	a, err := scanTraceAttempt(s.db.QueryRowContext(ctx, `SELECT `+traceAttemptColumns+` FROM worker_trace_attempts WHERE `+where, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: worker trace attempt", domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get worker trace attempt: %w", err)
	}
	return a, nil
}

func (s *Store) GetWorkerTraceAttempt(ctx context.Context, attemptID string) (*domain.WorkerTraceAttempt, error) {
	return s.getAttempt(ctx, `attempt_id = $1`, attemptID)
}

func (s *Store) LiveWorkerTraceAttempt(ctx context.Context, workItemID string) (*domain.WorkerTraceAttempt, error) {
	return s.getAttempt(ctx, `work_item_id = $1 AND closed_at IS NULL ORDER BY created_at DESC LIMIT 1`, workItemID)
}

func (s *Store) LatestWorkerTraceAttempt(ctx context.Context, workItemID string) (*domain.WorkerTraceAttempt, error) {
	return s.getAttempt(ctx, `work_item_id = $1 ORDER BY created_at DESC LIMIT 1`, workItemID)
}

func (s *Store) SetWorkerTraceCapability(ctx context.Context, attemptID, hash string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE worker_trace_attempts SET capability_hash = $1 WHERE attempt_id = $2 AND closed_at IS NULL`, hash, attemptID)
	if err != nil {
		return fmt.Errorf("set worker trace capability: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: open worker trace attempt", domain.ErrNotFound)
	}
	return nil
}

func (s *Store) AppendWorkerTraceEvents(ctx context.Context, in domain.TraceAppend) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil) // takes the write lock
	if err != nil {
		return 0, fmt.Errorf("append worker trace: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	a, err := scanTraceAttempt(tx.QueryRowContext(ctx, `SELECT `+traceAttemptColumns+` FROM worker_trace_attempts WHERE attempt_id = $1 FOR UPDATE`, in.AttemptID))
	if errors.Is(err, sql.ErrNoRows) {
		return 0, domain.ErrTraceClosed
	}
	if err != nil {
		return 0, fmt.Errorf("append worker trace: %w", err)
	}
	if a.ClosedAt != nil {
		return a.AcceptedSeq, domain.ErrTraceClosed
	}
	accepted, bytesUsed := a.AcceptedSeq, a.Bytes
	var fresh []domain.StoredTraceEvent
	calls := map[string]bool{} // tool calls of this append
	for _, ev := range in.Events {
		if ev.Seq <= a.AcceptedSeq { // a retry: it must be what is stored
			var stored string
			err := tx.QueryRowContext(ctx, `SELECT body FROM worker_trace_events WHERE attempt_id = $1 AND seq = $2`, in.AttemptID, ev.Seq).Scan(&stored)
			if err != nil {
				return a.AcceptedSeq, fmt.Errorf("append worker trace: %w", err)
			}
			if !bytes.Equal([]byte(stored), []byte(ev.JSON)) {
				return a.AcceptedSeq, domain.ErrTraceConflict
			}
			continue
		}
		if a.EndEvent {
			return a.AcceptedSeq, domain.ErrTraceConflict // nothing follows an end event
		}
		want := accepted + 1
		if len(fresh) > 0 {
			want = fresh[len(fresh)-1].Seq + 1
		}
		if ev.Seq != want {
			return a.AcceptedSeq, domain.ErrTraceGap
		}
		switch ev.Kind {
		case "tool_call":
			if ev.CallID == "" || calls[ev.CallID] {
				return a.AcceptedSeq, domain.ErrTraceInvalid
			}
			var seen bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM worker_trace_events WHERE attempt_id = $1 AND call_id = $2 AND kind = 'tool_call')`, in.AttemptID, ev.CallID).Scan(&seen); err != nil {
				return a.AcceptedSeq, fmt.Errorf("append worker trace: %w", err)
			}
			if seen {
				return a.AcceptedSeq, domain.ErrTraceInvalid
			}
			calls[ev.CallID] = true
		case "tool_result":
			if !calls[ev.CallID] {
				var seen bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM worker_trace_events WHERE attempt_id = $1 AND call_id = $2 AND kind = 'tool_call')`, in.AttemptID, ev.CallID).Scan(&seen); err != nil {
					return a.AcceptedSeq, fmt.Errorf("append worker trace: %w", err)
				}
				if !seen {
					return a.AcceptedSeq, domain.ErrTraceInvalid
				}
			}
		}
		fresh = append(fresh, ev)
		bytesUsed += int64(len(ev.JSON))
	}
	if bytesUsed > a.MaxBytes {
		return a.AcceptedSeq, domain.ErrTraceLimit
	}
	if len(fresh) == 0 {
		return a.AcceptedSeq, nil
	}
	for _, ev := range fresh {
		if _, err := tx.ExecContext(ctx, `INSERT INTO worker_trace_events (attempt_id, seq, kind, call_id, body) VALUES ($1, $2, $3, $4, $5)`, in.AttemptID, ev.Seq, ev.Kind, ev.CallID, ev.JSON); err != nil {
			return a.AcceptedSeq, fmt.Errorf("append worker trace: %w", err)
		}
	}
	if a.Redactions == nil {
		a.Redactions = map[string]int{}
	}
	var end, endComplete bool
	for _, ev := range fresh {
		for k, n := range ev.Redactions {
			a.Redactions[k] += n
		}
		end, endComplete = end || ev.End, endComplete || (ev.End && ev.EndComplete)
	}
	redactions, _ := json.Marshal(a.Redactions)
	last := fresh[len(fresh)-1].Seq
	if _, err := tx.ExecContext(ctx, `UPDATE worker_trace_attempts SET accepted_seq = $1, bytes = $2, redactions = $3,
		end_event = end_event OR $4, end_complete = end_complete OR $5 WHERE attempt_id = $6`,
		last, bytesUsed, string(redactions), end, endComplete, in.AttemptID); err != nil {
		return a.AcceptedSeq, fmt.Errorf("append worker trace: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return a.AcceptedSeq, fmt.Errorf("append worker trace: %w", err)
	}
	return last, nil
}

func (s *Store) MarkWorkerTraceIncomplete(ctx context.Context, attemptID string) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE worker_trace_attempts SET marked_partial = TRUE, incomplete = TRUE
		WHERE attempt_id = $1 AND closed_at IS NULL`, attemptID); err != nil {
		return fmt.Errorf("mark worker trace incomplete: %w", err)
	}
	return nil
}

func (s *Store) CloseWorkerTraceAttempts(ctx context.Context, workItemID string, at time.Time) (int, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE worker_trace_attempts
		SET closed_at = $1, incomplete = CASE WHEN end_event AND end_complete AND NOT marked_partial THEN incomplete ELSE TRUE END
		WHERE work_item_id = $2 AND closed_at IS NULL`, domain.NormalizeTimestamp(at), workItemID)
	if err != nil {
		return 0, fmt.Errorf("close worker trace attempts: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

func (s *Store) ListWorkerTraceEvents(ctx context.Context, attemptID string, afterSeq int64, limit int) ([]domain.StoredTraceEvent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT seq, body FROM worker_trace_events WHERE attempt_id = $1 AND seq > $2
		ORDER BY seq LIMIT $3`, attemptID, afterSeq, limit)
	if err != nil {
		return nil, fmt.Errorf("list worker trace events: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []domain.StoredTraceEvent
	for rows.Next() {
		var e domain.StoredTraceEvent
		if err := rows.Scan(&e.Seq, &e.JSON); err != nil {
			return nil, fmt.Errorf("list worker trace events: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) PruneWorkerTraces(ctx context.Context, now time.Time) (int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+traceAttemptColumns+` FROM worker_trace_attempts WHERE closed_at IS NOT NULL`)
	if err != nil {
		return 0, fmt.Errorf("prune worker traces: %w", err)
	}
	var expired []string
	for rows.Next() {
		a, err := scanTraceAttempt(rows)
		if err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("prune worker traces: %w", err)
		}
		if !a.Expiry().After(now) {
			expired = append(expired, a.AttemptID)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, fmt.Errorf("prune worker traces: %w", err)
	}
	_ = rows.Close()
	for _, id := range expired {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM worker_trace_attempts WHERE attempt_id = $1`, id); err != nil {
			return 0, fmt.Errorf("prune worker traces: %w", err)
		}
	}
	return len(expired), nil
}
