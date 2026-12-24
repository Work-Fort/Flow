// SPDX-License-Identifier: Apache-2.0
package sqlite

import "context"

// forUpdate locks selected rows where the backend supports it; SQLite
// transactions take the write lock up front (_txlock=immediate).
const forUpdate = ""

// forShare is empty for the same reason.
const forShare = ""

// lockMilestoneScope is a no-op: an immediate SQLite transaction already
// holds the database write lock.
func lockMilestoneScope(context.Context, queryer, string, string) error { return nil }
