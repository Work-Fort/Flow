// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

func runtimeConfigs(config string) []domain.IntegrationConfig {
	return []domain.IntegrationConfig{{AdapterType: RuntimeAdapterType, Config: json.RawMessage(config)}}
}

func TestCheckInstanceRuntimeConfig_ToolVM(t *testing.T) {
	f := newResourceFixture(t, "")
	for _, tc := range []struct{ name, toolVM, refused string }{
		{"none", `null`, ""},
		{"all settings", `{"image":"img","dependency_drive":"deps","cores":2,"memory_mib":2048,"root_size":"10G","network_id":"strict","max_duration_sec":60,"stopped_ttl_sec":60,"user":"1000:1000"}`, ""},
		{"image's user", `{"image":"img"}`, ""},
		{"no image", `{"cores":1}`, "image is required"},
		{"shares", `{"image":"img","shares":["auth"]}`, "shares is not allowed"},
		{"empty shares", `{"image":"img","shares":[]}`, "shares is not allowed"},
		{"shares in capitals", `{"image":"img","Shares":["auth"]}`, "shares is not allowed"},
		{"secret files", `{"image":"img","secret_files":[{"name":"k"}]}`, "secret_files is not allowed"},
		{"unknown setting", `{"image":"img","allow_root":true}`, "allow_root"},
		{"root", `{"image":"img","user":"0"}`, "is root"},
		{"root, written differently", `{"image":"img","user":"00:1000"}`, "is root"},
		{"root group", `{"image":"img","user":"1000:0"}`, "is root"},
		{"root by name", `{"image":"img","user":"root"}`, "numeric"},
		{"negative", `{"image":"img","cores":-1}`, "cores"},
		{"too large", `{"image":"img","memory_mib":4294967296}`, "memory_mib"},
		{"no object", `"img"`, "want an object"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := f.svc.CheckInstanceRuntimeConfig(runtimeConfigs(`{"tool_vm":` + tc.toolVM + `}`))
			if tc.refused == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, domain.ErrValidation) || !strings.Contains(err.Error(), tc.refused) {
				t.Errorf("err = %v, want one about %q", err, tc.refused)
			}
		})
	}
}

// The dependency drive has to be the instance's own or its project's, by name or ID.
func TestCheckInstanceWorkerResources_ToolVMDrive(t *testing.T) {
	f := newResourceFixture(t, "")
	ctx := context.Background()
	for drive, project := range map[string]string{"a-state": "prj_a", "b-secrets": "prj_b"} {
		if _, err := f.svc.SetWorkerResourceOwners(ctx, domain.WorkerResourceRef{Kind: domain.WorkerResourceDrive, Name: drive},
			[]domain.WorkerResourceOwner{{Kind: domain.WorkerResourceOwnerProject, ID: project}}, "op"); err != nil {
			t.Fatal(err)
		}
	}
	for drive, allowed := range map[string]bool{"a-state": true, "id-a": true, "b-secrets": false, "id-b": false} {
		inst := resourceInstance("ins_a", "prj_a", `{"master_drive":"a-state","secrets_drive":"a-state","tool_vm":{"image":"img","dependency_drive":"`+drive+`"}}`, "")
		err := f.svc.CheckInstanceWorkerResources(ctx, inst, nil)
		if allowed && err != nil || !allowed && !errors.Is(err, domain.ErrPermissionDenied) {
			t.Errorf("drive %s: %v, want allowed = %v", drive, err, allowed)
		}
	}
}

// toolLauncher is an inspectingLauncher with tool VMs.
type toolLauncher struct {
	*inspectingLauncher
	vm        *domain.ToolVM
	specs     []domain.ToolVMSpec
	removed   []domain.ToolVMRef
	removeErr error
}

func (l *toolLauncher) EnsureToolVM(_ context.Context, spec domain.ToolVMSpec) (*domain.ToolVMGrant, error) {
	l.specs = append(l.specs, spec)
	l.vm = &domain.ToolVM{VMID: "tvm-1", VMName: "tool-wi-wk", DriveID: "drv-1", Node: spec.NodeURL, State: domain.WorkerStateRunning}
	if err := spec.Made(*l.vm); err != nil {
		return nil, err
	}
	return &domain.ToolVMGrant{ToolVM: *l.vm, Token: "nxe_secret", ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (l *toolLauncher) InspectToolVM(context.Context, string, string) (*domain.ToolVM, error) {
	if l.vm == nil {
		return nil, domain.ErrNotFound
	}
	return l.vm, nil
}

func (l *toolLauncher) HoldToolVM(context.Context, string, string, string, string) error { return nil }

func (l *toolLauncher) ReleaseToolVM(context.Context, domain.ToolVM) error { return nil }

func (l *toolLauncher) RemoveToolVM(_ context.Context, ref domain.ToolVMRef) (*domain.ToolVM, error) {
	l.removed = append(l.removed, ref)
	if l.removeErr != nil {
		return nil, l.removeErr
	}
	vm := l.vm
	l.vm = nil
	return vm, nil
}

// The audit log names the VM and never the token or the attempt. A tool VM that
// can't be removed keeps the teardown open, which tries again.
func TestToolVM_AuditAndRemovalRetry(t *testing.T) {
	f := newWorkerFixture(t, `{"node_url":"http://n1","worker_identity":"app-dev","tool_vm":{"image":"img"}}`, `{"combine_repo":"flow"}`, false)
	l := &toolLauncher{inspectingLauncher: newInspectingLauncher()}
	f.svc.WithWorkers(l, WorkerDefaults{Image: "img", WorkerSizing: domain.WorkerSizing{MaxDurationSec: 7200}})
	f.svc.workers.sync = true
	ctx := context.Background()
	f.transition(t, "trn_df_start")
	cur, err := f.svc.CurrentHoldAttempt(ctx, domain.HoldTargetWorker, "wkr_wi_wk")
	if err != nil || cur == nil {
		t.Fatalf("attempt = %v, %v", cur, err)
	}
	for range 2 {
		if _, err := f.svc.CreateWorkerToolVM(ctx, WorkerToolVMRequest{WorkItemID: "wi_wk", CallerIDs: []string{"app-dev"}, SpawnAttemptID: cur.SpawnAttemptID}); err != nil {
			t.Fatal(err)
		}
	}
	if l.specs[0].MaxDurationSec != 7200+420 || l.specs[0].NodeURL != "http://n1" {
		t.Errorf("spec = %+v", l.specs[0])
	}

	l.removeErr = errors.New("nexus http 500")
	if _, err := f.svc.StopItemWorker(ctx, "wi_wk", "alice"); err != nil {
		t.Fatal(err)
	}
	if f.teardownRecord(t) == nil || l.vm == nil {
		t.Fatal("the teardown ended although the tool VM is still there")
	}
	l.removeErr = nil
	f.svc.ReconcileWorkerTeardowns(ctx, true)
	if f.teardownRecord(t) != nil || l.vm != nil {
		t.Fatal("the retry left the teardown or the tool VM")
	}

	for _, ref := range l.removed {
		if ref.Recorded != (domain.ToolVMRecord{VMID: "tvm-1", DriveID: "drv-1"}) || ref.AttemptID != cur.SpawnAttemptID {
			t.Errorf("removal of %+v, want the recorded VM and drive of the attempt", ref)
		}
	}

	events, err := f.store.ListAuditEventsByWorkflow(ctx, "ins_wk")
	if err != nil {
		t.Fatal(err)
	}
	count := map[domain.AuditEventType]int{}
	for _, e := range events {
		count[e.Type]++
		payload := string(e.Payload)
		if strings.Contains(payload, "nxe_") {
			t.Errorf("%s has the token", e.Type)
		}
		switch e.Type {
		case domain.AuditEventWorkerToolVMCreated, domain.AuditEventWorkerToolVMRemoved:
			if !strings.Contains(payload, `"tvm-1"`) || strings.Contains(payload, cur.SpawnAttemptID) {
				t.Errorf("%s: %s", e.Type, payload)
			}
		}
	}
	if count[domain.AuditEventWorkerToolVMCreated] != 1 || count[domain.AuditEventWorkerToolVMRemoved] != 1 {
		t.Errorf("events = %v, want one creation and one removal", count)
	}
}
