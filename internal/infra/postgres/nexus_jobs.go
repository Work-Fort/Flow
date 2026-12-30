// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

const nexusJobColumns = `job_id, work_item_id, instance_id, seq, wait_step_id, on_success, on_failure,
	build, spec, state, error, web_url, artifacts, artifacts_known, artifacts_posted,
	result_posted, transitioned, settled, created_at, updated_at, artifact_policy, commit_sha, sink_receipt, owner, owner_kind, worker_run,
	profile, idempotency_key, request_hash, nexus_url, hive_project_id, attempt, spawn_attempt_id, webhook_subscription_id`

func nexusArtifactsText(j *domain.NexusJob) (string, error) {
	if !j.ArtifactsKnown {
		return "", nil
	}
	list := j.Artifacts
	if list == nil {
		list = []domain.NexusArtifact{}
	}
	b, err := json.Marshal(list)
	return string(b), err
}

func nexusPolicyText(j *domain.NexusJob) (string, error) {
	if j.ArtifactPolicy == nil {
		return "", nil
	}
	b, err := json.Marshal(j.ArtifactPolicy)
	return string(b), err
}

func nexusReceiptText(j *domain.NexusJob) string {
	if j.SinkReceipt == nil {
		return ""
	}
	b, _ := json.Marshal(j.SinkReceipt)
	return string(b)
}

func (s *Store) CreateNexusJob(ctx context.Context, j *domain.NexusJob) error {
	now := domain.NormalizeTimestamp(time.Now())
	if j.CreatedAt.IsZero() {
		j.CreatedAt = now
	}
	j.UpdatedAt = now
	arts, err := nexusArtifactsText(j)
	if err != nil {
		return fmt.Errorf("create nexus job: %w", err)
	}
	policy, err := nexusPolicyText(j)
	if err != nil {
		return fmt.Errorf("create nexus job: %w", err)
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO nexus_jobs (`+nexusJobColumns+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27, $28, $29, $30, $31, $32, $33, $34)`,
		j.JobID, j.WorkItemID, j.InstanceID, j.Seq, j.WaitStepID, j.OnSuccess, j.OnFailure,
		j.Build, string(j.Spec), j.State, j.Error, j.WebURL, arts, j.ArtifactsKnown, j.ArtifactsPosted,
		j.ResultPosted, j.Transitioned, j.Settled, domain.NormalizeTimestamp(j.CreatedAt), j.UpdatedAt, policy, j.Commit, nexusReceiptText(j), j.Owner, j.OwnerKind, j.WorkerRun,
		j.Profile, j.IdempotencyKey, j.RequestHash, j.NexusURL, j.HiveProjectID, j.Attempt, j.SpawnAttemptID, j.WebhookSubscriptionID)
	if isUniqueViolation(err) {
		return fmt.Errorf("%w: nexus job %q", domain.ErrAlreadyExists, j.JobID)
	}
	if isFKViolation(err) {
		return fmt.Errorf("%w: work_item %q", domain.ErrNotFound, j.WorkItemID)
	}
	if err != nil {
		return fmt.Errorf("create nexus job: %w", err)
	}
	return nil
}

func (s *Store) UpdateNexusJob(ctx context.Context, j *domain.NexusJob) error {
	j.UpdatedAt = domain.NormalizeTimestamp(time.Now())
	arts, err := nexusArtifactsText(j)
	if err != nil {
		return fmt.Errorf("update nexus job: %w", err)
	}
	policy, err := nexusPolicyText(j)
	if err != nil {
		return fmt.Errorf("update nexus job: %w", err)
	}
	res, err := s.db.ExecContext(ctx, `UPDATE nexus_jobs SET
		on_success = $1, on_failure = $2, build = $3, spec = $4, state = $5, error = $6, web_url = $7,
		artifacts = $8, artifacts_known = $9, artifacts_posted = $10, result_posted = $11,
		transitioned = $12, settled = $13, updated_at = $14, artifact_policy = $15, commit_sha = $16, sink_receipt = $17,
		attempt = CASE WHEN attempt = 0 THEN $18 ELSE attempt END,
		webhook_subscription_id = CASE WHEN webhook_subscription_id = '' THEN $19 ELSE webhook_subscription_id END
		WHERE job_id = $20`,
		j.OnSuccess, j.OnFailure, j.Build, string(j.Spec), j.State, j.Error, j.WebURL,
		arts, j.ArtifactsKnown, j.ArtifactsPosted, j.ResultPosted,
		j.Transitioned, j.Settled, j.UpdatedAt, policy, j.Commit, nexusReceiptText(j), j.Attempt, j.WebhookSubscriptionID, j.JobID)
	if err != nil {
		return fmt.Errorf("update nexus job: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: nexus job %q", domain.ErrNotFound, j.JobID)
	}
	return nil
}

func scanNexusJob(r rowScanner) (*domain.NexusJob, error) {
	var j domain.NexusJob
	var spec, arts, policy, receipt string
	if err := r.Scan(&j.JobID, &j.WorkItemID, &j.InstanceID, &j.Seq, &j.WaitStepID, &j.OnSuccess, &j.OnFailure,
		&j.Build, &spec, &j.State, &j.Error, &j.WebURL, &arts, &j.ArtifactsKnown, &j.ArtifactsPosted,
		&j.ResultPosted, &j.Transitioned, &j.Settled, &j.CreatedAt, &j.UpdatedAt, &policy, &j.Commit, &receipt, &j.Owner, &j.OwnerKind, &j.WorkerRun,
		&j.Profile, &j.IdempotencyKey, &j.RequestHash, &j.NexusURL, &j.HiveProjectID, &j.Attempt, &j.SpawnAttemptID, &j.WebhookSubscriptionID); err != nil {
		return nil, err
	}
	if spec != "" {
		j.Spec = json.RawMessage(spec)
	}
	if arts != "" {
		if err := json.Unmarshal([]byte(arts), &j.Artifacts); err != nil {
			return nil, fmt.Errorf("decode artifacts of nexus job %q: %w", j.JobID, err)
		}
	}
	if policy != "" {
		j.ArtifactPolicy = &domain.NexusArtifactPolicy{}
		if err := json.Unmarshal([]byte(policy), j.ArtifactPolicy); err != nil {
			return nil, fmt.Errorf("decode artifact policy of nexus job %q: %w", j.JobID, err)
		}
	}
	if receipt != "" {
		j.SinkReceipt = &domain.NexusSinkReceipt{}
		if err := json.Unmarshal([]byte(receipt), j.SinkReceipt); err != nil {
			return nil, fmt.Errorf("decode sink receipt of nexus job %q: %w", j.JobID, err)
		}
	}
	return &j, nil
}

func (s *Store) GetNexusJob(ctx context.Context, jobID string) (*domain.NexusJob, error) {
	j, err := scanNexusJob(s.db.QueryRowContext(ctx, `SELECT `+nexusJobColumns+` FROM nexus_jobs WHERE job_id = $1`, jobID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: nexus job %q", domain.ErrNotFound, jobID)
	}
	if err != nil {
		return nil, fmt.Errorf("get nexus job: %w", err)
	}
	return j, nil
}

func (s *Store) listNexusJobs(ctx context.Context, where string, args ...any) ([]*domain.NexusJob, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+nexusJobColumns+` FROM nexus_jobs WHERE `+where+` ORDER BY created_at, seq`, args...)
	if err != nil {
		return nil, fmt.Errorf("list nexus jobs: %w", err)
	}
	defer rows.Close()
	var out []*domain.NexusJob
	for rows.Next() {
		j, err := scanNexusJob(rows)
		if err != nil {
			return nil, fmt.Errorf("list nexus jobs: %w", err)
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

func (s *Store) ListNexusJobsByWorkItem(ctx context.Context, workItemID string) ([]*domain.NexusJob, error) {
	return s.listNexusJobs(ctx, `work_item_id = $1 AND worker_run = FALSE`, workItemID)
}

func (s *Store) ListWorkerNexusJobs(ctx context.Context, workItemID string) ([]*domain.NexusJob, error) {
	return s.listNexusJobs(ctx, `work_item_id = $1 AND worker_run = TRUE`, workItemID)
}

func (s *Store) GetWorkerNexusJobByKey(ctx context.Context, workItemID, key string) (*domain.NexusJob, error) {
	jobs, err := s.listNexusJobs(ctx, `work_item_id = $1 AND idempotency_key = $2 AND idempotency_key <> '' AND worker_run = TRUE`, workItemID, key)
	if err != nil {
		return nil, err
	}
	if len(jobs) == 0 {
		return nil, fmt.Errorf("%w: work item %q has no job with this idempotency key", domain.ErrNotFound, workItemID)
	}
	return jobs[0], nil
}

func (s *Store) NextNexusJobSeq(ctx context.Context, workItemID string) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) + 1 FROM nexus_jobs WHERE work_item_id = $1`, workItemID).Scan(&n); err != nil {
		return 0, fmt.Errorf("next nexus job number: %w", err)
	}
	return n, nil
}

func (s *Store) ListUnsettledNexusJobs(ctx context.Context) ([]*domain.NexusJob, error) {
	return s.listNexusJobs(ctx, `settled = FALSE`)
}

func (s *Store) CountNexusJobs(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM nexus_jobs`).Scan(&n); err != nil {
		return 0, fmt.Errorf("count nexus jobs: %w", err)
	}
	return n, nil
}

func (s *Store) RecordNexusWebhookEvent(ctx context.Context, subscriptionID, webhookID, eventType string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO nexus_webhook_events (subscription_id, webhook_id, event_type, received_at)
		VALUES ($1, $2, $3, $4) ON CONFLICT (subscription_id, webhook_id) DO NOTHING`,
		subscriptionID, webhookID, eventType, domain.NormalizeTimestamp(time.Now()))
	if err != nil {
		return fmt.Errorf("record nexus webhook event: %w", err)
	}
	return nil
}

func (s *Store) HasNexusWebhookEvent(ctx context.Context, subscriptionID, webhookID string) (bool, error) {
	var n int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM nexus_webhook_events WHERE subscription_id = $1 AND webhook_id = $2`,
		subscriptionID, webhookID).Scan(&n); err != nil {
		return false, fmt.Errorf("read nexus webhook event: %w", err)
	}
	return n > 0, nil
}

func (s *Store) LastNexusWebhookEvent(ctx context.Context, subscriptionID string) (string, error) {
	var id sql.NullString
	if err := s.db.QueryRowContext(ctx,
		`SELECT MAX(webhook_id) FROM nexus_webhook_events WHERE subscription_id = $1`, subscriptionID).Scan(&id); err != nil {
		return "", fmt.Errorf("read last nexus webhook event: %w", err)
	}
	return id.String, nil
}
