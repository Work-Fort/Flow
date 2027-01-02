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

// GetTemplateImport implements domain.TemplateAdvisoryStore.
func (s *Store) GetTemplateImport(ctx context.Context, templateID string) (*domain.TemplateImport, error) {
	list, err := s.templateImports(ctx, ` WHERE template_id = $1`, templateID)
	if err == nil && len(list) == 0 {
		return nil, fmt.Errorf("%w: provenance of template %q", domain.ErrNotFound, templateID)
	}
	if err != nil {
		return nil, err
	}
	return list[0], nil
}

// ListTemplateImports implements domain.TemplateAdvisoryStore.
func (s *Store) ListTemplateImports(ctx context.Context) ([]*domain.TemplateImport, error) {
	return s.templateImports(ctx, ` ORDER BY template_id`)
}

// templateImports reads the provenance that where selects, without Kept.
func (s *Store) templateImports(ctx context.Context, where string, args ...any) ([]*domain.TemplateImport, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT template_id, source_id, source_name, entry_id, entry_label, entry_version, entry_digest, bundle_digest, template_key, imported_at
		FROM template_imports`+where, args...)
	if err != nil {
		return nil, fmt.Errorf("list template imports: %w", err)
	}
	defer rows.Close()
	var out []*domain.TemplateImport
	for rows.Next() {
		var imp domain.TemplateImport
		if err := rows.Scan(&imp.TemplateID, &imp.SourceID, &imp.SourceName, &imp.EntryID, &imp.EntryLabel, &imp.EntryVersion, &imp.EntryDigest, &imp.BundleDigest,
			&imp.Key, &imp.ImportedAt); err != nil {
			return nil, fmt.Errorf("scan template import: %w", err)
		}
		imp.ImportedAt = imp.ImportedAt.UTC()
		out = append(out, &imp)
	}
	return out, rows.Err()
}

// GetAdvisoryFeed implements domain.TemplateAdvisoryStore.
func (s *Store) GetAdvisoryFeed(ctx context.Context, sourceID string) (*domain.AdvisoryFeed, error) {
	f := domain.AdvisoryFeed{SourceID: sourceID}
	var feed string
	err := s.db.QueryRowContext(ctx, `SELECT url, etag, feed, checked_at FROM advisory_feeds WHERE source_id = $1`, sourceID).
		Scan(&f.URL, &f.ETag, &feed, &f.CheckedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: advisories of catalog %q", domain.ErrNotFound, sourceID)
	}
	if err != nil {
		return nil, fmt.Errorf("get advisory feed: %w", err)
	}
	f.Feed, f.CheckedAt = []byte(feed), f.CheckedAt.UTC()
	return &f, nil
}

// SaveAdvisoryFeed implements domain.TemplateAdvisoryStore.
func (s *Store) SaveAdvisoryFeed(ctx context.Context, f *domain.AdvisoryFeed) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO advisory_feeds (source_id, url, etag, feed, checked_at) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (source_id) DO UPDATE SET url = excluded.url, etag = excluded.etag, feed = excluded.feed, checked_at = excluded.checked_at`,
		f.SourceID, f.URL, f.ETag, string(f.Feed), f.CheckedAt.UTC())
	if err != nil {
		return fmt.Errorf("save advisory feed: %w", err)
	}
	return nil
}

// ReportTemplateAdvisory implements domain.TemplateAdvisoryStore.
func (s *Store) ReportTemplateAdvisory(ctx context.Context, templateID, advisoryID string, event *domain.AuditEvent) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	res, err := tx.ExecContext(ctx, `INSERT INTO template_advisories (template_id, advisory_id, reported_at) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
		templateID, advisoryID, time.Now().UTC())
	if err != nil {
		return false, fmt.Errorf("insert template advisory: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	if err := insertAuditEvent(ctx, tx, event); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit template advisory: %w", err)
	}
	return true, nil
}
