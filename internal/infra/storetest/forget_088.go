// SPDX-License-Identifier: Apache-2.0
package storetest

// forget088 lists the statements that undo migration 088.
var forget088 = []string{
	`ALTER TABLE work_item_comments DROP COLUMN sharkfin_message_id`,
	`ALTER TABLE work_item_comments DROP COLUMN sharkfin_channel`,
}
