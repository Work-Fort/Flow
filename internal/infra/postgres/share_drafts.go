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

// GetShareDraft implements domain.ShareDraftStore.
func (s *Store) GetShareDraft(ctx context.Context, principal, templateID, part string) (json.RawMessage, error) {
	var body string
	err := s.db.QueryRowContext(ctx, `SELECT body FROM share_drafts WHERE principal = $1 AND template_id = $2 AND part = $3`,
		domain.PreferencePrincipal(principal), templateID, part).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: share draft", domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get share draft: %w", err)
	}
	return json.RawMessage(body), nil
}

// PutShareDraft implements domain.ShareDraftStore.
func (s *Store) PutShareDraft(ctx context.Context, principal, templateID, part string, body json.RawMessage) error {
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO share_drafts (principal, template_id, part, body, updated_at)
		SELECT CAST($1 AS TEXT), id, CAST($3 AS TEXT), CAST($4 AS TEXT), CAST($5 AS TIMESTAMPTZ) FROM workflow_templates WHERE id = $2
		ON CONFLICT (principal, template_id, part) DO UPDATE SET body = excluded.body, updated_at = excluded.updated_at`,
		domain.PreferencePrincipal(principal), templateID, part, string(body), time.Now().UTC())
	if err != nil {
		return fmt.Errorf("put share draft: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	return fmt.Errorf("%w: template %q", domain.ErrNotFound, templateID)
}
