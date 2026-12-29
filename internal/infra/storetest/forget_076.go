// SPDX-License-Identifier: Apache-2.0
package storetest

// forget076 lists the statements that undo migration 076.
var forget076 = []string{
	`ALTER TABLE nexus_jobs DROP COLUMN attempt`,
	`ALTER TABLE nexus_jobs DROP COLUMN hive_project_id`,
}
