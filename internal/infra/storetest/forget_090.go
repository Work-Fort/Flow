// SPDX-License-Identifier: Apache-2.0
package storetest

// forget090 lists the statements that undo migration 090.
var forget090 = []string{
	`DROP TABLE template_imports`, // first: see forgetSince063
}
