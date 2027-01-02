// SPDX-License-Identifier: Apache-2.0
package storetest

// forget089 lists the statements that undo migration 089.
var forget089 = []string{
	`DROP TABLE resource_shares`, // first: see forgetSince063
	`ALTER TABLE agent_wakes DROP COLUMN online_only`,
}
