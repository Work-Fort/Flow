// SPDX-License-Identifier: Apache-2.0
package storetest

// forget083 lists the statements that undo migration 083, except for the columns
// of runtime_settings: forget081, which always follows, drops that table.
var forget083 = []string{
	`DROP TABLE nexus_origins`,
	`DROP TABLE nexus_origins_state`,
	`ALTER TABLE nexus_jobs DROP COLUMN webhook_subscription_id`,
}
