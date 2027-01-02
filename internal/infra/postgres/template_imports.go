// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// ImportTemplate implements domain.TemplateImportStore.
func (s *Store) ImportTemplate(ctx context.Context, t *domain.WorkflowTemplate, imp *domain.TemplateImport) error {
	imp.TemplateID = t.ID
	if imp.ImportedAt.IsZero() {
		imp.ImportedAt = time.Now().UTC().Truncate(time.Microsecond)
	}
	return s.createTemplate(ctx, t, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO template_imports
			(template_id, source_id, source_name, entry_id, entry_label, entry_version, entry_digest, bundle_digest, template_key, kept, imported_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
			imp.TemplateID, imp.SourceID, imp.SourceName, imp.EntryID, imp.EntryLabel, imp.EntryVersion, imp.EntryDigest, imp.BundleDigest,
			imp.Key, string(imp.Kept), imp.ImportedAt.UTC())
		if isUniqueViolation(err) {
			return fmt.Errorf("%w: this import of %q", domain.ErrAlreadyExists, imp.EntryID)
		}
		if err != nil {
			return fmt.Errorf("insert template import: %w", err)
		}
		return nil
	})
}

// FindTemplateImport implements domain.TemplateImportStore.
func (s *Store) FindTemplateImport(ctx context.Context, sourceID, entryID, entryDigest, key string) (*domain.TemplateImport, error) {
	return s.templateImport(ctx, entryID, `source_id = $1 AND entry_id = $2 AND entry_digest = $3 AND template_key = $4`, sourceID, entryID, entryDigest, key)
}

// GetTemplateImport implements domain.TemplateImportStore.
func (s *Store) GetTemplateImport(ctx context.Context, templateID string) (*domain.TemplateImport, error) {
	return s.templateImport(ctx, templateID, `template_id = $1`, templateID)
}

// templateImport reads the one import that where, which is no user input, matches. name
// is what an error calls it.
func (s *Store) templateImport(ctx context.Context, name, where string, args ...any) (*domain.TemplateImport, error) {
	var imp domain.TemplateImport
	var kept string
	err := s.db.QueryRowContext(ctx, `SELECT template_id, source_id, source_name, entry_id, entry_label, entry_version, entry_digest, bundle_digest, template_key, kept, imported_at
		FROM template_imports WHERE `+where, args...,
	).Scan(&imp.TemplateID, &imp.SourceID, &imp.SourceName, &imp.EntryID, &imp.EntryLabel, &imp.EntryVersion, &imp.EntryDigest, &imp.BundleDigest,
		&imp.Key, &kept, &imp.ImportedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: import of %q", domain.ErrNotFound, name)
	}
	if err != nil {
		return nil, fmt.Errorf("read template import: %w", err)
	}
	imp.Kept, imp.ImportedAt = []byte(kept), imp.ImportedAt.UTC()
	return &imp, nil
}
