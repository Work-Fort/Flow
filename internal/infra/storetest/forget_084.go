// SPDX-License-Identifier: Apache-2.0
package storetest

// forget084 lists the statements that undo migration 084.
var forget084 = []string{
	`DROP TABLE setup_grant_requests`,
	`DROP TABLE setup_grants`,
	`DROP TABLE setup_grant_rules`,
	`DROP TABLE setup_grant_state`,
}
