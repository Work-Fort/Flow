// SPDX-License-Identifier: Apache-2.0
package storetest

// forget067 lists the statements that undo migration 067.
var forget067 = []string{
	`DROP TABLE publication_revocations`,
	`DROP TABLE publication_operations`,
	`DROP TABLE work_item_publications`,
}
