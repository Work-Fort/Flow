// SPDX-License-Identifier: Apache-2.0
package storetest

// forget079 lists the statements that undo migration 079.
var forget079 = []string{`ALTER TABLE worker_runs DROP COLUMN node_url`}
