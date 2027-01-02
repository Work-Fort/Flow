// SPDX-License-Identifier: Apache-2.0
package storetest

// forget091 lists the statements that undo migration 091.
var forget091 = []string{
	`DROP TABLE template_advisories`, // first: see forgetSince063
	`DROP TABLE advisory_feeds`,
}
