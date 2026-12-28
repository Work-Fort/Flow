// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// cloningLauncher reports secrets clones like the Nexus launcher.
type cloningLauncher struct {
	*fakeLauncher
}

func (l *cloningLauncher) SpawnWorker(ctx context.Context, spec domain.WorkerSpec) (domain.WorkerHandle, error) {
	h, err := l.fakeLauncher.SpawnWorker(ctx, spec)
	if err == nil {
		h.SecretsDrive, h.SecretsSourceDriveID, h.SecretsCloneDriveID = "sec-"+spec.WorkItemID, "d_source", "d_clone"
	}
	return h, err
}

func (l *cloningLauncher) RemoveWorker(ctx context.Context, itemID, node string, _ bool) (*domain.SecretsClone, error) {
	err := l.TeardownWorker(ctx, itemID, node)
	return &domain.SecretsClone{Drive: "sec-" + itemID, DriveID: "d_clone", Node: "http://n1", Deleted: err == nil}, err
}

func newCloneFixture(t *testing.T) *workerFixture {
	t.Helper()
	f := newWorkerFixture(t, `{"node_url":"http://n1"}`, `{"combine_repo":"flow"}`, false)
	l := &cloningLauncher{fakeLauncher: f.launcher}
	f.svc.WithWorkers(l, f.svc.workers.defaults)
	f.svc.workers.sync = true
	return f
}

// wantAudit checks fields of the only event of a type; nil means absent.
func wantAudit(t *testing.T, f *workerFixture, typ domain.AuditEventType, want map[string]any) {
	t.Helper()
	evs, err := f.store.ListAuditEventsFiltered(context.Background(), domain.AuditFilter{EventType: string(typ)})
	if err != nil || len(evs) != 1 {
		t.Fatalf("%s: %d events, %v", typ, len(evs), err)
	}
	var p map[string]any
	if err := json.Unmarshal(evs[0].Payload, &p); err != nil {
		t.Fatal(err)
	}
	for k, v := range want {
		if p[k] != v {
			t.Errorf("%s: %s = %v, want %v", typ, k, p[k], v)
		}
	}
	if typ != domain.AuditEventWorkerTornDown && typ != domain.AuditEventWorkerTeardownFailed && typ != domain.AuditEventWorkerTeardownWedged {
		if id, _ := p["worker_run_id"].(string); id == "" {
			t.Errorf("%s: no worker_run_id", typ)
		}
	}
}

func TestSecretsClone_AuditedOverAWorkersLife(t *testing.T) {
	for _, end := range []string{"trn_df_review", "stop"} {
		t.Run(end, func(t *testing.T) {
			f := newCloneFixture(t)
			f.transition(t, "trn_df_start")
			wantAudit(t, f, domain.AuditEventWorkerSpawned, map[string]any{
				"work_item_id": "wi_wk", "node": "http://n1", "vm_name": "worker-wi_wk", "vm_id": "vm-1",
				"secrets_source_drive": "flow-secrets", "secrets_source_drive_id": "d_source",
				"secrets_clone_drive": "sec-wi_wk", "secrets_clone_drive_id": "d_clone",
			})
			if end == "stop" {
				if _, err := f.svc.StopItemWorker(context.Background(), "wi_wk", "alice"); err != nil {
					t.Fatal(err)
				}
			} else {
				f.transition(t, end)
			}
			wantAudit(t, f, domain.AuditEventWorkerTornDown, map[string]any{
				"work_item_id": "wi_wk", "node": "http://n1", "secrets_clone_drive": "sec-wi_wk", "secrets_clone_drive_id": "d_clone", "secrets_clone_deleted": true,
			})
		})
	}
}

func TestSecretsClone_FailedTeardownIsAudited(t *testing.T) {
	f := newCloneFixture(t)
	f.svc.workers.retryDelays = []time.Duration{}
	f.transition(t, "trn_df_start")
	f.launcher.teardownErrs = []error{errors.New("nexus http 500")}
	f.transition(t, "trn_df_review")
	for _, typ := range []domain.AuditEventType{domain.AuditEventWorkerTeardownFailed, domain.AuditEventWorkerTeardownWedged} {
		wantAudit(t, f, typ, map[string]any{
			"node": "http://n1", "secrets_clone_drive": "sec-wi_wk", "secrets_clone_drive_id": "d_clone", "secrets_clone_deleted": false,
		})
	}
}

func TestSecretsClone_FailedStartIsAudited(t *testing.T) {
	clone := domain.SecretsClone{SourceDriveID: "d_source", Drive: "sec-wi_wk", DriveID: "d_clone", Node: "http://n1", VMName: "worker-wi_wk", VMID: "vm-1", Deleted: true}
	left := clone
	left.Node, left.Deleted = "http://n0", false
	for name, clones := range map[string][]domain.SecretsClone{"deleted": {clone}, "one is left": {left, clone}} {
		t.Run(name, func(t *testing.T) {
			f := newCloneFixture(t)
			f.launcher.spawnErr = &domain.WorkerSpawnError{Clones: clones, Err: errors.New("start worker vm: boom")}
			f.transition(t, "trn_df_start")
			wantAudit(t, f, domain.AuditEventWorkerSpawnFailed, map[string]any{
				"error": "start worker vm: boom", "secrets_source_drive": "flow-secrets", "secrets_source_drive_id": "d_source",
				"secrets_clone_drive": "sec-wi_wk", "secrets_clone_drive_id": "d_clone", "vm_id": "vm-1",
				"node": clones[0].Node, "secrets_clone_deleted": clones[0].Deleted,
			})
		})
	}

	f := newCloneFixture(t)
	f.launcher.spawnErr = errors.New("secrets drive: not found")
	f.transition(t, "trn_df_start")
	wantAudit(t, f, domain.AuditEventWorkerSpawnFailed, map[string]any{"secrets_clone_drive": nil, "secrets_clone_deleted": nil})

	// A start that waits for a slot has cloned and rolled back too.
	f = newCloneFixture(t)
	f.launcher.spawnErr = &domain.WorkerSpawnError{Clones: []domain.SecretsClone{clone}, Err: &domain.WorkerCapacityError{Nodes: []string{"http://n1"}, Err: domain.ErrWorkerCapacity}}
	f.transition(t, "trn_df_start")
	evs, err := f.store.ListAuditEventsFiltered(context.Background(), domain.AuditFilter{EventType: string(domain.AuditEventWorkerSpawnQueued)})
	var p map[string]any
	if err != nil || len(evs) != 1 || json.Unmarshal(evs[0].Payload, &p) != nil || p["secrets_clone_drive_id"] != "d_clone" || p["secrets_clone_deleted"] != true {
		t.Errorf("queued: %v, %v", p, err)
	}
}
