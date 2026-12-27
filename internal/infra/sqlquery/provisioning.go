// SPDX-License-Identifier: Apache-2.0
package sqlquery

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// ProvisioningRuns implements domain.ProvisioningStore for both backends.
type ProvisioningRuns struct {
	DB *sql.DB
	// Postgres selects numbered placeholders.
	Postgres bool
	// IsUnique reports whether an error is a unique violation.
	IsUnique func(error) bool
}

func (p ProvisioningRuns) q(query string) string {
	if !p.Postgres {
		return query
	}
	var b strings.Builder
	n := 0
	for _, r := range query {
		if r == '?' {
			n++
			b.WriteString("$" + strconv.Itoa(n))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (p ProvisioningRuns) CreateProvisioningPlan(ctx context.Context, pl *domain.ProvisioningPlan) error {
	_, err := p.DB.ExecContext(ctx, p.q(`INSERT INTO provisioning_plans
		(id, actor_issuer, actor_subject, team_id, choices_hash, audience_hash, expires_at, plan) VALUES (?,?,?,?,?,?,?,?)`),
		pl.ID, pl.ActorIssuer, pl.ActorSubject, pl.TeamID, pl.ChoicesHash, pl.AudienceHash, pl.ExpiresAt.UnixMilli(), pl.Plan)
	if err != nil {
		return fmt.Errorf("insert provisioning plan: %w", err)
	}
	return nil
}

func (p ProvisioningRuns) GetProvisioningPlan(ctx context.Context, id string) (*domain.ProvisioningPlan, error) {
	pl := domain.ProvisioningPlan{ID: id}
	var expires int64
	err := p.DB.QueryRowContext(ctx, p.q(`SELECT actor_issuer, actor_subject, team_id, choices_hash, audience_hash, expires_at, run_id, plan
		FROM provisioning_plans WHERE id = ?`), id).
		Scan(&pl.ActorIssuer, &pl.ActorSubject, &pl.TeamID, &pl.ChoicesHash, &pl.AudienceHash, &expires, &pl.RunID, &pl.Plan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: provisioning plan", domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("read provisioning plan: %w", err)
	}
	pl.ExpiresAt = time.UnixMilli(expires).UTC()
	return &pl, nil
}

func (p ProvisioningRuns) StartProvisioningRun(ctx context.Context, r *domain.ProvisioningRun) error {
	tx, err := p.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()
	// The update comes first: it makes a concurrent start wait for this one.
	res, err := tx.ExecContext(ctx, p.q(`UPDATE provisioning_plans SET run_id = ? WHERE id = ? AND run_id = ''`), r.ID, r.PlanID)
	if err != nil {
		return fmt.Errorf("use provisioning plan: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return fmt.Errorf("%w: a run of this plan", domain.ErrAlreadyExists)
	}
	r.Version = 1
	_, err = tx.ExecContext(ctx, p.q(`INSERT INTO provisioning_runs
		(id, plan_id, client_request_id, actor_issuer, actor_subject, team_id, created_at, final, version, record) VALUES (?,?,?,?,?,?,?,?,?,?)`),
		r.ID, r.PlanID, r.ClientRequestID, r.ActorIssuer, r.ActorSubject, r.TeamID, r.CreatedAt.UnixMilli(), r.Final, r.Version, r.Record)
	if err != nil {
		if p.IsUnique(err) {
			return fmt.Errorf("%w: a run with this client request ID", domain.ErrAlreadyExists)
		}
		return fmt.Errorf("insert provisioning run: %w", err)
	}
	return tx.Commit()
}

const provisioningRunCols = `id, plan_id, client_request_id, actor_issuer, actor_subject, team_id, created_at, final, version, record`

func scanProvisioningRun(row interface{ Scan(...any) error }) (*domain.ProvisioningRun, error) {
	var r domain.ProvisioningRun
	var created int64
	err := row.Scan(&r.ID, &r.PlanID, &r.ClientRequestID, &r.ActorIssuer, &r.ActorSubject, &r.TeamID, &created, &r.Final, &r.Version, &r.Record)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: provisioning run", domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("read provisioning run: %w", err)
	}
	r.CreatedAt = time.UnixMilli(created).UTC()
	return &r, nil
}

func (p ProvisioningRuns) GetProvisioningRun(ctx context.Context, id string) (*domain.ProvisioningRun, error) {
	return scanProvisioningRun(p.DB.QueryRowContext(ctx, p.q(`SELECT `+provisioningRunCols+` FROM provisioning_runs WHERE id = ?`), id))
}

func (p ProvisioningRuns) FindProvisioningRun(ctx context.Context, issuer, subject, clientRequestID string) (*domain.ProvisioningRun, error) {
	return scanProvisioningRun(p.DB.QueryRowContext(ctx, p.q(`SELECT `+provisioningRunCols+` FROM provisioning_runs
		WHERE actor_issuer = ? AND actor_subject = ? AND client_request_id = ?`), issuer, subject, clientRequestID))
}

func (p ProvisioningRuns) ListProvisioningRuns(ctx context.Context, q domain.ProvisioningRunQuery) ([]*domain.ProvisioningRun, error) {
	query := `SELECT ` + provisioningRunCols + ` FROM provisioning_runs WHERE actor_issuer = ? AND actor_subject = ?`
	args := []any{q.ActorIssuer, q.ActorSubject}
	if q.OpenOnly {
		query += ` AND final = ?`
		args = append(args, false)
	}
	if q.BeforeID != "" {
		at := q.Before.UnixMilli()
		query += ` AND (created_at < ? OR created_at = ? AND id < ?)`
		args = append(args, at, at, q.BeforeID)
	}
	rows, err := p.DB.QueryContext(ctx, p.q(query+` ORDER BY created_at DESC, id DESC LIMIT ?`), append(args, q.Limit)...)
	if err != nil {
		return nil, fmt.Errorf("list provisioning runs: %w", err)
	}
	defer rows.Close()
	var out []*domain.ProvisioningRun
	for rows.Next() {
		r, err := scanProvisioningRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (p ProvisioningRuns) ListOpenProvisioningRuns(ctx context.Context) ([]string, error) {
	rows, err := p.DB.QueryContext(ctx, p.q(`SELECT id FROM provisioning_runs WHERE final = ? ORDER BY created_at, id`), false)
	if err != nil {
		return nil, fmt.Errorf("list open provisioning runs: %w", err)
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

func (p ProvisioningRuns) UpdateProvisioningRun(ctx context.Context, r *domain.ProvisioningRun) error {
	res, err := p.DB.ExecContext(ctx, p.q(`UPDATE provisioning_runs SET record = ?, final = ?, version = version + 1 WHERE id = ? AND version = ?`),
		r.Record, r.Final, r.ID, r.Version)
	if err != nil {
		return fmt.Errorf("update provisioning run: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return fmt.Errorf("%w: provisioning run %s", domain.ErrProvisioningRunChanged, r.ID)
	}
	r.Version++
	return nil
}
