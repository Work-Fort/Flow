// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Work-Fort/Flow/internal/domain"
)

const queuedSpawnCols = "work_item_id, instance_id, nodes, token, queued_at, attempts, last_error, next_retry_at, notified, waiting_for, keep_workspace, excluded_candidates, sign_in_shares, readmitted_candidates, run_id"

// PutQueuedSpawn inserts or replaces the record for a work item.
func (s *Store) PutQueuedSpawn(ctx context.Context, q *domain.QueuedSpawn) error {
	nodes, err := json.Marshal(q.Nodes)
	if err != nil {
		return fmt.Errorf("put queued spawn: %w", err)
	}
	excluded, err := marshalExcluded(q.ExcludedCandidates)
	if err != nil {
		return fmt.Errorf("put queued spawn: %w", err)
	}
	signIn, err := json.Marshal(q.SignInShares)
	if err != nil {
		return fmt.Errorf("put queued spawn: %w", err)
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO worker_spawn_queue (`+queuedSpawnCols+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
		ON CONFLICT (work_item_id) DO UPDATE SET
			instance_id = excluded.instance_id, nodes = excluded.nodes,
			token = excluded.token, queued_at = excluded.queued_at,
			attempts = excluded.attempts, last_error = excluded.last_error,
			next_retry_at = excluded.next_retry_at, notified = excluded.notified,
			waiting_for = excluded.waiting_for, keep_workspace = excluded.keep_workspace,
			excluded_candidates = excluded.excluded_candidates,
			sign_in_shares = excluded.sign_in_shares,
			readmitted_candidates = excluded.readmitted_candidates,
			run_id = excluded.run_id`,
		q.WorkItemID, q.InstanceID, string(nodes), q.Token, q.QueuedAt.UTC(), q.Attempts, q.LastError, q.NextRetryAt.UTC(), q.Notified, string(q.WaitingFor), q.KeepWorkspace, excluded, string(signIn), q.ReadmittedCandidates, q.RunID)
	if err != nil {
		return fmt.Errorf("put queued spawn: %w", err)
	}
	return nil
}

func scanQueuedSpawn(row interface{ Scan(...any) error }) (*domain.QueuedSpawn, error) {
	var q domain.QueuedSpawn
	var nodes, excluded, signIn string
	err := row.Scan(&q.WorkItemID, &q.InstanceID, &nodes, &q.Token, &q.QueuedAt, &q.Attempts, &q.LastError, &q.NextRetryAt, &q.Notified, &q.WaitingFor, &q.KeepWorkspace, &excluded, &signIn, &q.ReadmittedCandidates, &q.RunID)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(nodes), &q.Nodes); err != nil {
		return nil, fmt.Errorf("decode nodes: %w", err)
	}
	if excluded != "" {
		if err := json.Unmarshal([]byte(excluded), &q.ExcludedCandidates); err != nil {
			return nil, fmt.Errorf("decode excluded candidates: %w", err)
		}
	}
	if signIn != "" {
		if err := json.Unmarshal([]byte(signIn), &q.SignInShares); err != nil {
			return nil, fmt.Errorf("decode sign-in shares: %w", err)
		}
	}
	return &q, nil
}

// GetQueuedSpawn returns the queued worker start for a work item.
func (s *Store) GetQueuedSpawn(ctx context.Context, workItemID string) (*domain.QueuedSpawn, error) {
	q, err := scanQueuedSpawn(s.db.QueryRowContext(ctx,
		`SELECT `+queuedSpawnCols+` FROM worker_spawn_queue WHERE work_item_id = $1`, workItemID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: queued spawn %q", domain.ErrNotFound, workItemID)
	}
	if err != nil {
		return nil, fmt.Errorf("get queued spawn: %w", err)
	}
	return q, nil
}

// ListQueuedSpawns returns every queued worker start, oldest first.
func (s *Store) ListQueuedSpawns(ctx context.Context) ([]*domain.QueuedSpawn, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+queuedSpawnCols+` FROM worker_spawn_queue ORDER BY queued_at, work_item_id`)
	if err != nil {
		return nil, fmt.Errorf("list queued spawns: %w", err)
	}
	defer rows.Close()
	var out []*domain.QueuedSpawn
	for rows.Next() {
		q, err := scanQueuedSpawn(rows)
		if err != nil {
			return nil, fmt.Errorf("scan queued spawn: %w", err)
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

// UpdateQueuedSpawn records an attempt or notice, if the token still matches.
func (s *Store) UpdateQueuedSpawn(ctx context.Context, q *domain.QueuedSpawn) error {
	nodes, err := json.Marshal(q.Nodes)
	if err != nil {
		return fmt.Errorf("update queued spawn: %w", err)
	}
	excluded, err := marshalExcluded(q.ExcludedCandidates)
	if err != nil {
		return fmt.Errorf("update queued spawn: %w", err)
	}
	signIn, err := json.Marshal(q.SignInShares)
	if err != nil {
		return fmt.Errorf("update queued spawn: %w", err)
	}
	_, err = s.db.ExecContext(ctx, `
		UPDATE worker_spawn_queue SET nodes = $1, attempts = $2, last_error = $3, next_retry_at = $4, notified = $5, waiting_for = $6, keep_workspace = $7, excluded_candidates = $8, sign_in_shares = $9, readmitted_candidates = $10, run_id = $11
		WHERE work_item_id = $12 AND token = $13`,
		string(nodes), q.Attempts, q.LastError, q.NextRetryAt.UTC(), q.Notified, string(q.WaitingFor), q.KeepWorkspace, excluded, string(signIn), q.ReadmittedCandidates, q.RunID, q.WorkItemID, q.Token)
	if err != nil {
		return fmt.Errorf("update queued spawn: %w", err)
	}
	return nil
}

// DeleteQueuedSpawn removes a work item's record, whatever its token.
func (s *Store) DeleteQueuedSpawn(ctx context.Context, workItemID string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM worker_spawn_queue WHERE work_item_id = $1`, workItemID); err != nil {
		return fmt.Errorf("delete queued spawn: %w", err)
	}
	return nil
}

// DeleteQueuedSpawnToken removes a work item's record if its token matches.
func (s *Store) DeleteQueuedSpawnToken(ctx context.Context, workItemID, token string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM worker_spawn_queue WHERE work_item_id = $1 AND token = $2`, workItemID, token); err != nil {
		return fmt.Errorf("delete queued spawn: %w", err)
	}
	return nil
}

// marshalExcluded encodes a list of strings; it stores a missing list as an empty one.
func marshalExcluded(ids []string) (string, error) {
	if ids == nil {
		ids = []string{}
	}
	b, err := json.Marshal(ids)
	return string(b), err
}
