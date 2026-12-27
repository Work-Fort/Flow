// SPDX-License-Identifier: Apache-2.0
package storetest

// forget069 lists the statements that undo migration 069.
var forget069 = []string{
	`DROP TABLE provisioning_runs`,
	`DROP TABLE provisioning_plans`,
}
