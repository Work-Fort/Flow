// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// UpdateVocabulary replaces a vocabulary's fields and events.
func (s *Store) UpdateVocabulary(ctx context.Context, v *domain.Vocabulary) error {
	if v.Key != "" {
		if err := domain.ValidateKey(v.Key); err != nil {
			return err
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	v.UpdatedAt = time.Now().UTC()
	if v.Key != "" {
		// Explicit keys take the same lock as derived ones (see lockKeys).
		if err := lockKeys(ctx, tx, "vocabularies"); err != nil {
			return err
		}
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE vocabularies SET name = $1, description = $2, release_event = $3, updated_at = $4, key = COALESCE(NULLIF($5, ''), key) WHERE id = $6`,
		v.Name, v.Description, v.ReleaseEvent, v.UpdatedAt, v.Key, v.ID)
	if err != nil {
		if isUniqueViolation(err) {
			return fmt.Errorf("%w: vocabulary %q (key %q)", domain.ErrAlreadyExists, v.Name, v.Key)
		}
		return fmt.Errorf("update vocabulary: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: vocabulary %q", domain.ErrNotFound, v.ID)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM vocabulary_events WHERE vocabulary_id = $1`, v.ID); err != nil {
		return fmt.Errorf("delete vocabulary_events: %w", err)
	}
	for _, e := range v.Events {
		keysJSON, _ := json.Marshal(e.MetadataKeys)
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO vocabulary_events (id, vocabulary_id, event_type, message_template, metadata_keys) VALUES ($1,$2,$3,$4,$5::jsonb)`,
			e.ID, v.ID, e.EventType, e.MessageTemplate, string(keysJSON)); err != nil {
			if isUniqueViolation(err) {
				return fmt.Errorf("%w: vocabulary event %q is listed twice", domain.ErrValidation, e.EventType)
			}
			return fmt.Errorf("insert vocabulary_event %q: %w", e.EventType, err)
		}
	}
	return tx.Commit()
}

// DeleteVocabulary deletes a vocabulary no project uses.
func (s *Store) DeleteVocabulary(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM projects WHERE vocabulary_id = $1`, id).Scan(&count); err != nil {
		return fmt.Errorf("count projects: %w", err)
	}
	if count > 0 {
		return fmt.Errorf("%w: vocabulary is used by %d project(s)", domain.ErrHasDependencies, count)
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM vocabularies WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("delete vocabulary: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: vocabulary %q", domain.ErrNotFound, id)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM config_deployments WHERE kind = $1 AND object_id = $2`, string(domain.ConfigKindVocabulary), id); err != nil {
		return fmt.Errorf("delete config deployment: %w", err)
	}
	return tx.Commit()
}

// DeleteInstance deletes an instance without work items.
func (s *Store) DeleteInstance(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_items WHERE instance_id = $1`, id).Scan(&count); err != nil {
		return fmt.Errorf("count work items: %w", err)
	}
	if count > 0 {
		return fmt.Errorf("%w: instance has %d work item(s); delete or move them first", domain.ErrHasDependencies, count)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM integration_configs WHERE instance_id = $1`, id); err != nil {
		return fmt.Errorf("delete integration_configs: %w", err)
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM workflow_instances WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("delete instance: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: instance %q", domain.ErrNotFound, id)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM config_deployments WHERE kind = $1 AND object_id = $2`, string(domain.ConfigKindInstance), id); err != nil {
		return fmt.Errorf("delete config deployment: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM worker_resource_owners WHERE owner_kind = 'instance' AND owner_id = $1`, id); err != nil {
		return fmt.Errorf("delete worker resource owner: %w", err)
	}
	return tx.Commit()
}

// MarkConfigDeployed marks an object as deployed from config files.
func (s *Store) MarkConfigDeployed(ctx context.Context, kind domain.ConfigKind, objectID, actor string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO config_deployments (kind, object_id, deployed_at, deployed_by) VALUES ($1, $2, $3, $4)
		 ON CONFLICT (kind, object_id) DO UPDATE SET deployed_at = excluded.deployed_at, deployed_by = excluded.deployed_by`,
		string(kind), objectID, time.Now().UTC(), actor)
	if err != nil {
		return fmt.Errorf("mark config deployed: %w", err)
	}
	return nil
}

// IsConfigDeployed reports whether an object is marked as deployed from files.
func (s *Store) IsConfigDeployed(ctx context.Context, kind domain.ConfigKind, objectID string) (bool, error) {
	var n int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM config_deployments WHERE kind = $1 AND object_id = $2`, string(kind), objectID).Scan(&n); err != nil {
		return false, fmt.Errorf("check config deployed: %w", err)
	}
	return n > 0, nil
}

// UnmarkConfigDeployed removes an object's mark.
func (s *Store) UnmarkConfigDeployed(ctx context.Context, kind domain.ConfigKind, objectID string) error {
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM config_deployments WHERE kind = $1 AND object_id = $2`, string(kind), objectID); err != nil {
		return fmt.Errorf("unmark config deployed: %w", err)
	}
	return nil
}
