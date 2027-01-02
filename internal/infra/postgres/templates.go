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

func (s *Store) CreateTemplate(ctx context.Context, t *domain.WorkflowTemplate) error {
	return s.createTemplate(ctx, t, nil)
}

// createTemplate stores t and then runs also, if it isn't nil, in one transaction.
func (s *Store) createTemplate(ctx context.Context, t *domain.WorkflowTemplate, also func(*sql.Tx) error) error {
	// Validate that all RejectionStepIDs in gate steps refer to steps in this template.
	stepIDs := make(map[string]struct{}, len(t.Steps))
	for i := range t.Steps {
		stepIDs[t.Steps[i].ID] = struct{}{}
	}
	for i := range t.Steps {
		step := &t.Steps[i]
		if step.Approval != nil && step.Approval.RejectionStepID != "" {
			if _, ok := stepIDs[step.Approval.RejectionStepID]; !ok {
				return fmt.Errorf("%w: rejection_step_id %q on step %q is not a step in this template",
					domain.ErrNotFound, step.Approval.RejectionStepID, step.Key)
			}
		}
	}

	now := time.Now().UTC()
	if t.CreatedAt.IsZero() {
		t.CreatedAt = now
	}
	if t.UpdatedAt.IsZero() {
		t.UpdatedAt = now
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	if t.Key, err = pickKey(ctx, tx, "workflow_templates", t.Key, t.Name, "template", t.ID); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx,
		"INSERT INTO workflow_templates (id, name, description, version, ui_config, created_at, updated_at, key, protected) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)",
		t.ID, t.Name, t.Description, t.Version, nullableJSON(t.UIConfig), t.CreatedAt.UTC(), t.UpdatedAt.UTC(), t.Key, t.Protected)
	if err != nil {
		if isUniqueViolation(err) {
			return fmt.Errorf("%w: template %q (key %q)", domain.ErrAlreadyExists, t.Name, t.Key)
		}
		return fmt.Errorf("insert template: %w", err)
	}

	for _, step := range t.Steps {
		var approvalMode sql.NullString
		var approvalRequired sql.NullInt64
		var approvalApproverRoleID sql.NullString
		var approvalRejectionStepID sql.NullString
		var approvalNoSelfApproval bool

		if step.Approval != nil {
			approvalMode = sql.NullString{String: string(step.Approval.Mode), Valid: true}
			approvalRequired = sql.NullInt64{Int64: int64(step.Approval.RequiredApprovers), Valid: true}
			approvalApproverRoleID = sql.NullString{String: step.Approval.ApproverRoleID, Valid: true}
			if step.Approval.RejectionStepID != "" {
				approvalRejectionStepID = sql.NullString{String: step.Approval.RejectionStepID, Valid: true}
			}
			approvalNoSelfApproval = step.Approval.NoSelfApproval
		}

		_, err = tx.ExecContext(ctx,
			`INSERT INTO steps (id, template_id, key, name, type, position,
			approval_mode, approval_required, approval_approver_role_id, approval_rejection_step_id, approval_no_self_approval, timed_wake_json, approval_subject_json, approval_require_signature, approval_allow_non_approver_close, approval_human_only, approval_allowed_approvers_json)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)`,
			step.ID, step.TemplateID, step.Key, step.Name, string(step.Type), step.Position,
			approvalMode, approvalRequired, approvalApproverRoleID, approvalRejectionStepID, approvalNoSelfApproval, timedWakeText(step.TimedWake), gateSubjectConfigText(step.Approval),
			step.Approval != nil && step.Approval.RequireSignature, step.Approval != nil && step.Approval.AllowNonApproverClose,
			step.Approval != nil && step.Approval.HumanOnly, allowedApproversText(step.Approval))
		if err != nil {
			return fmt.Errorf("insert step %q: %w", step.Key, err)
		}
	}

	for _, tr := range t.Transitions {
		_, err = tx.ExecContext(ctx,
			`INSERT INTO transitions (id, template_id, key, name, from_step_id, to_step_id, guard, required_role_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			tr.ID, tr.TemplateID, tr.Key, tr.Name, tr.FromStepID, tr.ToStepID, tr.Guard, tr.RequiredRoleID)
		if err != nil {
			return fmt.Errorf("insert transition %q: %w", tr.Key, err)
		}
	}

	for _, rm := range t.RoleMappings {
		actionsJSON, _ := json.Marshal(rm.AllowedActions)
		_, err = tx.ExecContext(ctx,
			`INSERT INTO role_mappings (id, template_id, step_id, role_id, allowed_actions)
			VALUES ($1, $2, $3, $4, $5)`,
			rm.ID, rm.TemplateID, rm.StepID, rm.RoleID, string(actionsJSON))
		if err != nil {
			return fmt.Errorf("insert role_mapping: %w", err)
		}
	}

	for _, h := range t.IntegrationHooks {
		cfg := h.Config
		if cfg == nil {
			cfg = json.RawMessage("{}")
		}
		_, err = tx.ExecContext(ctx,
			`INSERT INTO integration_hooks (id, template_id, transition_id, event, adapter_type, action, config)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			h.ID, h.TemplateID, h.TransitionID, h.Event, h.AdapterType, h.Action, string(cfg))
		if err != nil {
			return fmt.Errorf("insert integration_hook: %w", err)
		}
	}

	if also != nil {
		if err := also(tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) GetTemplate(ctx context.Context, id string) (*domain.WorkflowTemplate, error) {
	var t domain.WorkflowTemplate
	var uiCfg sql.NullString
	err := s.db.QueryRowContext(ctx,
		"SELECT id, name, description, version, ui_config, created_at, updated_at, key, protected, EXISTS (SELECT 1 FROM template_imports WHERE template_id = workflow_templates.id) FROM workflow_templates WHERE id = $1", id,
	).Scan(&t.ID, &t.Name, &t.Description, &t.Version, &uiCfg, &t.CreatedAt, &t.UpdatedAt, &t.Key, &t.Protected, &t.Imported)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: template %q", domain.ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("get template: %w", err)
	}
	t.UIConfig = rawJSON(uiCfg)

	// Steps
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, template_id, key, name, type, position,
		approval_mode, approval_required, approval_approver_role_id, approval_rejection_step_id, approval_no_self_approval, timed_wake_json, approval_subject_json, approval_require_signature, approval_allow_non_approver_close, approval_human_only, approval_allowed_approvers_json
		FROM steps WHERE template_id = $1 ORDER BY position`, id)
	if err != nil {
		return nil, fmt.Errorf("list steps: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var step domain.Step
		var approvalMode sql.NullString
		var approvalRequired sql.NullInt64
		var approvalApproverRoleID sql.NullString
		var approvalRejectionStepID sql.NullString
		var approvalNoSelfApproval bool
		var timedWake, subject string
		var requireSignature, nonApproverClose, humanOnly bool
		var allowed string
		if err := rows.Scan(&step.ID, &step.TemplateID, &step.Key, &step.Name, &step.Type, &step.Position,
			&approvalMode, &approvalRequired, &approvalApproverRoleID, &approvalRejectionStepID, &approvalNoSelfApproval, &timedWake, &subject, &requireSignature, &nonApproverClose, &humanOnly, &allowed); err != nil {
			return nil, fmt.Errorf("scan step: %w", err)
		}
		if step.TimedWake, err = timedWakeFromText(timedWake); err != nil {
			return nil, fmt.Errorf("step %q: %w", step.ID, err)
		}
		if approvalMode.Valid {
			step.Approval = &domain.ApprovalConfig{
				Mode:              domain.ApprovalMode(approvalMode.String),
				RequiredApprovers: int(approvalRequired.Int64),
				ApproverRoleID:    approvalApproverRoleID.String,
				RejectionStepID:   approvalRejectionStepID.String,
				NoSelfApproval:    approvalNoSelfApproval,

				RequireSignature: requireSignature, AllowNonApproverClose: nonApproverClose, HumanOnly: humanOnly,
			}
			if step.Approval.Subject, err = gateSubjectConfigFromText(subject); err != nil {
				return nil, fmt.Errorf("step %q: %w", step.ID, err)
			}
			if step.Approval.AllowedApprovers, err = allowedApproversFromText(allowed); err != nil {
				return nil, fmt.Errorf("step %q: %w", step.ID, err)
			}
		}
		t.Steps = append(t.Steps, step)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate steps: %w", err)
	}

	// Transitions
	trows, err := s.db.QueryContext(ctx,
		`SELECT id, template_id, key, name, from_step_id, to_step_id, guard, required_role_id
		FROM transitions WHERE template_id = $1 ORDER BY id`, id)
	if err != nil {
		return nil, fmt.Errorf("list transitions: %w", err)
	}
	defer trows.Close()
	for trows.Next() {
		var tr domain.Transition
		if err := trows.Scan(&tr.ID, &tr.TemplateID, &tr.Key, &tr.Name, &tr.FromStepID, &tr.ToStepID, &tr.Guard, &tr.RequiredRoleID); err != nil {
			return nil, fmt.Errorf("scan transition: %w", err)
		}
		t.Transitions = append(t.Transitions, tr)
	}
	if err := trows.Err(); err != nil {
		return nil, fmt.Errorf("iterate transitions: %w", err)
	}

	// Role mappings
	rmrows, err := s.db.QueryContext(ctx,
		`SELECT id, template_id, step_id, role_id, allowed_actions FROM role_mappings WHERE template_id = $1`, id)
	if err != nil {
		return nil, fmt.Errorf("list role_mappings: %w", err)
	}
	defer rmrows.Close()
	for rmrows.Next() {
		var rm domain.RoleMapping
		var actionsJSON string
		if err := rmrows.Scan(&rm.ID, &rm.TemplateID, &rm.StepID, &rm.RoleID, &actionsJSON); err != nil {
			return nil, fmt.Errorf("scan role_mapping: %w", err)
		}
		json.Unmarshal([]byte(actionsJSON), &rm.AllowedActions) //nolint:errcheck
		t.RoleMappings = append(t.RoleMappings, rm)
	}
	if err := rmrows.Err(); err != nil {
		return nil, fmt.Errorf("iterate role_mappings: %w", err)
	}

	// Integration hooks
	hrows, err := s.db.QueryContext(ctx,
		`SELECT id, template_id, transition_id, event, adapter_type, action, config
		FROM integration_hooks WHERE template_id = $1`, id)
	if err != nil {
		return nil, fmt.Errorf("list integration_hooks: %w", err)
	}
	defer hrows.Close()
	for hrows.Next() {
		var h domain.IntegrationHook
		var cfgStr string
		if err := hrows.Scan(&h.ID, &h.TemplateID, &h.TransitionID, &h.Event, &h.AdapterType, &h.Action, &cfgStr); err != nil {
			return nil, fmt.Errorf("scan integration_hook: %w", err)
		}
		h.Config, h.Imported = json.RawMessage(cfgStr), t.Imported
		t.IntegrationHooks = append(t.IntegrationHooks, h)
	}
	if err := hrows.Err(); err != nil {
		return nil, fmt.Errorf("iterate integration_hooks: %w", err)
	}

	return &t, nil
}

func (s *Store) GetStep(ctx context.Context, id string) (*domain.Step, error) {
	var step domain.Step
	var approvalMode, approverRoleID, rejectionStepID sql.NullString
	var approvalRequired sql.NullInt64
	var noSelfApproval bool
	var timedWake, subject string
	var requireSignature, nonApproverClose, humanOnly bool
	var allowed string
	err := s.db.QueryRowContext(ctx,
		`SELECT id, template_id, key, name, type, position,
		approval_mode, approval_required, approval_approver_role_id, approval_rejection_step_id, approval_no_self_approval, timed_wake_json, approval_subject_json, approval_require_signature, approval_allow_non_approver_close, approval_human_only, approval_allowed_approvers_json
		FROM steps WHERE id = $1`, id,
	).Scan(&step.ID, &step.TemplateID, &step.Key, &step.Name, &step.Type, &step.Position,
		&approvalMode, &approvalRequired, &approverRoleID, &rejectionStepID, &noSelfApproval, &timedWake, &subject, &requireSignature, &nonApproverClose, &humanOnly, &allowed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: step %q", domain.ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("get step: %w", err)
	}
	if step.TimedWake, err = timedWakeFromText(timedWake); err != nil {
		return nil, fmt.Errorf("step %q: %w", step.ID, err)
	}
	if approvalMode.Valid {
		step.Approval = &domain.ApprovalConfig{
			Mode:              domain.ApprovalMode(approvalMode.String),
			RequiredApprovers: int(approvalRequired.Int64),
			ApproverRoleID:    approverRoleID.String,
			RejectionStepID:   rejectionStepID.String,
			NoSelfApproval:    noSelfApproval,

			RequireSignature: requireSignature, AllowNonApproverClose: nonApproverClose, HumanOnly: humanOnly,
		}
		if step.Approval.Subject, err = gateSubjectConfigFromText(subject); err != nil {
			return nil, fmt.Errorf("step %q: %w", step.ID, err)
		}
		if step.Approval.AllowedApprovers, err = allowedApproversFromText(allowed); err != nil {
			return nil, fmt.Errorf("step %q: %w", step.ID, err)
		}
	}
	return &step, nil
}

func (s *Store) GetTransition(ctx context.Context, id string) (*domain.Transition, error) {
	var tr domain.Transition
	err := s.db.QueryRowContext(ctx,
		`SELECT id, template_id, key, name, from_step_id, to_step_id, guard, required_role_id
		FROM transitions WHERE id = $1`, id,
	).Scan(&tr.ID, &tr.TemplateID, &tr.Key, &tr.Name, &tr.FromStepID, &tr.ToStepID, &tr.Guard, &tr.RequiredRoleID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: transition %q", domain.ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("get transition: %w", err)
	}
	return &tr, nil
}

// GetTemplateByKey returns the template whose key is key.
func (s *Store) GetTemplateByKey(ctx context.Context, key string) (*domain.WorkflowTemplate, error) {
	id, err := getIDByKey(ctx, s.db, "workflow_templates", "template", key)
	if err != nil {
		return nil, err
	}
	return s.GetTemplate(ctx, id)
}

func (s *Store) ListTemplates(ctx context.Context) ([]*domain.WorkflowTemplate, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT id, name, description, version, ui_config, created_at, updated_at, key, protected FROM workflow_templates ORDER BY name")
	if err != nil {
		return nil, fmt.Errorf("list templates: %w", err)
	}
	defer rows.Close()

	var templates []*domain.WorkflowTemplate
	for rows.Next() {
		var t domain.WorkflowTemplate
		var uiCfg sql.NullString
		if err := rows.Scan(&t.ID, &t.Name, &t.Description, &t.Version, &uiCfg, &t.CreatedAt, &t.UpdatedAt, &t.Key, &t.Protected); err != nil {
			return nil, fmt.Errorf("scan template: %w", err)
		}
		t.UIConfig = rawJSON(uiCfg)
		templates = append(templates, &t)
	}
	return templates, rows.Err()
}

func (s *Store) UpdateTemplate(ctx context.Context, t *domain.WorkflowTemplate) error {
	if t.Key != "" {
		if err := domain.ValidateKey(t.Key); err != nil {
			return err
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()
	if t.Key != "" {
		// Explicit keys take the same lock as derived ones (see lockKeys).
		if err := lockKeys(ctx, tx, "workflow_templates"); err != nil {
			return err
		}
	}

	res, err := tx.ExecContext(ctx,
		"UPDATE workflow_templates SET name = $1, description = $2, version = $3, ui_config = $4, updated_at = NOW(), key = COALESCE(NULLIF($6, ''), key) WHERE id = $5",
		t.Name, t.Description, t.Version, nullableJSON(t.UIConfig), t.ID, t.Key)
	if err != nil {
		if isUniqueViolation(err) {
			return fmt.Errorf("%w: template key %q", domain.ErrAlreadyExists, t.Key)
		}
		return fmt.Errorf("update template: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("%w: template %q", domain.ErrNotFound, t.ID)
	}

	if t.SetProtected != nil {
		if _, err := tx.ExecContext(ctx, "UPDATE workflow_templates SET protected = $1 WHERE id = $2", *t.SetProtected, t.ID); err != nil {
			return fmt.Errorf("update template protected: %w", err)
		}
	}

	// Hooks and role mappings are replaced; steps and transitions are
	// updated in place by ID (see replaceStepsAndTransitions). DELETEs run in
	// FK-safe reverse-dependency order so
	// FK constraints are not violated.
	if _, err := tx.ExecContext(ctx, "DELETE FROM integration_hooks WHERE template_id = $1", t.ID); err != nil {
		return fmt.Errorf("delete integration_hooks: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM role_mappings WHERE template_id = $1", t.ID); err != nil {
		return fmt.Errorf("delete role_mappings: %w", err)
	}
	if err := replaceStepsAndTransitions(ctx, tx, t); err != nil {
		return err
	}

	for _, rm := range t.RoleMappings {
		actionsJSON, _ := json.Marshal(rm.AllowedActions)
		_, err = tx.ExecContext(ctx,
			`INSERT INTO role_mappings (id, template_id, step_id, role_id, allowed_actions)
			VALUES ($1, $2, $3, $4, $5)`,
			rm.ID, rm.TemplateID, rm.StepID, rm.RoleID, string(actionsJSON))
		if err != nil {
			return fmt.Errorf("insert role_mapping: %w", err)
		}
	}

	for _, h := range t.IntegrationHooks {
		cfg := h.Config
		if cfg == nil {
			cfg = json.RawMessage("{}")
		}
		_, err = tx.ExecContext(ctx,
			`INSERT INTO integration_hooks (id, template_id, transition_id, event, adapter_type, action, config)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			h.ID, h.TemplateID, h.TransitionID, h.Event, h.AdapterType, h.Action, string(cfg))
		if err != nil {
			return fmt.Errorf("insert integration_hook: %w", err)
		}
	}

	return tx.Commit()
}

func (s *Store) DeleteTemplate(ctx context.Context, id string) error {
	var count int
	if err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM workflow_instances WHERE template_id = $1", id,
	).Scan(&count); err != nil {
		return fmt.Errorf("count instances: %w", err)
	}
	if count > 0 {
		return fmt.Errorf("%w: template has %d instances", domain.ErrHasDependencies, count)
	}

	res, err := s.db.ExecContext(ctx, "DELETE FROM workflow_templates WHERE id = $1", id)
	if err != nil {
		return fmt.Errorf("delete template: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("%w: template %q", domain.ErrNotFound, id)
	}
	return nil
}
