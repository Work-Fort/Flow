// SPDX-License-Identifier: Apache-2.0
package storetest

// forget066 lists the statements that undo migration 066.
var forget066 = []string{
	`DROP TABLE instance_merge_policies`,
	`DROP TABLE instance_publication_policies`,
}
