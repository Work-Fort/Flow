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

// ClaimRuleRun records a pending run unless one is recorded.
func (s *Store) ClaimRuleRun(ctx context.Context, r *domain.RuleRun) (bool, error) {
	now := domain.NormalizeTimestamp(time.Now())
	depth := max(r.Depth, 1)
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO rule_runs (instance_id, rule_key, event_id, trigger_name, status, attempts, error, depth, item_ids_json, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		ON CONFLICT (instance_id, rule_key, event_id) DO NOTHING`,
		r.InstanceID, r.RuleKey, r.EventID, r.Trigger, domain.RuleRunPending, 0, "", depth, "", now, now)
	if err != nil {
		return false, fmt.Errorf("claim rule run: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("claim rule run: %w", err)
	}
	if n == 1 {
		r.Status, r.Attempts, r.Error, r.Depth, r.ItemIDs, r.CreatedAt, r.UpdatedAt = domain.RuleRunPending, 0, "", depth, nil, now, now
	}
	return n == 1, nil
}

// FinishRuleRun saves the outcome of a run.
func (s *Store) FinishRuleRun(ctx context.Context, r *domain.RuleRun) error {
	now := domain.NormalizeTimestamp(time.Now())
	res, err := s.db.ExecContext(ctx, `UPDATE rule_runs SET status = $1, attempts = $2, error = $3, item_ids_json = $4, updated_at = $5
		WHERE instance_id = $6 AND rule_key = $7 AND event_id = $8`,
		r.Status, r.Attempts, r.Error, encodeStrings(r.ItemIDs), now, r.InstanceID, r.RuleKey, r.EventID)
	if err != nil {
		return fmt.Errorf("finish rule run: %w", err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return fmt.Errorf("%w: rule run %s/%s/%s", domain.ErrNotFound, r.InstanceID, r.RuleKey, r.EventID)
	}
	r.UpdatedAt = now
	return nil
}

const ruleRunColumns = `instance_id, rule_key, event_id, trigger_name, status, attempts, error, depth, item_ids_json, created_at, updated_at`

func scanRuleRun(row interface{ Scan(...any) error }) (*domain.RuleRun, error) {
	var r domain.RuleRun
	var items string
	if err := row.Scan(&r.InstanceID, &r.RuleKey, &r.EventID, &r.Trigger, &r.Status, &r.Attempts, &r.Error, &r.Depth, &items, &r.CreatedAt, &r.UpdatedAt); err != nil {
		return nil, err
	}
	var err error
	if r.ItemIDs, err = decodeStrings(items); err != nil {
		return nil, fmt.Errorf("decode rule run items: %w", err)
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

// ClaimRuleCooldown records that a rule fires for subject unless it fired for
// it less than cooldown ago.
func (s *Store) ClaimRuleCooldown(ctx context.Context, instanceID, ruleKey, subject string, now time.Time, cooldown time.Duration) (bool, error) {
	at := now.UnixMilli()
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO rule_cooldowns (instance_id, rule_key, subject, fired_at_ms) VALUES ($1, $2, $3, $4)
		ON CONFLICT (instance_id, rule_key, subject) DO UPDATE SET fired_at_ms = excluded.fired_at_ms
		WHERE rule_cooldowns.fired_at_ms <= $5`,
		instanceID, ruleKey, subject, at, at-cooldown.Milliseconds())
	if err != nil {
		return false, fmt.Errorf("claim rule cooldown: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("claim rule cooldown: %w", err)
	}
	return n == 1, nil
}
