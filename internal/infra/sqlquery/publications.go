// SPDX-License-Identifier: Apache-2.0
package sqlquery

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/provisioning"
)

// Publications implements domain.PublicationStore for both backends.
type Publications struct {
	db *sql.DB
	// bind turns the ? placeholders into those of the backend.
	bind func(string) string
}

// NewPublications returns the store on db. dollar selects $1 placeholders.
func NewPublications(db *sql.DB, dollar bool) *Publications {
	bind := func(q string) string { return q }
	if dollar {
		bind = dollarBind
	}
	return &Publications{db: db, bind: bind}
}

// dollarBind numbers the placeholders of q, which has no ? in a literal.
func dollarBind(q string) string {
	var b strings.Builder
	n := 0
	for _, r := range q {
		if r != '?' {
			b.WriteRune(r)
			continue
		}
		n++
		b.WriteString("$" + strconv.Itoa(n))
	}
	return b.String()
}

type pubQueryer interface {
	QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row
	ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error)
}

func (s *Publications) row(ctx context.Context, db pubQueryer, q string, args ...any) *sql.Row {
	return db.QueryRowContext(ctx, s.bind(q), args...)
}

func (s *Publications) exec(ctx context.Context, db pubQueryer, q string, args ...any) (int64, error) {
	res, err := db.ExecContext(ctx, s.bind(q), args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// locked runs fn in a transaction that is alone with the policies of instanceID.
// The first statement is a write, so that SQLite takes its lock at once too.
func (s *Publications) locked(ctx context.Context, instanceID string, fn func(tx *sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	n, err := s.exec(ctx, tx, `UPDATE workflow_instances SET id = id WHERE id = ?`, instanceID)
	if err != nil {
		return fmt.Errorf("lock instance: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("%w: instance %s", domain.ErrNotFound, instanceID)
	}
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

func stale(current int64) error {
	return provisioning.Errorf(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_POLICY_REVISION_STALE, "the policy changed; its revision is now %d", current)
}

// getPublication returns the policy and whether there is one.
func (s *Publications) getPublication(ctx context.Context, db pubQueryer, instanceID string) (*flowv1.PublicationPolicy, bool, error) {
	p := &flowv1.PublicationPolicy{}
	var rev int64
	var doc string
	err := s.row(ctx, db, `SELECT revision, policy FROM instance_publication_policies WHERE instance_id = ?`, instanceID).Scan(&rev, &doc)
	if errors.Is(err, sql.ErrNoRows) {
		p.ApprovalMode = flowv1.PublicationApprovalMode_PUBLICATION_APPROVAL_MODE_HUMAN_EACH_CHANGE
		return p, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("get publication policy: %w", err)
	}
	if err := wire.Unmarshal([]byte(doc), p); err != nil {
		return nil, false, fmt.Errorf("decode publication policy: %w", err)
	}
	p.Revision = rev
	if p.ApprovalMode == flowv1.PublicationApprovalMode_PUBLICATION_APPROVAL_MODE_UNSPECIFIED {
		p.ApprovalMode = flowv1.PublicationApprovalMode_PUBLICATION_APPROVAL_MODE_HUMAN_EACH_CHANGE
	}
	return p, true, nil
}

func (s *Publications) putPublication(ctx context.Context, db pubQueryer, instanceID string, p *flowv1.PublicationPolicy) error {
	doc, err := wire.Marshal(p)
	if err != nil {
		return fmt.Errorf("encode publication policy: %w", err)
	}
	_, err = s.exec(ctx, db, `INSERT INTO instance_publication_policies (instance_id, revision, policy) VALUES (?, ?, ?)
		ON CONFLICT (instance_id) DO UPDATE SET revision = excluded.revision, policy = excluded.policy`, instanceID, p.Revision, string(doc))
	if err != nil {
		return fmt.Errorf("store publication policy: %w", err)
	}
	return nil
}

func (s *Publications) getMerge(ctx context.Context, db pubQueryer, instanceID string) (*flowv1.InstanceMergePolicy, error) {
	var p flowv1.InstanceMergePolicy
	err := s.row(ctx, db, `SELECT revision, merge_policy FROM instance_merge_policies WHERE instance_id = ?`, instanceID).Scan(&p.Revision, &p.MergePolicy)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get merge policy: %w", err)
	}
	return &p, nil
}

// GetPublicationPolicy implements domain.PublicationStore.
func (s *Publications) GetPublicationPolicy(ctx context.Context, instanceID string) (*flowv1.PublicationPolicy, error) {
	p, _, err := s.getPublication(ctx, s.db, instanceID)
	return p, err
}

// GetMergePolicy implements domain.PublicationStore.
func (s *Publications) GetMergePolicy(ctx context.Context, instanceID string) (*flowv1.InstanceMergePolicy, error) {
	return s.getMerge(ctx, s.db, instanceID)
}

const errMergeDenied = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_MERGE_POLICY_DENIED

// SetPublicationPolicy implements domain.PublicationStore.
func (s *Publications) SetPublicationPolicy(ctx context.Context, instanceID string, expected int64, p *flowv1.PublicationPolicy) (*flowv1.PublicationPolicy, error) {
	next := proto.Clone(p).(*flowv1.PublicationPolicy)
	err := s.locked(ctx, instanceID, func(tx *sql.Tx) error {
		cur, _, err := s.getPublication(ctx, tx, instanceID)
		if err != nil {
			return err
		}
		if cur.Revision != expected {
			return stale(cur.Revision)
		}
		if next.GetTarget().GetForkRepoId() != "" {
			m, err := s.getMerge(ctx, tx, instanceID)
			if err != nil {
				return err
			}
			if m.GetMergePolicy() != commonv1.MergePolicy_MERGE_POLICY_UPSTREAM_ONLY {
				return provisioning.Errorf(errMergeDenied, "publishing to a fork needs the merge policy MERGE_POLICY_UPSTREAM_ONLY")
			}
		}
		if next.PublishGrantId != "" {
			var n int
			if err := s.row(ctx, tx, `SELECT COUNT(*) FROM publication_revocations WHERE grant_id = ?`, next.PublishGrantId).Scan(&n); err != nil {
				return fmt.Errorf("look for a revocation: %w", err)
			}
			if n > 0 {
				return provisioning.Errorf(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_CONSENT_MISSING, "this grant was revoked; make a new one")
			}
		} else {
			// Without a new grant the last revocation stays visible.
			next.ConsentRevokedAt, next.RevocationConfirmedAt = cur.ConsentRevokedAt, cur.RevocationConfirmedAt
		}
		next.Revision = cur.Revision + 1
		return s.putPublication(ctx, tx, instanceID, next)
	})
	if err != nil {
		return nil, err
	}
	return next, nil
}

// SetMergePolicy implements domain.PublicationStore.
func (s *Publications) SetMergePolicy(ctx context.Context, instanceID string, expected int64, p commonv1.MergePolicy) (*flowv1.InstanceMergePolicy, error) {
	next := &flowv1.InstanceMergePolicy{MergePolicy: p}
	err := s.locked(ctx, instanceID, func(tx *sql.Tx) error {
		cur, err := s.getMerge(ctx, tx, instanceID)
		if err != nil {
			return err
		}
		if cur.GetRevision() != expected {
			return stale(cur.GetRevision())
		}
		if p != commonv1.MergePolicy_MERGE_POLICY_UPSTREAM_ONLY {
			pub, _, err := s.getPublication(ctx, tx, instanceID)
			if err != nil {
				return err
			}
			if pub.GetTarget().GetForkRepoId() != "" {
				return provisioning.Errorf(errMergeDenied, "an instance that publishes to a fork keeps the merge policy MERGE_POLICY_UPSTREAM_ONLY")
			}
		}
		next.Revision = expected + 1
		_, err = s.exec(ctx, tx, `INSERT INTO instance_merge_policies (instance_id, revision, merge_policy) VALUES (?, ?, ?)
			ON CONFLICT (instance_id) DO UPDATE SET revision = excluded.revision, merge_policy = excluded.merge_policy`, instanceID, next.Revision, int32(p))
		if err != nil {
			return fmt.Errorf("store merge policy: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return next, nil
}

// RevokePublicationConsent implements domain.PublicationStore.
func (s *Publications) RevokePublicationConsent(ctx context.Context, r domain.PublicationRevocation) (*flowv1.PublicationPolicy, error) {
	var out *flowv1.PublicationPolicy
	err := s.locked(ctx, r.InstanceID, func(tx *sql.Tx) error {
		p, set, err := s.getPublication(ctx, tx, r.InstanceID)
		if err != nil {
			return err
		}
		out = p
		var n int
		if err := s.row(ctx, tx, `SELECT COUNT(*) FROM publication_revocations WHERE instance_id = ? AND idempotency_key = ?`, r.InstanceID, r.IdempotencyKey).Scan(&n); err != nil {
			return fmt.Errorf("look for a revocation: %w", err)
		}
		lead := p.ApprovalMode == flowv1.PublicationApprovalMode_PUBLICATION_APPROVAL_MODE_LEAD_REVIEWED
		if n > 0 || !set || p.ConsentRevokedAt != nil || !lead && p.PublishGrantId == "" {
			return nil // a replay, or there is nothing to revoke
		}
		p.Revision++
		p.ApprovalMode = flowv1.PublicationApprovalMode_PUBLICATION_APPROVAL_MODE_HUMAN_EACH_CHANGE
		p.ConsentRevokedAt = timestamppb.New(r.AcceptedAt)
		p.RevocationConfirmedAt = nil
		if p.PublishGrantId == "" {
			p.RevocationConfirmedAt = p.ConsentRevokedAt // no grant to take rights from
		} else if _, err := s.exec(ctx, tx, `INSERT INTO publication_revocations
			(instance_id, idempotency_key, combine_key, grant_id, actor_issuer, actor_subject, team_id, repo_id, accepted_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, r.InstanceID, r.IdempotencyKey, r.CombineKey, p.PublishGrantId,
			r.ActorIssuer, r.ActorSubject, r.TeamID, r.RepoID, r.AcceptedAt.UnixMilli()); err != nil {
			return fmt.Errorf("store revocation: %w", err)
		}
		return s.putPublication(ctx, tx, r.InstanceID, p)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListPendingRevocations implements domain.PublicationStore.
func (s *Publications) ListPendingRevocations(ctx context.Context) ([]domain.PublicationRevocation, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT instance_id, idempotency_key, combine_key, grant_id, actor_issuer, actor_subject, team_id, repo_id, accepted_at
		FROM publication_revocations WHERE confirmed_at IS NULL ORDER BY accepted_at, instance_id, idempotency_key`)
	if err != nil {
		return nil, fmt.Errorf("list pending revocations: %w", err)
	}
	defer rows.Close()
	var out []domain.PublicationRevocation
	for rows.Next() {
		var r domain.PublicationRevocation
		var at int64
		if err := rows.Scan(&r.InstanceID, &r.IdempotencyKey, &r.CombineKey, &r.GrantID, &r.ActorIssuer, &r.ActorSubject, &r.TeamID, &r.RepoID, &at); err != nil {
			return nil, fmt.Errorf("scan revocation: %w", err)
		}
		r.AcceptedAt = time.UnixMilli(at).UTC()
		out = append(out, r)
	}
	return out, rows.Err()
}

// SetRevocationTarget implements domain.PublicationStore. What is known stays.
func (s *Publications) SetRevocationTarget(ctx context.Context, r domain.PublicationRevocation) error {
	_, err := s.exec(ctx, s.db, `UPDATE publication_revocations SET
			team_id = CASE WHEN team_id = '' THEN ? ELSE team_id END,
			repo_id = CASE WHEN repo_id = '' THEN ? ELSE repo_id END
		WHERE instance_id = ? AND idempotency_key = ?`, r.TeamID, r.RepoID, r.InstanceID, r.IdempotencyKey)
	if err != nil {
		return fmt.Errorf("store revocation target: %w", err)
	}
	return nil
}

// ConfirmRevocation implements domain.PublicationStore. The policy shows it only
// while it still names the revoked grant.
func (s *Publications) ConfirmRevocation(ctx context.Context, r domain.PublicationRevocation, at time.Time) error {
	confirm := func(db pubQueryer) error {
		if _, err := s.exec(ctx, db, `UPDATE publication_revocations SET confirmed_at = ?
			WHERE instance_id = ? AND idempotency_key = ? AND confirmed_at IS NULL`, at.UnixMilli(), r.InstanceID, r.IdempotencyKey); err != nil {
			return fmt.Errorf("confirm revocation: %w", err)
		}
		return nil
	}
	err := s.locked(ctx, r.InstanceID, func(tx *sql.Tx) error {
		if err := confirm(tx); err != nil {
			return err
		}
		p, _, err := s.getPublication(ctx, tx, r.InstanceID)
		if err != nil || p.ConsentRevokedAt == nil || p.RevocationConfirmedAt != nil ||
			p.PublishGrantId != "" && p.PublishGrantId != r.GrantID ||
			p.ConsentRevokedAt.AsTime().UnixMilli() != r.AcceptedAt.UnixMilli() {
			return err
		}
		p.RevocationConfirmedAt = timestamppb.New(at)
		return s.putPublication(ctx, tx, r.InstanceID, p)
	})
	if errors.Is(err, domain.ErrNotFound) { // the instance is gone
		return confirm(s.db)
	}
	return err
}

func (s *Publications) scanItem(row *sql.Row) (*flowv1.WorkItemPublication, int64, error) {
	var version int64
	var doc string
	err := row.Scan(&version, &doc)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, fmt.Errorf("%w: publication", domain.ErrNotFound)
	}
	if err != nil {
		return nil, 0, fmt.Errorf("get publication: %w", err)
	}
	p := &flowv1.WorkItemPublication{}
	if err := wire.Unmarshal([]byte(doc), p); err != nil {
		return nil, 0, fmt.Errorf("decode publication: %w", err)
	}
	return p, version, nil
}

// GetItemPublication implements domain.PublicationStore.
func (s *Publications) GetItemPublication(ctx context.Context, workItemID string) (*flowv1.WorkItemPublication, int64, error) {
	return s.scanItem(s.row(ctx, s.db, `SELECT version, publication FROM work_item_publications WHERE work_item_id = ?`, workItemID))
}

// FindItemPublication implements domain.PublicationStore.
func (s *Publications) FindItemPublication(ctx context.Context, provider, upstreamRepoID string, prNumber int64) (*flowv1.WorkItemPublication, int64, error) {
	return s.scanItem(s.row(ctx, s.db, `SELECT version, publication FROM work_item_publications
		WHERE provider = ? AND upstream_repo_id = ? AND pr_number = ?`, provider, upstreamRepoID, prNumber))
}

// PutItemPublication implements domain.PublicationStore.
func (s *Publications) PutItemPublication(ctx context.Context, p *flowv1.WorkItemPublication, version int64) error {
	doc, err := wire.Marshal(p)
	if err != nil {
		return fmt.Errorf("encode publication: %w", err)
	}
	var n int64
	if version == 0 {
		n, err = s.exec(ctx, s.db, `INSERT INTO work_item_publications (work_item_id, version, provider, upstream_repo_id, pr_number, publication)
			VALUES (?, 1, ?, ?, ?, ?) ON CONFLICT (work_item_id) DO NOTHING`, p.WorkItemId, p.Provider, p.UpstreamRepoId, p.PrNumber, string(doc))
	} else {
		n, err = s.exec(ctx, s.db, `UPDATE work_item_publications SET version = version + 1, provider = ?, upstream_repo_id = ?, pr_number = ?, publication = ?
			WHERE work_item_id = ? AND version = ?`, p.Provider, p.UpstreamRepoId, p.PrNumber, string(doc), p.WorkItemId, version)
	}
	if err != nil {
		return fmt.Errorf("store publication: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("%w: the publication of %s changed", domain.ErrStaleWrite, p.WorkItemId)
	}
	return nil
}

const publicationOperationColumns = `action_id, work_item_id, instance_id, kind, state, operation_id, request, detail, created_at, updated_at`

func scanPublicationOperation(row interface{ Scan(...any) error }) (*domain.PublicationOperation, error) {
	var op domain.PublicationOperation
	var created, updated int64
	err := row.Scan(&op.ActionID, &op.WorkItemID, &op.InstanceID, &op.Kind, &op.State, &op.OperationID, &op.Request, &op.Detail, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: publication operation", domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get publication operation: %w", err)
	}
	op.CreatedAt, op.UpdatedAt = time.UnixMilli(created).UTC(), time.UnixMilli(updated).UTC()
	return &op, nil
}

func (s *Publications) getOperation(ctx context.Context, db pubQueryer, actionID string) (*domain.PublicationOperation, error) {
	return scanPublicationOperation(s.row(ctx, db, `SELECT `+publicationOperationColumns+` FROM publication_operations WHERE action_id = ?`, actionID))
}

// GetPublicationOperation implements domain.PublicationStore.
func (s *Publications) GetPublicationOperation(ctx context.Context, actionID string) (*domain.PublicationOperation, error) {
	return s.getOperation(ctx, s.db, actionID)
}

// BeginPublicationOperation implements domain.PublicationStore.
func (s *Publications) BeginPublicationOperation(ctx context.Context, op domain.PublicationOperation, check domain.PublicationPolicyCheck) (*domain.PublicationOperation, bool, error) {
	var stored *domain.PublicationOperation
	created := false
	err := s.locked(ctx, op.InstanceID, func(tx *sql.Tx) error {
		old, err := s.getOperation(ctx, tx, op.ActionID)
		if err == nil {
			stored = old
			return nil
		}
		if !errors.Is(err, domain.ErrNotFound) {
			return err
		}
		pub, _, err := s.getPublication(ctx, tx, op.InstanceID)
		if err != nil {
			return err
		}
		merge, err := s.getMerge(ctx, tx, op.InstanceID)
		if err != nil {
			return err
		}
		if err := check(pub, merge); err != nil {
			return err
		}
		now := time.Now().UTC().Truncate(time.Millisecond)
		op.State, op.CreatedAt, op.UpdatedAt = domain.PublicationStarted, now, now
		if _, err := s.exec(ctx, tx, `INSERT INTO publication_operations (`+publicationOperationColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			op.ActionID, op.WorkItemID, op.InstanceID, op.Kind, op.State, op.OperationID, op.Request, op.Detail, now.UnixMilli(), now.UnixMilli()); err != nil {
			return fmt.Errorf("store publication operation: %w", err)
		}
		stored, created = &op, true
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return stored, created, nil
}

// UpdatePublicationOperation implements domain.PublicationStore. A settled
// operation stays as it is.
func (s *Publications) UpdatePublicationOperation(ctx context.Context, op domain.PublicationOperation) error {
	_, err := s.exec(ctx, s.db, `UPDATE publication_operations SET state = ?, operation_id = ?, detail = ?, updated_at = ?
		WHERE action_id = ? AND state IN ('started', 'unknown')`, op.State, op.OperationID, op.Detail, time.Now().UnixMilli(), op.ActionID)
	if err != nil {
		return fmt.Errorf("update publication operation: %w", err)
	}
	return nil
}

// ListUnsettledPublicationOperations implements domain.PublicationStore.
func (s *Publications) ListUnsettledPublicationOperations(ctx context.Context) ([]domain.PublicationOperation, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+publicationOperationColumns+` FROM publication_operations
		WHERE state IN ('started', 'unknown') ORDER BY created_at, action_id`)
	if err != nil {
		return nil, fmt.Errorf("list publication operations: %w", err)
	}
	defer rows.Close()
	var out []domain.PublicationOperation
	for rows.Next() {
		op, err := scanPublicationOperation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *op)
	}
	return out, rows.Err()
}
