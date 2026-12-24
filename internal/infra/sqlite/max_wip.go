// SPDX-License-Identifier: Apache-2.0
package sqlite

import (
	"context"
	"fmt"
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
)

// lockMaxWIP is a no-op: an immediate SQLite transaction already holds the
// database write lock.
func lockMaxWIP(context.Context, queryer, *domain.MaxWIPCheck) error { return nil }

// checkMaxWIP returns an ErrMaxWIP if the instance has no room for one more
// active item. tx must hold lockMaxWIP.
func checkMaxWIP(ctx context.Context, tx queryer, c *domain.MaxWIPCheck) error {
	if c == nil {
		return nil
	}
	var maxWIP int
	if err := tx.QueryRowContext(ctx, q(`SELECT max_wip FROM workflow_instances WHERE id = ?`), c.InstanceID).Scan(&maxWIP); err != nil {
		return fmt.Errorf("get max_wip: %w", err)
	}
	query, args := `SELECT COUNT(*) FROM work_items WHERE instance_id = ?`, []any{c.InstanceID}
	if len(c.InactiveStepIDs) > 0 {
		query += ` AND current_step_id NOT IN (?` + strings.Repeat(`, ?`, len(c.InactiveStepIDs)-1) + `)`
		for _, id := range c.InactiveStepIDs {
			args = append(args, id)
		}
	}
	var active int
	if err := tx.QueryRowContext(ctx, q(query), args...).Scan(&active); err != nil {
		return fmt.Errorf("count active items: %w", err)
	}
	return domain.CheckMaxWIP(c.InstanceID, maxWIP, active)
}
