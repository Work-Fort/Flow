// SPDX-License-Identifier: Apache-2.0
package storetest

// forget087 lists the statements that undo migration 087.
var forget087 = []string{
	`ALTER TABLE external_links DROP COLUMN required_approval`,
	`ALTER TABLE steps DROP COLUMN approval_allowed_approvers_json`,
	`ALTER TABLE steps DROP COLUMN approval_human_only`,
	`ALTER TABLE gate_cards DROP COLUMN subject_digest`,
	`ALTER TABLE gate_cards DROP COLUMN subject_id`,
}
