// SPDX-License-Identifier: Apache-2.0
package storetest

// forget093 lists the statements that undo migration 093.
var forget093 = []string{
	`DROP TABLE share_drafts`, // first: see forgetSince063
}
