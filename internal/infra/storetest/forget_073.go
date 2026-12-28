// SPDX-License-Identifier: Apache-2.0
package storetest

// forget073 lists the statements that undo migration 073.
var forget073 = []string{
	`ALTER TABLE nexus_jobs DROP COLUMN nexus_url`,
}
