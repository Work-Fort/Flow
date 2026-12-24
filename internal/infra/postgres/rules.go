// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Work-Fort/Flow/internal/domain"
)

// encodeRules stores rules as JSON; none is "".
func encodeRules(rules []domain.InstanceRule) string {
	if len(rules) == 0 {
		return ""
	}
	data, _ := json.Marshal(rules)
	return string(data)
}

// encodeStrings stores a list as JSON; an empty one is "".
func encodeStrings(list []string) string {
	if len(list) == 0 {
		return ""
	}
	data, _ := json.Marshal(list)
	return string(data)
}

func decodeStrings(raw string) ([]string, error) {
	if raw == "" {
		return nil, nil
	}
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, err
	}
	return out, nil
}

func decodeInstanceRules(i *domain.WorkflowInstance, rulesJSON, acceptsJSON string) error {
	i.Rules, i.AcceptsItemsFrom = nil, nil
	if rulesJSON != "" {
		if err := json.Unmarshal([]byte(rulesJSON), &i.Rules); err != nil {
			return fmt.Errorf("decode rules of instance %s: %w", i.ID, err)
		}
	}
	var err error
	if i.AcceptsItemsFrom, err = decodeStrings(acceptsJSON); err != nil {
		return fmt.Errorf("decode accepts_items_from of instance %s: %w", i.ID, err)
	}
	return nil
}

// ClaimRuleRun records a pending run, and with a cooldown that the rule fires,
// unless the run is recorded or the rule is in its cooldown. The run is
// claimed first, so an event already handled never touches the cooldown.
func (s *Store) ClaimRuleRun(ctx context.Context, r *domain.RuleRun, cd *domain.RuleCooldown) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()
	now := domain.NormalizeTimestamp(time.Now())
	depth := max(r.Depth, 1)
	id := "run_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	state, err := encodeRuleRunState(r.State)
	if err != nil {
		return false, err
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO rule_runs (id, instance_id, rule_key, event_id, trigger_name, status, depth, state_json, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		ON CONFLICT (instance_id, rule_key, event_id) DO NOTHING`,
		id, r.InstanceID, r.RuleKey, r.EventID, r.Trigger, domain.RuleRunPending, depth, state, now, now)
	if err != nil {
		return false, fmt.Errorf("claim rule run: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("claim rule run: %w", err)
	}
	if n == 0 {
		return false, nil
	}
	if cd != nil {
		at := cd.Now.UnixMilli()
		res, err := tx.ExecContext(ctx, q(`
			INSERT INTO rule_cooldowns (instance_id, rule_key, subject, fired_at_ms) VALUES (?, ?, ?, ?)
			ON CONFLICT (instance_id, rule_key, subject) DO UPDATE SET fired_at_ms = excluded.fired_at_ms
			WHERE rule_cooldowns.fired_at_ms <= ?`),
			r.InstanceID, r.RuleKey, cd.Subject, at, at-cd.Period.Milliseconds())
		if err != nil {
			return false, fmt.Errorf("claim rule cooldown: %w", err)
		}
		if n, err = res.RowsAffected(); err != nil {
			return false, fmt.Errorf("claim rule cooldown: %w", err)
		}
		if n == 0 {
			return false, nil // the rollback drops the run
		}
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit: %w", err)
	}
	r.ID, r.Status, r.Attempts, r.Error, r.Warnings, r.Retries, r.Depth, r.ItemIDs, r.CreatedAt, r.UpdatedAt = id, domain.RuleRunPending, 0, "", nil, 0, depth, nil, now, now
	return true, nil
}

// FinishRuleRun saves the outcome of a run.
func (s *Store) FinishRuleRun(ctx context.Context, r *domain.RuleRun) error {
	now := domain.NormalizeTimestamp(time.Now())
	state, err := encodeRuleRunState(r.State)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE rule_runs SET status = $1, attempts = $2, error = $3, warnings_json = $4, item_ids_json = $5, state_json = $6, updated_at = $7
		WHERE instance_id = $8 AND rule_key = $9 AND event_id = $10`,
		r.Status, r.Attempts, r.Error, encodeStrings(r.Warnings), encodeStrings(r.ItemIDs), state, now, r.InstanceID, r.RuleKey, r.EventID)
	if err != nil {
		return fmt.Errorf("finish rule run: %w", err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return fmt.Errorf("%w: rule run %s/%s/%s", domain.ErrNotFound, r.InstanceID, r.RuleKey, r.EventID)
	}
	r.UpdatedAt = now
	return nil
}

// RestartRuleRun makes a finished run pending again, unless it changed.
func (s *Store) RestartRuleRun(ctx context.Context, r *domain.RuleRun) (bool, error) {
	now := domain.NormalizeTimestamp(time.Now())
	res, err := s.db.ExecContext(ctx, `UPDATE rule_runs SET status = $1, attempts = 0, error = '', warnings_json = '', retries = retries + 1, updated_at = $2
		WHERE instance_id = $3 AND id = $4 AND status = $5 AND retries = $6`,
		domain.RuleRunPending, now, r.InstanceID, r.ID, r.Status, r.Retries)
	if err != nil {
		return false, fmt.Errorf("restart rule run: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("restart rule run: %w", err)
	}
	if n == 0 {
		return false, nil
	}
	r.Status, r.Attempts, r.Error, r.Warnings, r.UpdatedAt = domain.RuleRunPending, 0, "", nil, now
	r.Retries++
	return true, nil
}

func encodeRuleRunState(st *domain.RuleRunState) (string, error) {
	if st == nil {
		return "", nil
	}
	data, err := json.Marshal(st)
	if err != nil {
		return "", fmt.Errorf("encode rule run state: %w", err)
	}
	return string(data), nil
}

const ruleRunColumns = `id, instance_id, rule_key, event_id, trigger_name, status, attempts, error, warnings_json, retries, depth, item_ids_json, state_json, created_at, updated_at`

func scanRuleRun(row interface{ Scan(...any) error }) (*domain.RuleRun, error) {
	var r domain.RuleRun
	var warnings, items, state string
	if err := row.Scan(&r.ID, &r.InstanceID, &r.RuleKey, &r.EventID, &r.Trigger, &r.Status, &r.Attempts, &r.Error, &warnings, &r.Retries, &r.Depth, &items, &state, &r.CreatedAt, &r.UpdatedAt); err != nil {
		return nil, err
	}
	var err error
	if r.ItemIDs, err = decodeStrings(items); err != nil {
		return nil, fmt.Errorf("decode rule run items: %w", err)
	}
	if r.Warnings, err = decodeStrings(warnings); err != nil {
		return nil, fmt.Errorf("decode rule run warnings: %w", err)
	}
	if state != "" {
		if err := json.Unmarshal([]byte(state), &r.State); err != nil {
			return nil, fmt.Errorf("decode rule run state: %w", err)
		}
	}
	r.CreatedAt, r.UpdatedAt = r.CreatedAt.UTC(), r.UpdatedAt.UTC()
	return &r, nil
}

// GetRuleRun returns the run of one rule for one event.
func (s *Store) GetRuleRun(ctx context.Context, instanceID, ruleKey, eventID string) (*domain.RuleRun, error) {
	r, err := scanRuleRun(s.db.QueryRowContext(ctx,
		`SELECT `+ruleRunColumns+` FROM rule_runs WHERE instance_id = $1 AND rule_key = $2 AND event_id = $3`,
		instanceID, ruleKey, eventID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: rule run %s/%s/%s", domain.ErrNotFound, instanceID, ruleKey, eventID)
	}
	if err != nil {
		return nil, fmt.Errorf("get rule run: %w", err)
	}
	return r, nil
}

// GetRuleRunByID returns an instance's run by its ID.
func (s *Store) GetRuleRunByID(ctx context.Context, instanceID, id string) (*domain.RuleRun, error) {
	r, err := scanRuleRun(s.db.QueryRowContext(ctx,
		`SELECT `+ruleRunColumns+` FROM rule_runs WHERE instance_id = $1 AND id = $2`, instanceID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: rule run %s", domain.ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("get rule run: %w", err)
	}
	return r, nil
}

// ListRuleRuns returns an instance's most recent runs, newest first.
func (s *Store) ListRuleRuns(ctx context.Context, instanceID string, limit int) ([]*domain.RuleRun, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+ruleRunColumns+` FROM rule_runs WHERE instance_id = $1 ORDER BY created_at DESC, rule_key, event_id LIMIT $2`,
		instanceID, limit)
	if err != nil {
		return nil, fmt.Errorf("list rule runs: %w", err)
	}
	defer rows.Close()
	var out []*domain.RuleRun
	for rows.Next() {
		r, err := scanRuleRun(rows)
		if err != nil {
			return nil, fmt.Errorf("scan rule run: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
