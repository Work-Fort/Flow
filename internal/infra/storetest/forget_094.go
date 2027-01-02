// SPDX-License-Identifier: Apache-2.0
package storetest

// forget094 lists the statements that undo migration 094.
var forget094 = []string{
	`DROP TABLE user_workspace_preferences`, // first: see forgetSince063
	`ALTER TABLE user_preferences DROP COLUMN quick_view_discussion_hidden`,
}
