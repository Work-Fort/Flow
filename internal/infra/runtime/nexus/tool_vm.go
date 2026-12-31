// SPDX-License-Identifier: Apache-2.0
package nexus

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	nexusv1 "github.com/Work-Fort/Proto/gen/go/workfort/nexus/v1"
	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

var _ domain.ToolVMLauncher = (*Driver)(nil)

const (
	// toolVMAttemptLabel holds domain.ToolVMAttemptKey.
	toolVMAttemptLabel = "flow.tool-attempt"
	// The empty drive for the checkout, at the path where a worker has its own.
	toolScratchMount       = "/workspace"
	defaultToolScratchSize = "20G"
)

// toolVMNames returns the names of a work item's tool VM and scratch drive.
func toolVMNames(workItemID string) (vm, scratch string) {
	return nexusName("tool-" + workItemID), nexusName("tls-" + workItemID)
}

func vmPath(id string) string { return "/v1/vms/" + url.PathEscape(id) }

// toolVMError marks err as an outage if Nexus gave no answer.
func toolVMError(what string, err error) error {
	var te transportError
	if errors.As(err, &te) {
		return fmt.Errorf("%s: %w: %w", what, err, domain.ErrRuntimeUnavailable)
	}
	return fmt.Errorf("%s: %w", what, err)
}

// EnsureToolVM implements domain.ToolVMLauncher. Every step can be repeated, so a
// call goes on where a failed one stopped. What a failed call leaves is removed
// with the worker.
func (d *Driver) EnsureToolVM(ctx context.Context, spec domain.ToolVMSpec) (*domain.ToolVMGrant, error) {
	if strings.TrimSpace(spec.WorkItemID) == "" || spec.AttemptID == "" || strings.TrimSpace(spec.NodeURL) == "" || strings.TrimSpace(spec.Image) == "" {
		return nil, fmt.Errorf("a tool VM needs a work item, attempt, node and image: %w", domain.ErrValidation)
	}
	nodes, err := d.workerCandidates(spec.NodeURL)
	if err != nil {
		return nil, err
	}
	node := nodes[0]
	vmName, scratchName := toolVMNames(spec.WorkItemID)
	key := domain.ToolVMAttemptKey(spec.AttemptID)

	vm := new(nexusv1.Vm)
	err = d.getJSONOn(ctx, node, vmPath(vmName), vm)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		vm = nil
	case err != nil:
		return nil, toolVMError("look up the tool VM", err)
	case vm.GetLabels()[toolVMAttemptLabel] != key:
		if _, err := d.RemoveToolVM(ctx, spec.WorkItemID, node); err != nil {
			return nil, fmt.Errorf("remove the tool VM of an earlier attempt: %w", err)
		}
		vm = nil
	}

	var dependency *driveInfo
	if ref := strings.TrimSpace(spec.DependencyDrive); ref != "" {
		drive, err := d.secretsSource(ctx, node, spec.Resources, ref) // the exact drive, if it is allowed
		if err != nil {
			return nil, toolVMError("dependency drive", err)
		}
		dependency = &drive
	}

	var grant *nexusv1.ExecTokenGrant // only from the create itself
	if vm == nil {
		if vm, grant, err = d.createToolVM(ctx, node, vmName, scratchName, key, spec); err != nil {
			return nil, err
		}
	}
	if grant == nil {
		if err := d.deleteOn(ctx, node, vmPath(vm.GetId())+"/exec-tokens"); err != nil {
			return nil, toolVMError("revoke the tool VM's earlier exec tokens", err)
		}
	}
	if vm.GetState() != domain.WorkerStateRunning {
		if err := d.attachToolDrive(ctx, node, scratchName, vm.GetId(), false); err != nil {
			return nil, toolVMError("attach the tool VM's scratch drive", err)
		}
		if dependency != nil {
			if err := d.attachToolDrive(ctx, node, dependency.ID, vm.GetId(), true); err != nil {
				return nil, toolVMError("attach the dependency drive", err)
			}
		}
		if err := d.postJSONOn(ctx, node, vmPath(vm.GetId())+"/start", nil, nil); err != nil {
			return nil, toolVMError("start the tool VM", err)
		}
	}
	if grant == nil {
		grant = new(nexusv1.ExecTokenGrant)
		if err := d.postJSONOn(ctx, node, vmPath(vm.GetId())+"/exec-tokens", &nexusv1.CreateExecTokenRequest{}, grant); err != nil {
			return nil, toolVMError("mint the tool VM's exec token", err)
		}
	}
	expires, err := time.Parse(time.RFC3339Nano, grant.GetExpiresAt())
	if err != nil || grant.GetToken() == "" || grant.GetVmId() != vm.GetId() {
		return nil, fmt.Errorf("nexus returned no usable exec token for tool VM %s: %w", vm.GetId(), domain.ErrRuntimeUnavailable) // never the answer itself
	}
	return &domain.ToolVMGrant{
		ToolVM: domain.ToolVM{VMID: vm.GetId(), VMName: vmName, Node: node, State: domain.WorkerStateRunning},
		Token:  grant.GetToken(), ExpiresAt: expires.UTC(),
	}, nil
}

// createToolVM creates the scratch drive and the VM, both keyed by the attempt, so
// that a repeat can't make a second one. The grant is nil if an earlier call made
// the VM, whose answer was lost.
func (d *Driver) createToolVM(ctx context.Context, node, vmName, scratchName, key string, spec domain.ToolVMSpec) (*nexusv1.Vm, *nexusv1.ExecTokenGrant, error) {
	idempotencyKey := "flow-tool-vm-" + key
	drive := &nexusv1.CreateDriveRequest{
		Name: scratchName, Size: cmp.Or(spec.RootSize, defaultToolScratchSize), MountPath: toolScratchMount, IdempotencyKey: idempotencyKey,
	}
	err := d.postJSONOn(ctx, node, "/v1/keyed/drives", drive, new(nexusv1.CreateDriveResponse))
	if errors.Is(err, domain.ErrInvalidState) { // the name is taken: by an earlier attempt's, as no VM is left
		if derr := d.deleteOn(ctx, node, "/v1/drives/"+scratchName); derr != nil && !errors.Is(derr, domain.ErrNotFound) {
			return nil, nil, toolVMError("remove an earlier scratch drive", derr)
		}
		err = d.postJSONOn(ctx, node, "/v1/keyed/drives", drive, new(nexusv1.CreateDriveResponse))
	}
	if err != nil {
		return nil, nil, toolVMError("create the tool VM's scratch drive", err)
	}

	var made nexusv1.CreateVmResponse
	if err := d.postJSONOn(ctx, node, "/v1/keyed/vms", &nexusv1.CreateVmRequest{
		Name: vmName, Image: spec.Image, User: spec.User, NetworkId: spec.NetworkID, RootSize: spec.RootSize,
		Cores: int32(spec.Cores), MemoryMib: int32(spec.MemoryMiB), MaxDurationSec: int32(spec.MaxDurationSec), StoppedTtlSec: int32(spec.StoppedTTLSec),
		Labels: map[string]string{
			domain.NexusLabelItem: spec.WorkItemID, domain.NexusLabelInstance: spec.InstanceID, toolVMAttemptLabel: key,
		},
		IdempotencyKey: idempotencyKey, ExecToken: true,
	}, &made); err != nil {
		return nil, nil, toolVMError("create the tool VM", err)
	}
	id := made.GetVm().GetId()
	if id == "" {
		return nil, nil, fmt.Errorf("create the tool VM: nexus returned no id: %w", domain.ErrRuntimeUnavailable)
	}
	if made.GetExecToken() != nil {
		return made.GetVm(), made.GetExecToken(), nil
	}
	// A replay describes the VM as it was created.
	vm := new(nexusv1.Vm)
	if err := d.getJSONOn(ctx, node, vmPath(id), vm); errors.Is(err, domain.ErrNotFound) {
		return nil, nil, fmt.Errorf("the tool VM of this worker attempt was removed, and an attempt gets only one; restart the worker: %w", domain.ErrInvalidState)
	} else if err != nil {
		return nil, nil, toolVMError("look up the tool VM", err)
	}
	return vm, nil, nil
}

// attachToolDrive attaches a drive to a VM that doesn't run, unless it is attached.
func (d *Driver) attachToolDrive(ctx context.Context, node, drive, vmID string, readOnly bool) error {
	var got nexusv1.Drive
	if err := d.getJSONOn(ctx, node, "/v1/drives/"+url.PathEscape(drive), &got); err != nil {
		return err
	}
	attached := got.GetVmId() == vmID && got.GetReadOnly() == readOnly ||
		slices.ContainsFunc(got.GetAttachments(), func(a *nexusv1.DriveAttachment) bool { return a.GetVmId() == vmID && a.GetReadOnly() == readOnly })
	if attached {
		return nil
	}
	return d.postJSONOn(ctx, node, "/v1/drives/"+url.PathEscape(drive)+"/attach", &nexusv1.AttachDriveRequest{VmId: vmID, ReadOnly: readOnly}, nil)
}

// InspectToolVM implements domain.ToolVMLauncher.
func (d *Driver) InspectToolVM(ctx context.Context, workItemID, nodeURL string) (*domain.ToolVM, error) {
	candidates, err := d.workerCandidates(nodeURL)
	if err != nil {
		return nil, err
	}
	name, _ := toolVMNames(workItemID)
	vm, node, err := d.findWorker(ctx, candidates, name)
	if err != nil {
		return nil, err
	}
	return &domain.ToolVM{VMID: vm.GetId(), VMName: name, Node: node, State: strings.ToLower(strings.TrimSpace(vm.GetState()))}, nil
}

// RemoveToolVM implements domain.ToolVMLauncher. A failed revocation doesn't keep
// the VM: deleting it ends its tokens too.
func (d *Driver) RemoveToolVM(ctx context.Context, workItemID, nodeURL string) (*domain.ToolVM, error) {
	if strings.TrimSpace(workItemID) == "" {
		return nil, fmt.Errorf("tool VM removal is missing the work item id: %w", domain.ErrValidation)
	}
	candidates, err := d.workerCandidates(nodeURL)
	if err != nil {
		return nil, err
	}
	name, scratch := toolVMNames(workItemID)
	var found *domain.ToolVM
	var errs []error
	for _, node := range candidates {
		vm := new(nexusv1.Vm)
		err := d.getJSONOn(ctx, node, vmPath(name), vm)
		if err != nil && !errors.Is(err, domain.ErrNotFound) {
			errs = append(errs, toolVMError(node+": look up tool VM "+name, err))
			continue
		}
		if err == nil {
			found = &domain.ToolVM{VMID: vm.GetId(), VMName: name, Node: node, State: strings.ToLower(strings.TrimSpace(vm.GetState()))}
			if err := d.deleteOn(ctx, node, vmPath(vm.GetId())+"/exec-tokens"); err != nil && !errors.Is(err, domain.ErrNotFound) {
				log.Warn("exec tokens of a tool VM not revoked; deleting it ends them", "work_item", workItemID, "node", node, "vm_id", vm.GetId(), "err", err)
			}
			if err := d.stopAndDeleteOn(ctx, node, vm.GetId(), &stopOptions{}); err != nil && !errors.Is(err, domain.ErrNotFound) {
				errs = append(errs, toolVMError(node+": delete tool VM "+name, err))
				continue // its drive is still attached
			}
		}
		if err := d.deleteOn(ctx, node, "/v1/drives/"+scratch); err != nil && !errors.Is(err, domain.ErrNotFound) {
			errs = append(errs, toolVMError(node+": delete drive "+scratch, err))
		}
	}
	return found, errors.Join(errs...)
}
