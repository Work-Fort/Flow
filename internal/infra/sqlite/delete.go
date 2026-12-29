// SPDX-License-Identifier: Apache-2.0
package sqlite

import (
	"context"
	"time"
)

const (
	// deleteBatch is how many rows deleteInBatches deletes per write transaction.
	deleteBatch = 500
	// minDeletePause is the least time between two batches.
	minDeletePause = 10 * time.Millisecond
)

// deleteInBatches deletes the rows of table that match where and returns how
// many it deleted, also when it fails halfway. One DELETE of many rows would hold
// the database's write lock until it is done and make every other writer wait or
// fail. So each batch is its own transaction, and the lock then stays free for as
// long as the batch held it: SQLite's waiting writers only look for the lock now
// and then, and would miss a shorter gap.
//
// table and where are constants of this package, never input.
func (s *Store) deleteInBatches(ctx context.Context, table, where string, args ...any) (int64, error) {
	query := `DELETE FROM ` + table + ` WHERE rowid IN (SELECT rowid FROM ` + table + ` WHERE ` + where + ` LIMIT ?)`
	args = append(args[:len(args):len(args)], deleteBatch)
	var total int64
	for {
		start := time.Now()
		res, err := s.db.ExecContext(ctx, query, args...)
		if err != nil {
			return total, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return total, err
		}
		total += n
		if n < deleteBatch {
			return total, nil
		}
		select {
		case <-ctx.Done():
			return total, ctx.Err()
		case <-time.After(max(time.Since(start), minDeletePause)):
		}
	}
}
