// SPDX-License-Identifier: Apache-2.0
package storetest

// forget085 lists the statements that undo migration 085.
var forget085 = []string{
	`DROP TABLE worker_pause_holds`,
	`DROP TABLE fleet_pause`,
}
