// SPDX-License-Identifier: Apache-2.0
package storetest

// forget070 lists the statements that undo migration 070.
var forget070 = []string{`ALTER TABLE api_keys DROP COLUMN agent`}
