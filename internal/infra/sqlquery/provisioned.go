// SPDX-License-Identifier: Apache-2.0
package sqlquery

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Provisioning implements domain.ProvisionedStore for both backends.
type Provisioning struct {
	DB       *sql.DB
	Postgres bool
	// The backend's own inserts, which also pick the key.
	InsertProject  func(ctx context.Context, tx *sql.Tx, p *domain.Project) error
	InsertInstance func(ctx context.Context, tx *sql.Tx, i *domain.WorkflowInstance) error
}

type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// q numbers the placeholders of a query for Postgres.
func (p Provisioning) q(query string) string {
	if !p.Postgres {
		return query
	}
	var b strings.Builder
	n := 0
	for _, r := range query {
		if r == '?' {
			n++
			b.WriteString("$" + strconv.Itoa(n))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (p Provisioning) exec(ctx context.Context, tx *sql.Tx, query string, args ...any) error {
	if _, err := tx.ExecContext(ctx, p.q(query), args...); err != nil {
		if s := err.Error(); strings.Contains(s, "UNIQUE constraint failed") || strings.Contains(s, "SQLSTATE 23505") {
			return fmt.Errorf("%w: the project is already set up", domain.ErrAlreadyExists)
		}
		return fmt.Errorf("provisioning: %w", err)
	}
	return nil
}

// begin starts a transaction in which key is this call's alone. SQLite has one
// writer at a time anyway.
func (p Provisioning) begin(ctx context.Context, key domain.ProvisioningKey) (*sql.Tx, error) {
	tx, err := p.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	if p.Postgres {
		name, _ := json.Marshal(key)
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 68))`, string(name)); err != nil {
			tx.Rollback()
			return nil, fmt.Errorf("lock provisioning key: %w", err)
		}
	}
	return tx, nil
}

// forUpdate locks the rows of a SELECT in Postgres.
func (p Provisioning) forUpdate() string {
	if p.Postgres {
		return " FOR UPDATE"
	}
	return ""
}

func (p Provisioning) Operation(ctx context.Context, key domain.ProvisioningKey) (*domain.ProvisioningOperation, error) {
	return p.operation(ctx, p.DB, key)
}

func (p Provisioning) operation(ctx context.Context, db queryer, k domain.ProvisioningKey) (*domain.ProvisioningOperation, error) {
	var op domain.ProvisioningOperation
	err := db.QueryRowContext(ctx, p.q(`SELECT request_hash, resource_id, revision, response FROM provisioning_operations
		WHERE caller = ? AND actor_issuer = ? AND actor_subject = ? AND team_id = ? AND operation = ? AND idempotency_key = ?`),
		k.Caller, k.ActorIssuer, k.ActorSubject, k.TeamID, k.Operation, k.Key).Scan(&op.RequestHash, &op.ResourceID, &op.Revision, &op.Response)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: provisioning operation", domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("read provisioning operation: %w", err)
	}
	return &op, nil
}

func (p Provisioning) record(ctx context.Context, tx *sql.Tx, k domain.ProvisioningKey, op *domain.ProvisioningOperation) error {
	return p.exec(ctx, tx, `INSERT INTO provisioning_operations
		(caller, actor_issuer, actor_subject, team_id, operation, idempotency_key, request_hash, resource_id, revision, response)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		k.Caller, k.ActorIssuer, k.ActorSubject, k.TeamID, k.Operation, k.Key, op.RequestHash, op.ResourceID, op.Revision, op.Response)
}

// Create implements ProvisionResource.
func (p Provisioning) Create(ctx context.Context, in *domain.ProvisionInput) (*domain.ProvisioningOperation, bool, error) {
	tx, err := p.begin(ctx, in.Key)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	switch op, err := p.operation(ctx, tx, in.Key); {
	case err == nil && op.RequestHash != in.RequestHash:
		return nil, false, domain.ErrProvisioningKeyUsed
	case err == nil:
		return op, false, nil
	case !errors.Is(err, domain.ErrNotFound):
		return nil, false, err
	}

	kind, id := domain.ProvisionedProject, ""
	if in.Instance != nil {
		kind, id = domain.ProvisionedInstance, in.Instance.ID
	} else {
		id = in.Project.ID
	}
	// Before the resource: the triggers look at it.
	if err := p.exec(ctx, tx, `INSERT INTO provisioned_resources
		(kind, id, hive_project_id, team_id, caller, run_id, revision, held_auto_start, runtime) VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?)`,
		string(kind), id, in.HiveProjectID, in.Key.TeamID, in.Key.Caller, in.RunID, in.HeldAutoStart, in.Runtime); err != nil {
		return nil, false, err
	}
	if in.Instance != nil {
		err = p.InsertInstance(ctx, tx, in.Instance)
	} else {
		err = p.InsertProject(ctx, tx, in.Project)
	}
	if err != nil {
		return nil, false, err
	}
	if in.MergePolicy != 0 {
		if err := p.exec(ctx, tx, `INSERT INTO instance_merge_policies (instance_id, revision, merge_policy) VALUES (?, 1, ?)`, id, in.MergePolicy); err != nil {
			return nil, false, err
		}
	}
	if in.PublicationPolicy != "" {
		if err := p.exec(ctx, tx, `INSERT INTO instance_publication_policies (instance_id, revision, policy) VALUES (?, 1, ?)`, id, in.PublicationPolicy); err != nil {
			return nil, false, err
		}
	}
	// What belongs to the creation is no change.
	if err := p.exec(ctx, tx, `UPDATE provisioned_resources SET revision = 1 WHERE kind = ? AND id = ?`, string(kind), id); err != nil {
		return nil, false, err
	}
	op := &domain.ProvisioningOperation{RequestHash: in.RequestHash, ResourceID: id, Revision: 1}
	if op.Response, err = in.Respond(); err != nil {
		return nil, false, err
	}
	if err := p.record(ctx, tx, in.Key, op); err != nil {
		return nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, fmt.Errorf("commit provisioning: %w", err)
	}
	return op, true, nil
}

// Delete implements DeleteProvisioned.
func (p Provisioning) Delete(ctx context.Context, in domain.ConditionalDelete) (bool, error) {
	tx, err := p.begin(ctx, in.Key)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	repeat, err := p.operation(ctx, tx, in.Key)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return false, err
	}
	if repeat != nil && repeat.RequestHash != in.RequestHash {
		return false, domain.ErrProvisioningKeyUsed
	}

	createKey := in.Key
	createKey.Operation, createKey.Key = in.CreateOperation, in.CreateKey
	created, err := p.operation(ctx, tx, createKey)
	if errors.Is(err, domain.ErrNotFound) || err == nil && created.ResourceID != in.ResourceID {
		return false, domain.ErrProvisionedChanged
	}
	if err != nil {
		return false, err
	}

	// Lock the resource before its provisioning row, the order in which every
	// other write takes them. New work items, instances and bots need a lock on
	// the resource, so they wait and then find it gone.
	table := "projects"
	if in.Kind == domain.ProvisionedInstance {
		table = "workflow_instances"
	}
	var id string
	err = tx.QueryRowContext(ctx, p.q(`SELECT id FROM `+table+` WHERE id = ?`+p.forUpdate()), in.ResourceID).Scan(&id)
	gone := errors.Is(err, sql.ErrNoRows)
	if err != nil && !gone {
		return false, fmt.Errorf("lock provisioned resource: %w", err)
	}
	if created.Revision != in.Revision {
		return false, domain.ErrProvisionedChanged
	}
	if !gone {
		if err := p.removeUnused(ctx, tx, in); err != nil {
			return false, err
		}
	}
	if repeat == nil {
		if err := p.record(ctx, tx, in.Key, &domain.ProvisioningOperation{RequestHash: in.RequestHash, ResourceID: in.ResourceID, Revision: in.Revision}); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit conditional delete: %w", err)
	}
	return gone, nil
}

func (p Provisioning) removeUnused(ctx context.Context, tx *sql.Tx, in domain.ConditionalDelete) error {
	kind := string(in.Kind)
	var revision int64
	var used bool
	err := tx.QueryRowContext(ctx, p.q(`SELECT revision, used FROM provisioned_resources WHERE kind = ? AND id = ?`+p.forUpdate()), kind, in.ResourceID).Scan(&revision, &used)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return domain.ErrProvisionedChanged
	case err != nil:
		return fmt.Errorf("read provisioned resource: %w", err)
	case revision != in.Revision:
		return domain.ErrProvisionedChanged
	case used:
		return domain.ErrProvisionedUsed
	}
	if in.Kind == domain.ProvisionedProject {
		// Instances of the same run leave no mark while they exist.
		var n int
		if err := tx.QueryRowContext(ctx, p.q(`SELECT COUNT(*) FROM workflow_instances WHERE project_id = ?`), in.ResourceID).Scan(&n); err != nil {
			return fmt.Errorf("count instances: %w", err)
		}
		if n > 0 {
			return domain.ErrProvisionedUsed
		}
	}
	// First, so that the trigger doesn't take the removal of an instance for a
	// use of its project.
	if err := p.exec(ctx, tx, `DELETE FROM provisioned_resources WHERE kind = ? AND id = ?`, kind, in.ResourceID); err != nil {
		return err
	}
	if in.Kind == domain.ProvisionedInstance {
		err = p.exec(ctx, tx, `DELETE FROM workflow_instances WHERE id = ?`, in.ResourceID)
	} else {
		err = p.exec(ctx, tx, `DELETE FROM projects WHERE id = ?`, in.ResourceID)
	}
	if err != nil {
		return err
	}
	if err := p.exec(ctx, tx, `DELETE FROM config_deployments WHERE kind = ? AND object_id = ?`, kind, in.ResourceID); err != nil {
		return err
	}
	return p.exec(ctx, tx, `DELETE FROM worker_resource_owners WHERE owner_kind = ? AND owner_id = ?`, kind, in.ResourceID)
}

// Enable implements EnableProvisionedInstance.
func (p Provisioning) Enable(ctx context.Context, instanceID string) error {
	tx, err := p.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()
	var id, held string
	if err = tx.QueryRowContext(ctx, p.q(`SELECT id FROM workflow_instances WHERE id = ?`+p.forUpdate()), instanceID).Scan(&id); err == nil {
		err = tx.QueryRowContext(ctx, p.q(`SELECT held_auto_start FROM provisioned_resources WHERE kind = 'instance' AND id = ?`+p.forUpdate()), instanceID).Scan(&held)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: provisioned instance %q", domain.ErrNotFound, instanceID)
	}
	if err != nil {
		return fmt.Errorf("read provisioned instance: %w", err)
	}
	if held == "" {
		return nil
	}
	rows, err := tx.QueryContext(ctx, p.q(`SELECT id, config FROM integration_configs WHERE instance_id = ? AND LOWER(adapter_type) = 'runtime' ORDER BY id`), instanceID)
	if err != nil {
		return fmt.Errorf("read runtime config: %w", err)
	}
	configs := map[string]string{}
	for rows.Next() {
		var cfgID, raw string
		if err := rows.Scan(&cfgID, &raw); err != nil {
			rows.Close()
			return fmt.Errorf("read runtime config: %w", err)
		}
		configs[cfgID] = raw
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read runtime config: %w", err)
	}
	for cfgID, raw := range configs {
		cfg := map[string]json.RawMessage{}
		if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
			return fmt.Errorf("decode runtime config: %w", err)
		}
		if _, set := cfg["auto_start"]; set || cfg == nil {
			continue // somebody chose another one since
		}
		cfg["auto_start"] = json.RawMessage(held)
		out, err := json.Marshal(cfg)
		if err != nil {
			return fmt.Errorf("encode runtime config: %w", err)
		}
		if err := p.exec(ctx, tx, `UPDATE integration_configs SET config = ? WHERE id = ?`, string(out), cfgID); err != nil {
			return err
		}
	}
	if err := p.exec(ctx, tx, `UPDATE provisioned_resources SET held_auto_start = '' WHERE kind = 'instance' AND id = ?`, instanceID); err != nil {
		return err
	}
	return tx.Commit()
}

// HiveProjectOf implements domain.ProvisionedStore.
func (p Provisioning) HiveProjectOf(ctx context.Context, projectID string) (string, error) {
	var id string
	err := p.DB.QueryRowContext(ctx, p.q(`SELECT hive_project_id FROM provisioned_resources WHERE kind = 'project' AND id = ?`), projectID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}
