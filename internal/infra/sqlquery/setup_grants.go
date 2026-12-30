// SPDX-License-Identifier: Apache-2.0
package sqlquery

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Execer is a database or a transaction.
type Execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// SetupGrants implements domain.SetupGrantStore for both backends.
type SetupGrants struct {
	DB       *sql.DB
	Postgres bool
	// InsertAudit stores an audit event of the backend in a transaction.
	InsertAudit func(ctx context.Context, tx Execer, e *domain.AuditEvent) error
}

type grantQueryer interface {
	Execer
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func (s SetupGrants) bind(q string) string {
	if s.Postgres {
		return dollarBind(q)
	}
	return q
}

// locked runs fn in a transaction that is alone with the rules and grants, and
// gives it the current revision. The first statement is a write, so that SQLite
// takes its lock at once too.
func (s SetupGrants) locked(ctx context.Context, fn func(tx *sql.Tx, revision int64) error) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin setup grants: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var revision int64
	if err := tx.QueryRowContext(ctx, `UPDATE setup_grant_state SET revision = revision WHERE id = 1 RETURNING revision`).Scan(&revision); err != nil {
		return fmt.Errorf("lock setup grants: %w", err)
	}
	if err := fn(tx, revision); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit setup grants: %w", err)
	}
	return nil
}

const setupGrantRuleQuery = `SELECT service_principal, operation, state, directory_epoch, opt_in_after_seq, cutoff_digest,
		suspension_reason, revision, updated_by_id, updated_by_username, updated_by_kind, updated_by_issuer, updated_at,
		(SELECT COUNT(*) FROM setup_grants g WHERE g.service_principal = r.service_principal AND g.operation = r.operation AND g.state = 1)
	FROM setup_grant_rules r`

func scanSetupGrantRule(scan func(...any) error) (domain.SetupGrantRule, error) {
	var r domain.SetupGrantRule
	var seq int64
	err := scan(&r.Service, &r.Operation, &r.State, &r.Cutoff.Epoch, &seq, &r.Cutoff.Digest,
		&r.Suspension, &r.Revision, &r.UpdatedBy.ID, &r.UpdatedBy.Username, &r.UpdatedBy.Kind, &r.UpdatedBy.Issuer, &r.UpdatedAt, &r.ActiveGrants)
	r.Cutoff.Seq, r.UpdatedAt = uint64(seq), r.UpdatedAt.UTC()
	return r, err
}

func (s SetupGrants) rule(ctx context.Context, q grantQueryer, service, operation string) (*domain.SetupGrantRule, error) {
	r, err := scanSetupGrantRule(q.QueryRowContext(ctx, s.bind(setupGrantRuleQuery+` WHERE service_principal = ? AND operation = ?`), service, operation).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: setup grant rule", domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get setup grant rule: %w", err)
	}
	return &r, nil
}

func (s SetupGrants) Rule(ctx context.Context, service, operation string) (*domain.SetupGrantRule, error) {
	return s.rule(ctx, s.DB, service, operation)
}

// Rules reads the rules and the revision together.
func (s SetupGrants) Rules(ctx context.Context) ([]domain.SetupGrantRule, int64, error) {
	var opts *sql.TxOptions
	if s.Postgres {
		opts = &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}
	}
	tx, err := s.DB.BeginTx(ctx, opts)
	if err != nil {
		return nil, 0, fmt.Errorf("begin read of setup grant rules: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var revision int64
	if err := tx.QueryRowContext(ctx, `SELECT revision FROM setup_grant_state WHERE id = 1`).Scan(&revision); err != nil {
		return nil, 0, fmt.Errorf("get setup grant revision: %w", err)
	}
	rows, err := tx.QueryContext(ctx, setupGrantRuleQuery+` ORDER BY service_principal, operation`)
	if err != nil {
		return nil, 0, fmt.Errorf("list setup grant rules: %w", err)
	}
	defer rows.Close()
	var out []domain.SetupGrantRule
	for rows.Next() {
		r, err := scanSetupGrantRule(rows.Scan)
		if err != nil {
			return nil, 0, fmt.Errorf("scan setup grant rule: %w", err)
		}
		out = append(out, r)
	}
	return out, revision, rows.Err()
}

func (s SetupGrants) replay(ctx context.Context, q grantQueryer, key domain.SetupGrantReplayKey) (hash, response string, err error) {
	err = q.QueryRowContext(ctx, s.bind(`SELECT request_hash, response FROM setup_grant_requests
		WHERE actor_issuer = ? AND actor_subject = ? AND idempotency_key = ?`), key.Issuer, key.Subject, key.Key).Scan(&hash, &response)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", fmt.Errorf("%w: setup grant request", domain.ErrNotFound)
	}
	if err != nil {
		return "", "", fmt.Errorf("get setup grant request: %w", err)
	}
	return hash, response, nil
}

func (s SetupGrants) Replay(ctx context.Context, key domain.SetupGrantReplayKey) (string, string, error) {
	return s.replay(ctx, s.DB, key)
}

func (s SetupGrants) setRevision(ctx context.Context, tx *sql.Tx, revision int64) error {
	if _, err := tx.ExecContext(ctx, s.bind(`UPDATE setup_grant_state SET revision = ? WHERE id = 1`), revision); err != nil {
		return fmt.Errorf("store setup grant revision: %w", err)
	}
	return nil
}

func (s SetupGrants) Change(ctx context.Context, in domain.SetupGrantRuleChange) (response string, event *domain.AuditEvent, err error) {
	at := domain.NormalizeTimestamp(in.At)
	err = s.locked(ctx, func(tx *sql.Tx, revision int64) error {
		hash, first, err := s.replay(ctx, tx, in.Replay)
		switch {
		case err == nil && hash != in.RequestHash:
			return domain.ErrProvisioningKeyUsed
		case err == nil:
			response = first
			return nil
		case !errors.Is(err, domain.ErrNotFound):
			return err
		}
		if in.BaseRevision != nil && *in.BaseRevision != revision {
			return domain.ErrStaleRevision
		}
		next, changed := revision+1, false
		for _, op := range in.Operations {
			cur, err := s.rule(ctx, tx, in.Service, op)
			if err != nil && !errors.Is(err, domain.ErrNotFound) {
				return err
			}
			switch {
			case in.Enable && cur != nil && cur.State == domain.SetupGrantRuleEnabled,
				!in.Enable && (cur == nil || cur.State == domain.SetupGrantRuleDisabled):
				continue // as it is
			case in.Enable:
				if in.Cutoff == nil {
					return fmt.Errorf("%w: enabling a setup grant rule needs a cutoff", domain.ErrInvalidState)
				}
				_, err = tx.ExecContext(ctx, s.bind(`INSERT INTO setup_grant_rules (service_principal, operation, state, directory_epoch, opt_in_after_seq,
						cutoff_digest, suspension_reason, revision, updated_by_id, updated_by_username, updated_by_kind, updated_by_issuer, updated_at)
					VALUES (?, ?, 1, ?, ?, ?, 0, ?, ?, ?, ?, ?, ?)
					ON CONFLICT (service_principal, operation) DO UPDATE SET state = 1, directory_epoch = excluded.directory_epoch,
						opt_in_after_seq = excluded.opt_in_after_seq, cutoff_digest = excluded.cutoff_digest, suspension_reason = 0,
						revision = excluded.revision, updated_by_id = excluded.updated_by_id, updated_by_username = excluded.updated_by_username,
						updated_by_kind = excluded.updated_by_kind, updated_by_issuer = excluded.updated_by_issuer, updated_at = excluded.updated_at`),
					in.Service, op, in.Cutoff.Epoch, int64(in.Cutoff.Seq), in.Cutoff.Digest, next, in.By.ID, in.By.Username, in.By.Kind, in.By.Issuer, at)
			default:
				_, err = tx.ExecContext(ctx, s.bind(`UPDATE setup_grant_rules SET state = 2, suspension_reason = 0, revision = ?,
						updated_by_id = ?, updated_by_username = ?, updated_by_kind = ?, updated_by_issuer = ?, updated_at = ?
					WHERE service_principal = ? AND operation = ?`),
					next, in.By.ID, in.By.Username, in.By.Kind, in.By.Issuer, at, in.Service, op)
			}
			if err != nil {
				return fmt.Errorf("store setup grant rule: %w", err)
			}
			changed = true
		}
		if changed {
			revision = next
			if err := s.setRevision(ctx, tx, revision); err != nil {
				return err
			}
		}
		var rules []domain.SetupGrantRule
		for _, op := range in.Operations {
			r, err := s.rule(ctx, tx, in.Service, op)
			if errors.Is(err, domain.ErrNotFound) {
				continue // never enabled
			}
			if err != nil {
				return err
			}
			rules = append(rules, *r)
		}
		if response, err = in.Respond(rules, revision); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, s.bind(`INSERT INTO setup_grant_requests (actor_issuer, actor_subject, idempotency_key, request_hash, response, created_at)
			VALUES (?, ?, ?, ?, ?, ?)`), in.Replay.Issuer, in.Replay.Subject, in.Replay.Key, in.RequestHash, response, at); err != nil {
			return fmt.Errorf("store setup grant request: %w", err)
		}
		if !changed {
			return nil
		}
		event = in.Audit(revision)
		return s.InsertAudit(ctx, tx, event)
	})
	if err != nil {
		return "", nil, err
	}
	return response, event, nil
}

// enabled returns the rule if it is on with cutoff, else nil.
func (s SetupGrants) enabled(ctx context.Context, tx *sql.Tx, service, operation string, cutoff domain.SetupGrantCutoff) (*domain.SetupGrantRule, error) {
	r, err := s.rule(ctx, tx, service, operation)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, nil
	}
	if err != nil || r.State != domain.SetupGrantRuleEnabled || r.Cutoff != cutoff {
		return nil, err
	}
	return r, nil
}

func (s SetupGrants) Suspend(ctx context.Context, in domain.SetupGrantSuspend) (bool, error) {
	done := false
	err := s.locked(ctx, func(tx *sql.Tx, revision int64) error {
		r, err := s.enabled(ctx, tx, in.Service, in.Operation, in.Cutoff)
		if err != nil || r == nil {
			return err
		}
		revision++
		if _, err := tx.ExecContext(ctx, s.bind(`UPDATE setup_grant_rules SET state = 3, suspension_reason = ?, revision = ?,
				updated_by_id = '', updated_by_username = '', updated_by_kind = '', updated_by_issuer = '', updated_at = ?
			WHERE service_principal = ? AND operation = ?`), int32(in.Reason), revision, domain.NormalizeTimestamp(in.At), in.Service, in.Operation); err != nil {
			return fmt.Errorf("suspend setup grant rule: %w", err)
		}
		if err := s.setRevision(ctx, tx, revision); err != nil {
			return err
		}
		done = true
		return s.InsertAudit(ctx, tx, in.Audit)
	})
	return done && err == nil, err
}

func (s SetupGrants) HasPath(ctx context.Context, service, operation string) (bool, error) {
	var ok bool
	err := s.DB.QueryRowContext(ctx, s.bind(`SELECT EXISTS (SELECT 1 FROM setup_grant_rules WHERE service_principal = ? AND operation = ? AND state = 1)
		OR EXISTS (SELECT 1 FROM setup_grants WHERE service_principal = ? AND operation = ? AND state = 1)`), service, operation, service, operation).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("find setup grants: %w", err)
	}
	return ok, nil
}

func (s SetupGrants) state(ctx context.Context, q grantQueryer, k domain.SetupGrantKey) (domain.SetupGrantState, error) {
	var state domain.SetupGrantState
	err := q.QueryRowContext(ctx, s.bind(`SELECT state FROM setup_grants WHERE service_principal = ? AND operation = ? AND team_id = ?`), k.Service, k.Operation, k.TeamID).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.SetupGrantNone, nil
	}
	if err != nil {
		return domain.SetupGrantNone, fmt.Errorf("get setup grant: %w", err)
	}
	return state, nil
}

func (s SetupGrants) State(ctx context.Context, k domain.SetupGrantKey) (domain.SetupGrantState, error) {
	return s.state(ctx, s.DB, k)
}

func (s SetupGrants) Issue(ctx context.Context, in domain.SetupGrantIssue) (state domain.SetupGrantState, issued bool, err error) {
	err = s.locked(ctx, func(tx *sql.Tx, _ int64) error {
		// The first check, so that a grant that was revoked is never overwritten.
		if state, err = s.state(ctx, tx, in.SetupGrantKey); err != nil || state != domain.SetupGrantNone {
			return err
		}
		r, err := s.enabled(ctx, tx, in.Service, in.Operation, in.Cutoff)
		if err != nil || r == nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, s.bind(`INSERT INTO setup_grants (service_principal, operation, team_id, state, rule_revision, issued_at)
			VALUES (?, ?, ?, 1, ?, ?)`), in.Service, in.Operation, in.TeamID, r.Revision, domain.NormalizeTimestamp(in.At)); err != nil {
			return fmt.Errorf("store setup grant: %w", err)
		}
		state, issued = domain.SetupGrantActive, true
		return s.InsertAudit(ctx, tx, in.Audit)
	})
	if err != nil {
		return domain.SetupGrantNone, false, err
	}
	return state, issued, nil
}

func (s SetupGrants) List(ctx context.Context, f domain.SetupGrantFilter) ([]domain.SetupGrant, error) {
	q := `SELECT service_principal, operation, team_id, state, rule_revision, issued_at, revoked_at,
			revoked_by_id, revoked_by_username, revoked_by_kind, revoked_by_issuer FROM setup_grants WHERE 1 = 1`
	var args []any
	for _, c := range []struct{ column, value string }{{"service_principal", f.Service}, {"operation", f.Operation}, {"team_id", f.TeamID}} {
		if c.value != "" {
			q += ` AND ` + c.column + ` = ?`
			args = append(args, c.value)
		}
	}
	if !f.IncludeRevoked {
		q += ` AND state = 1`
	}
	if f.After != nil {
		q += ` AND (service_principal, operation, team_id) > (?, ?, ?)`
		args = append(args, f.After.Service, f.After.Operation, f.After.TeamID)
	}
	rows, err := s.DB.QueryContext(ctx, s.bind(q+` ORDER BY service_principal, operation, team_id LIMIT ?`), append(args, f.Limit)...)
	if err != nil {
		return nil, fmt.Errorf("list setup grants: %w", err)
	}
	defer rows.Close()
	var out []domain.SetupGrant
	for rows.Next() {
		var g domain.SetupGrant
		var revoked sql.NullTime
		if err := rows.Scan(&g.Service, &g.Operation, &g.TeamID, &g.State, &g.RuleRevision, &g.IssuedAt, &revoked,
			&g.RevokedBy.ID, &g.RevokedBy.Username, &g.RevokedBy.Kind, &g.RevokedBy.Issuer); err != nil {
			return nil, fmt.Errorf("scan setup grant: %w", err)
		}
		g.IssuedAt = g.IssuedAt.UTC()
		if revoked.Valid {
			g.RevokedAt = revoked.Time.UTC()
		} else {
			g.RevokedAt = time.Time{}
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s SetupGrants) Revoke(ctx context.Context, in domain.SetupGrantRevocation) (revoked []domain.SetupGrantKey, event *domain.AuditEvent, err error) {
	if len(in.Operations) == 0 || in.AllTeams == (len(in.TeamIDs) > 0) {
		return nil, nil, fmt.Errorf("%w: a revocation names its operations, and either teams or all teams", domain.ErrValidation)
	}
	at := domain.NormalizeTimestamp(in.At)
	err = s.locked(ctx, func(tx *sql.Tx, _ int64) error {
		args := []any{in.Service}
		for _, op := range in.Operations {
			args = append(args, op)
		}
		rows, err := tx.QueryContext(ctx, s.bind(`SELECT operation, team_id FROM setup_grants WHERE state = 1 AND service_principal = ?
			AND operation IN (?`+strings.Repeat(`, ?`, len(in.Operations)-1)+`) ORDER BY operation, team_id`), args...)
		if err != nil {
			return fmt.Errorf("find setup grants to revoke: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			k := domain.SetupGrantKey{Service: in.Service}
			if err := rows.Scan(&k.Operation, &k.TeamID); err != nil {
				return fmt.Errorf("scan setup grant: %w", err)
			}
			if in.AllTeams || slices.Contains(in.TeamIDs, k.TeamID) {
				revoked = append(revoked, k)
			}
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return fmt.Errorf("find setup grants to revoke: %w", err)
		}
		if len(revoked) == 0 {
			return nil
		}
		for _, k := range revoked {
			if _, err := tx.ExecContext(ctx, s.bind(`UPDATE setup_grants SET state = 2, revoked_at = ?, revoked_by_id = ?, revoked_by_username = ?,
					revoked_by_kind = ?, revoked_by_issuer = ? WHERE state = 1 AND service_principal = ? AND operation = ? AND team_id = ?`),
				at, in.By.ID, in.By.Username, in.By.Kind, in.By.Issuer, k.Service, k.Operation, k.TeamID); err != nil {
				return fmt.Errorf("revoke setup grant: %w", err)
			}
		}
		event = in.Audit(revoked)
		return s.InsertAudit(ctx, tx, event)
	})
	if err != nil {
		return nil, nil, err
	}
	return revoked, event, nil
}
