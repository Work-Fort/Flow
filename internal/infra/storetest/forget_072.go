// SPDX-License-Identifier: Apache-2.0
package storetest

// forget072 lists the statements that undo migration 072.
var forget072 = []string{
	`ALTER TABLE worker_spawn_queue DROP COLUMN run_id`,
	`ALTER TABLE worker_runs DROP COLUMN team_id`,
	`ALTER TABLE worker_runs DROP COLUMN project_id`,
}
