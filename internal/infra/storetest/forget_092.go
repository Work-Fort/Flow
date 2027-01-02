// SPDX-License-Identifier: Apache-2.0
package storetest

// forget092 lists the statements that undo migration 092. The triggers go first,
// and by UndoSQL: see forget068.
var forget092 = []string{
	`DROP TABLE object_deletions`, // first: see forgetSince063
	`DROP TRIGGER media_item_delete ON work_items`,
	`DROP TRIGGER media_attachment_delete ON work_item_attachments`,
	`DROP TABLE attachment_uploads`,
	`DROP TABLE media_object_parts`,
	`DROP TABLE media_objects`,
	`DROP INDEX idx_work_item_attachments_reserved`,
	`ALTER TABLE work_item_attachments DROP COLUMN quota_committed`,
	`ALTER TABLE work_item_attachments DROP COLUMN quota_id`,
	`ALTER TABLE work_item_attachments DROP COLUMN inline_safe`,
}
