// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"
	"fmt"
)

// forUpdate locks the selected rows until the transaction ends.
const forUpdate = " FOR UPDATE"

// forShare keeps the selected rows from being changed until the transaction
// ends, without blocking other readers that do the same.
const forShare = " FOR SHARE"

// lockMilestoneScope serialises the transactions that move the milestones of
// one scope: it takes a transaction-scoped advisory lock on the scope before
// any row lock, so concurrent creates, activations, completions, reorders and
// deletes of a scope queue up instead of deadlocking on row locks or
// colliding on a new position.
func lockMilestoneScope(ctx context.Context, tx queryer, scopeType, scopeID string) error {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`,
		"milestone_scope:"+scopeType+":"+scopeID); err != nil {
		return fmt.Errorf("lock milestone scope: %w", err)
	}
	return nil
}
