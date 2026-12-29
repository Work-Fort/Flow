// SPDX-License-Identifier: Apache-2.0
package sqlquery

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/Work-Fort/Flow/internal/domain"
)

// AttachmentUnused is the condition under which a row of work_item_attachments
// may be deleted: the ref of no gate subject of its item is its digest. A row
// without a digest is kept as long as a ref could be it.
const AttachmentUnused = `NOT EXISTS (
	SELECT 1 FROM gate_subjects g WHERE g.work_item_id = work_item_attachments.work_item_id AND (
		g.ref = work_item_attachments.sha256 OR g.ref = 'sha256:' || work_item_attachments.sha256
		OR (work_item_attachments.sha256 = '' AND length(g.ref) >= 64)))`

// emptySHA256 is the digest of no bytes.
const emptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// The size column defaults to 0, so 0 counts as known only with the digest of
// an empty file.
const storedAttachmentsSQL = `SELECT storage_key, COALESCE(w.instance_id, ''),
	CASE WHEN size_bytes > 0 OR (size_bytes = 0 AND sha256 = '` + emptySHA256 + `') THEN size_bytes END,
	CASE WHEN ` + AttachmentUnused + ` THEN 1 ELSE 0 END
	FROM work_item_attachments LEFT JOIN work_items w ON w.id = work_item_attachments.work_item_id
	WHERE source <> '` + domain.AttachmentSourceNexus + `'`

// ListStoredAttachments implements domain.StorageUsageStore for both backends.
func ListStoredAttachments(ctx context.Context, db *sql.DB) ([]domain.StoredAttachment, error) {
	rows, err := db.QueryContext(ctx, storedAttachmentsSQL)
	if err != nil {
		return nil, fmt.Errorf("list stored attachments: %w", err)
	}
	defer rows.Close()
	var out []domain.StoredAttachment
	for rows.Next() {
		var (
			a         domain.StoredAttachment
			size      sql.NullInt64
			deletable int
		)
		if err := rows.Scan(&a.StorageKey, &a.InstanceID, &size, &deletable); err != nil {
			return nil, fmt.Errorf("scan stored attachment: %w", err)
		}
		if size.Valid {
			a.SizeBytes = &size.Int64
		}
		a.Deletable = deletable == 1
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list stored attachments: %w", err)
	}
	return out, nil
}
