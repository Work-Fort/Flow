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

func (s *Store) CreateInstance(ctx context.Context, i *domain.WorkflowInstance) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()
	if err := insertInstance(ctx, tx, i); err != nil {
		return err
	}
	return tx.Commit()
}

func insertInstance(ctx context.Context, tx *sql.Tx, i *domain.WorkflowInstance) error {
	if err := domain.ValidateMaxWIP(i.MaxWIP); err != nil {
		return err
	}
	now := time.Now().UTC()
	if i.CreatedAt.IsZero() {
		i.CreatedAt = now
	}
	if i.UpdatedAt.IsZero() {
		i.UpdatedAt = now
	}
	if i.Status == "" {
		i.Status = domain.InstanceStatusActive
	}

	var err error

	if i.Key, err = pickKey(ctx, tx, "workflow_instances", i.Key, i.Name, "instance", i.ID); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx,
		`INSERT INTO workflow_instances (id, template_id, template_version, team_id, project_id, name, status, ui_config, created_at, updated_at, key, rules_json, accepts_items_from_json, lead, max_wip, protected)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)`,
		i.ID, i.TemplateID, i.TemplateVersion, i.TeamID,
		sql.NullString{String: i.ProjectID, Valid: i.ProjectID != ""},
		i.Name, string(i.Status), nullableJSON(i.UIConfig), i.CreatedAt.UTC(), i.UpdatedAt.UTC(), i.Key, encodeRules(i.Rules), encodeStrings(i.AcceptsItemsFrom), i.Lead, i.MaxWIP, i.Protected)
	if err != nil {
		if isUniqueViolation(err) {
			return fmt.Errorf("%w: instance %q (key %q)", domain.ErrAlreadyExists, i.ID, i.Key)
		}
		return fmt.Errorf("insert instance: %w", err)
	}

	for _, ic := range i.IntegrationConfigs {
		cfg := ic.Config
		if cfg == nil {
			cfg = json.RawMessage("{}")
		}
		_, err = tx.ExecContext(ctx,
			`INSERT INTO integration_configs (id, instance_id, adapter_type, config) VALUES ($1, $2, $3, $4)`,
			ic.ID, ic.InstanceID, ic.AdapterType, string(cfg))
		if err != nil {
			return fmt.Errorf("insert integration_config: %w", err)
		}
	}

	return nil
}

func (s *Store) GetInstance(ctx context.Context, id string) (*domain.WorkflowInstance, error) {
	var i domain.WorkflowInstance
	var projectID, uiCfg sql.NullString
	var rulesJSON, acceptsJSON string
	err := s.db.QueryRowContext(ctx,
		`SELECT id, template_id, template_version, team_id, project_id, name, status, ui_config, created_at, updated_at, key, rules_json, accepts_items_from_json, lead, max_wip, protected
		FROM workflow_instances WHERE id = $1`, id,
	).Scan(&i.ID, &i.TemplateID, &i.TemplateVersion, &i.TeamID, &projectID, &i.Name, &i.Status, &uiCfg, &i.CreatedAt, &i.UpdatedAt, &i.Key, &rulesJSON, &acceptsJSON, &i.Lead, &i.MaxWIP, &i.Protected)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: instance %q", domain.ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("get instance: %w", err)
	}
	i.ProjectID = projectID.String
	i.UIConfig = rawJSON(uiCfg)
	if err := decodeInstanceRules(&i, rulesJSON, acceptsJSON); err != nil {
		return nil, err
	}

	cfgs, err := s.listIntegrationConfigs(ctx, i.ID)
	if err != nil {
		return nil, err
	}
	i.IntegrationConfigs = cfgs
	return &i, nil
}

func (s *Store) listIntegrationConfigs(ctx context.Context, instanceID string) ([]domain.IntegrationConfig, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, instance_id, adapter_type, config FROM integration_configs WHERE instance_id = $1 ORDER BY id`,
		instanceID)
	if err != nil {
		return nil, fmt.Errorf("list integration_configs: %w", err)
	}
	defer rows.Close()
	var cfgs []domain.IntegrationConfig
	for rows.Next() {
		var ic domain.IntegrationConfig
		var raw string
		if err := rows.Scan(&ic.ID, &ic.InstanceID, &ic.AdapterType, &raw); err != nil {
			return nil, fmt.Errorf("scan integration_config: %w", err)
		}
		ic.Config = json.RawMessage(raw)
		cfgs = append(cfgs, ic)
	}
	return cfgs, rows.Err()
}

// GetInstanceByKey returns the instance whose key is key.
func (s *Store) GetInstanceByKey(ctx context.Context, key string) (*domain.WorkflowInstance, error) {
	id, err := getIDByKey(ctx, s.db, "workflow_instances", "instance", key)
	if err != nil {
		return nil, err
	}
	return s.GetInstance(ctx, id)
}

func (s *Store) ListInstances(ctx context.Context, teamID string) ([]*domain.WorkflowInstance, error) {
	var rows *sql.Rows
	var err error
	if teamID == "" {
		rows, err = s.db.QueryContext(ctx,
			`SELECT id, template_id, template_version, team_id, project_id, name, status, ui_config, created_at, updated_at, key, rules_json, accepts_items_from_json, lead, max_wip, protected
			FROM workflow_instances ORDER BY created_at DESC`)
	} else {
		rows, err = s.db.QueryContext(ctx,
			`SELECT id, template_id, template_version, team_id, project_id, name, status, ui_config, created_at, updated_at, key, rules_json, accepts_items_from_json, lead, max_wip, protected
			FROM workflow_instances WHERE team_id = $1 ORDER BY created_at DESC`, teamID)
	}
	if err != nil {
		return nil, fmt.Errorf("list instances: %w", err)
	}
	defer rows.Close()

	var instances []*domain.WorkflowInstance
	for rows.Next() {
		i, err := s.scanInstance(rows)
		if err != nil {
			return nil, err
		}
		instances = append(instances, i)
	}
	return instances, rows.Err()
}

func (s *Store) ListInstancesByProject(ctx context.Context, projectID string) ([]*domain.WorkflowInstance, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, template_id, template_version, team_id, project_id, name, status, ui_config, created_at, updated_at, key, rules_json, accepts_items_from_json, lead, max_wip, protected
		FROM workflow_instances WHERE project_id = $1 ORDER BY created_at DESC`, projectID)
	if err != nil {
		return nil, fmt.Errorf("list instances by project: %w", err)
	}
	defer rows.Close()
	var out []*domain.WorkflowInstance
	for rows.Next() {
		i, err := s.scanInstance(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

type instanceRowScanner interface{ Scan(...any) error }

func (s *Store) scanInstance(r instanceRowScanner) (*domain.WorkflowInstance, error) {
	var i domain.WorkflowInstance
	var projectID, uiCfg sql.NullString
	var rulesJSON, acceptsJSON string
	if err := r.Scan(&i.ID, &i.TemplateID, &i.TemplateVersion, &i.TeamID, &projectID,
		&i.Name, &i.Status, &uiCfg, &i.CreatedAt, &i.UpdatedAt, &i.Key, &rulesJSON, &acceptsJSON, &i.Lead, &i.MaxWIP, &i.Protected); err != nil {
		return nil, fmt.Errorf("scan instance: %w", err)
	}
	i.ProjectID = projectID.String
	i.UIConfig = rawJSON(uiCfg)
	if err := decodeInstanceRules(&i, rulesJSON, acceptsJSON); err != nil {
		return nil, err
	}
	return &i, nil
}

func (s *Store) UpdateInstance(ctx context.Context, i *domain.WorkflowInstance) error {
	if err := domain.ValidateMaxWIP(i.MaxWIP); err != nil {
		return err
	}
	if i.Key != "" {
		if err := domain.ValidateKey(i.Key); err != nil {
			return err
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()
	if i.Key != "" {
		// Explicit keys take the same lock as derived ones (see lockKeys).
		if err := lockKeys(ctx, tx, "workflow_instances"); err != nil {
			return err
		}
	}

	res, err := tx.ExecContext(ctx,
		`UPDATE workflow_instances SET name = $1, status = $2, ui_config = $3, updated_at = NOW(), key = COALESCE(NULLIF($5, ''), key), lead = $6, max_wip = $7 WHERE id = $4`,
		i.Name, string(i.Status), nullableJSON(i.UIConfig), i.ID, i.Key, i.Lead, i.MaxWIP)
	if err != nil {
		if isUniqueViolation(err) {
			return fmt.Errorf("%w: instance key %q", domain.ErrAlreadyExists, i.Key)
		}
		return fmt.Errorf("update instance: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("%w: instance %q", domain.ErrNotFound, i.ID)
	}
	if i.SetProtected != nil {
		if _, err := tx.ExecContext(ctx, `UPDATE workflow_instances SET protected = $1 WHERE id = $2`, *i.SetProtected, i.ID); err != nil {
			return fmt.Errorf("update instance protected: %w", err)
		}
	}
	if i.Move != nil {
		if err := moveInstance(ctx, tx, i.ID, i.Move); err != nil {
			return err
		}
	}
	if i.Rules != nil {
		if _, err := tx.ExecContext(ctx, `UPDATE workflow_instances SET rules_json = $1 WHERE id = $2`, encodeRules(i.Rules), i.ID); err != nil {
			return fmt.Errorf("update instance rules: %w", err)
		}
	}
	if i.AcceptsItemsFrom != nil {
		if _, err := tx.ExecContext(ctx, `UPDATE workflow_instances SET accepts_items_from_json = $1 WHERE id = $2`, encodeStrings(i.AcceptsItemsFrom), i.ID); err != nil {
			return fmt.Errorf("update instance accepts_items_from: %w", err)
		}
	}

	if i.IntegrationConfigs != nil {
		if _, err := tx.ExecContext(ctx, `DELETE FROM integration_configs WHERE instance_id = $1`, i.ID); err != nil {
			return fmt.Errorf("delete integration_configs: %w", err)
		}
		for _, ic := range i.IntegrationConfigs {
			cfg := ic.Config
			if cfg == nil {
				cfg = json.RawMessage("{}")
			}
			instID := ic.InstanceID
			if instID == "" {
				instID = i.ID
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO integration_configs (id, instance_id, adapter_type, config) VALUES ($1, $2, $3, $4)`,
				ic.ID, instID, ic.AdapterType, string(cfg)); err != nil {
				return fmt.Errorf("insert integration_config: %w", err)
			}
		}
	}

	return tx.Commit()
}
