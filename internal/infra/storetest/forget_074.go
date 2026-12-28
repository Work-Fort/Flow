// SPDX-License-Identifier: Apache-2.0
package storetest

// forget074 lists the statements that undo migration 074.
var forget074 = []string{
	`ALTER TABLE nexus_jobs DROP COLUMN nexus_url`,
}
