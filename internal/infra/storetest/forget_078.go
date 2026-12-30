// SPDX-License-Identifier: Apache-2.0
package storetest

// forget078 lists the statements that undo migration 078.
var forget078 = []string{`ALTER TABLE nexus_jobs DROP COLUMN spawn_attempt_id`}
