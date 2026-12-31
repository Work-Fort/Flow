// SPDX-License-Identifier: Apache-2.0
package nexus

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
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
	// newResourceRevision is the revision that Nexus gives a new keyed resource. If
	// that ever changes, Nexus refuses the conditional delete.
	newResourceRevision = 1
)

// toolVMName returns the name of a work item's tool VM.
func toolVMName(workItemID string) string { return nexusName("tool-" + workItemID) }

// toolScratchName returns the name of an attempt's scratch drive. Each attempt has
// its own, so that a drive which is left never blocks the next one.
func toolScratchName(workItemID, attemptKey string) string {
	return nexusName("tls-" + workItemID + "-" + attemptKey)
}

// toolIdempotencyKey is the key of an attempt's keyed creates.
func toolIdempotencyKey(attemptKey string) string { return "flow-tool-vm-" + attemptKey }

// isToolVMOf reports whether Flow made vm as a tool VM of the item. The name alone
// doesn't tell: anyone may take it.
func isToolVMOf(vm *nexusv1.Vm, workItemID string) bool {
	return vm.GetLabels()[domain.NexusLabelItem] == workItemID && vm.GetLabels()[toolVMAttemptLabel] != ""
}

func toolVMOf(vm *nexusv1.Vm, node string) domain.ToolVM {
	return domain.ToolVM{
		VMID: vm.GetId(), VMName: vm.GetName(), Node: node, State: strings.ToLower(strings.TrimSpace(vm.GetState())),
		Held: vm.GetHold().GetHeld(), HoldID: vm.GetHold().GetHoldId(), HoldGeneration: vm.GetHold().GetGeneration(),
	}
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

// keyedCreateError explains a refused keyed create. A conflict says nothing about
// who owns the resource with the name, so nobody may delete that one because of it.
func keyedCreateError(what string, err error) error {
	why := ""
	switch provisioningCode(err) {
	case commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_RESOURCE_CHANGED:
		why = "it was removed, and an attempt gets only one; restart the worker"
	case commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_OUTCOME_UNKNOWN:
		why = "Nexus doesn't know if an earlier call made it; restart the worker"
	case commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_IDEMPOTENCY_CONFLICT:
		why = "tool_vm changed since this attempt's first call; restart the worker"
	case commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_RESOURCE_NAME_TAKEN:
		why = "its name belongs to another resource, which Flow leaves alone"
	default:
		return toolVMError(what, err)
	}
	return fmt.Errorf("%s: %s: %w", what, why, err)
}

// provisioningCode returns the code of a refused keyed call.
func provisioningCode(err error) commonv1.ProvisioningErrorCode {
	return commonv1.ProvisioningErrorCode(commonv1.ProvisioningErrorCode_value[problemCode(err)])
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
	vmName := toolVMName(spec.WorkItemID)
	key := domain.ToolVMAttemptKey(spec.AttemptID)

	vm := new(nexusv1.Vm)
	err = d.getJSONOn(ctx, node, vmPath(vmName), vm)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		vm = nil
	case err != nil:
		return nil, toolVMError("look up the tool VM", err)
	case !isToolVMOf(vm, spec.WorkItemID):
		return nil, fmt.Errorf("the VM %s on the worker's node is no tool VM of the item, so Flow leaves it alone: %w", vmName, domain.ErrInvalidState)
	case vm.GetLabels()[toolVMAttemptLabel] != key:
		old := domain.ToolVMRef{WorkItemID: spec.WorkItemID, NodeURL: node}
		if spec.Recorded.VMID == vm.GetId() {
			old.Recorded = spec.Recorded
		}
		if _, err := d.RemoveToolVM(ctx, old); err != nil {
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
	scratchID := ""
	if vm != nil && spec.Recorded.VMID == vm.GetId() {
		scratchID = spec.Recorded.DriveID
	}
	if scratchID == "" {
		if scratchID, err = d.createToolScratch(ctx, node, key, spec); err != nil {
			return nil, err
		}
	}
	if vm == nil {
		if vm, grant, err = d.createToolVM(ctx, node, vmName, key, spec); err != nil {
			return nil, err
		}
	}
	tool := toolVMOf(vm, node)
	tool.VMName, tool.DriveID = vmName, scratchID
	if spec.Made != nil {
		// Before the drive is attached: from then on, only its ID tells that it may go.
		if err := spec.Made(tool); err != nil {
			return nil, fmt.Errorf("record the tool VM: %w", err)
		}
	}
	if grant == nil {
		if err := d.deleteOn(ctx, node, vmPath(vm.GetId())+"/exec-tokens"); err != nil {
			return nil, toolVMError("revoke the tool VM's earlier exec tokens", err)
		}
	}
	if vm.GetState() != domain.WorkerStateRunning {
		if err := d.attachToolDrive(ctx, node, scratchID, vm.GetId(), false); err != nil {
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
	tool.State = domain.WorkerStateRunning
	return &domain.ToolVMGrant{ToolVM: tool, Token: grant.GetToken(), ExpiresAt: expires.UTC()}, nil
}

// createToolScratch creates the attempt's scratch drive, or finds the one that an
// earlier call made, and returns its ID. The attempt is its key, so that a repeat
// can't make a second one.
func (d *Driver) createToolScratch(ctx context.Context, node, key string, spec domain.ToolVMSpec) (string, error) {
	const what = "create the tool VM's scratch drive"
	var made nexusv1.CreateDriveResponse
	if err := d.postJSONOn(ctx, node, "/v1/keyed/drives", &nexusv1.CreateDriveRequest{
		Name: toolScratchName(spec.WorkItemID, key), Size: cmp.Or(spec.RootSize, defaultToolScratchSize), MountPath: toolScratchMount,
		IdempotencyKey: toolIdempotencyKey(key),
	}, &made); err != nil {
		return "", keyedCreateError(what, err)
	}
	if made.GetDrive().GetId() == "" {
		return "", fmt.Errorf("%s: nexus returned no id: %w", what, domain.ErrRuntimeUnavailable)
	}
	return made.GetDrive().GetId(), nil
}

// createToolVM creates the VM, keyed by the attempt like its drive. The grant is nil
// if an earlier call made the VM, whose answer was lost.
func (d *Driver) createToolVM(ctx context.Context, node, vmName, key string, spec domain.ToolVMSpec) (*nexusv1.Vm, *nexusv1.ExecTokenGrant, error) {
	var made nexusv1.CreateVmResponse
	if err := d.postJSONOn(ctx, node, "/v1/keyed/vms", &nexusv1.CreateVmRequest{
		Name: vmName, Image: spec.Image, User: spec.User, NetworkId: spec.NetworkID, RootSize: spec.RootSize,
		Cores: int32(spec.Cores), MemoryMib: int32(spec.MemoryMiB), MaxDurationSec: int32(spec.MaxDurationSec), StoppedTtlSec: int32(spec.StoppedTTLSec),
		Labels: map[string]string{
			domain.NexusLabelItem: spec.WorkItemID, domain.NexusLabelInstance: spec.InstanceID, toolVMAttemptLabel: key,
		},
		IdempotencyKey: toolIdempotencyKey(key), ExecToken: true,
	}, &made); err != nil {
		return nil, nil, keyedCreateError("create the tool VM", err)
	}
	if made.GetVm().GetId() == "" {
		return nil, nil, fmt.Errorf("create the tool VM: nexus returned no id: %w", domain.ErrRuntimeUnavailable)
	}
	return made.GetVm(), made.GetExecToken(), nil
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
	vm, node, err := d.findToolVM(ctx, workItemID, nodeURL)
	if err != nil {
		return nil, err
	}
	tool := toolVMOf(vm, node)
	return &tool, nil
}

// findToolVM returns the item's tool VM and its node, or ErrNotFound.
func (d *Driver) findToolVM(ctx context.Context, workItemID, nodeURL string) (*nexusv1.Vm, string, error) {
	candidates, err := d.workerCandidates(nodeURL)
	if err != nil {
		return nil, "", err
	}
	name := toolVMName(workItemID)
	vm, node, err := d.findWorker(ctx, candidates, name)
	if err != nil {
		return nil, "", toolVMError("look up the tool VM", err)
	}
	if !isToolVMOf(vm, workItemID) {
		return nil, "", fmt.Errorf("%s is no tool VM of the item: %w", name, domain.ErrNotFound)
	}
	return vm, node, nil
}

// HoldToolVM implements domain.ToolVMLauncher. The tokens go first, so that a VM
// with Flow's hold has none. The stop comes after the hold, which keeps the reaper off
// a stopped VM but doesn't end what runs in it.
func (d *Driver) HoldToolVM(ctx context.Context, workItemID, nodeURL, holdID, reason string) error {
	vm, node, err := d.findToolVM(ctx, workItemID, nodeURL)
	if err != nil {
		return err
	}
	if err := d.deleteOn(ctx, node, vmPath(vm.GetId())+"/exec-tokens"); err != nil {
		return toolVMError("revoke the tool VM's exec tokens", err)
	}
	if err := d.postJSONOn(ctx, node, vmPath(vm.GetId())+"/hold", &nexusv1.HoldVmRequest{HoldId: holdID, Reason: reason}, nil); err != nil {
		return toolVMError("hold the tool VM", err)
	}
	if err := d.stopOn(ctx, node, vm.GetId(), workerStop); err != nil {
		return toolVMError("stop the held tool VM", err)
	}
	return nil
}

// ReleaseToolVM implements domain.ToolVMLauncher. The VM starts again right away: its
// stopped TTL may have passed during the hold, and Nexus's reaper would then delete it
// before the worker asks for it. One that never ran waits for EnsureToolVM, which
// attaches its drives first.
func (d *Driver) ReleaseToolVM(ctx context.Context, vm domain.ToolVM) error {
	if err := d.sendJSONWith(ctx, d.http, http.MethodDelete, vm.Node, vmPath(vm.VMID)+"/hold", &nexusv1.ReleaseVmRequest{Generation: vm.HoldGeneration}, nil); err != nil {
		return toolVMError("release the tool VM", err)
	}
	now := new(nexusv1.Vm)
	if err := d.getJSONOn(ctx, vm.Node, vmPath(vm.VMID), now); err != nil {
		return toolVMError("look up the released tool VM", err)
	}
	if now.GetState() == "stopped" && now.GetStartedAt() != "" {
		if err := d.postJSONOn(ctx, vm.Node, vmPath(vm.VMID)+"/start", nil, nil); err != nil {
			return toolVMError("start the released tool VM", err)
		}
	}
	return nil
}

// RemoveToolVM implements domain.ToolVMLauncher. A failed revocation doesn't keep
// the VM: deleting it ends its tokens too.
func (d *Driver) RemoveToolVM(ctx context.Context, ref domain.ToolVMRef) (*domain.ToolVM, error) {
	if strings.TrimSpace(ref.WorkItemID) == "" {
		return nil, fmt.Errorf("tool VM removal is missing the work item id: %w", domain.ErrValidation)
	}
	candidates, err := d.workerCandidates(ref.NodeURL)
	if err != nil {
		return nil, err
	}
	name := toolVMName(ref.WorkItemID)
	var found *domain.ToolVM
	var errs []error
	for _, node := range candidates {
		vm := new(nexusv1.Vm)
		err := d.getJSONOn(ctx, node, vmPath(name), vm)
		switch {
		case errors.Is(err, domain.ErrNotFound):
		case err != nil:
			errs = append(errs, toolVMError(node+": look up tool VM "+name, err))
			continue
		case !isToolVMOf(vm, ref.WorkItemID):
			log.Warn("a VM has the name of a tool VM and is none; left alone", "work_item", ref.WorkItemID, "node", node, "vm_id", vm.GetId())
		default:
			tool := toolVMOf(vm, node)
			found = &tool
			if err := d.deleteOn(ctx, node, vmPath(vm.GetId())+"/exec-tokens"); err != nil && !errors.Is(err, domain.ErrNotFound) {
				log.Warn("exec tokens of a tool VM not revoked; deleting it ends them", "work_item", ref.WorkItemID, "node", node, "vm_id", vm.GetId(), "err", err)
			}
			if err := d.stopAndDeleteOn(ctx, node, vm.GetId(), workerStop); err != nil && !errors.Is(err, domain.ErrNotFound) {
				errs = append(errs, toolVMError(node+": delete tool VM "+name, err))
				continue // its drive is still attached
			}
		}
		if err := d.removeToolScratch(ctx, node, ref); err != nil {
			errs = append(errs, toolVMError(node+": delete the tool VM's scratch drive", err))
		}
	}
	return found, errors.Join(errs...)
}

// removeToolScratch deletes the scratch drive by its ID. A drive without a recorded
// ID was never attached. Nexus then checks that the attempt's key made it, and keeps
// any other drive with the name.
func (d *Driver) removeToolScratch(ctx context.Context, node string, ref domain.ToolVMRef) error {
	if id := ref.Recorded.DriveID; id != "" {
		if err := d.deleteOn(ctx, node, "/v1/drives/"+url.PathEscape(id)); err != nil && !errors.Is(err, domain.ErrNotFound) {
			return err
		}
		return nil
	}
	if ref.AttemptID == "" {
		return nil
	}
	key := domain.ToolVMAttemptKey(ref.AttemptID)
	drive, err := d.lookupDrive(ctx, node, toolScratchName(ref.WorkItemID, key))
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	err = d.postJSONOn(ctx, node, "/v1/keyed/drives/"+url.PathEscape(drive.ID)+"/conditional-delete", &nexusv1.ConditionalDeleteDriveRequest{
		IdempotencyKey: toolIdempotencyKey(key) + "-remove", DriveId: drive.ID,
		ExpectedIdempotencyKey: toolIdempotencyKey(key), ExpectedRevision: newResourceRevision,
	}, nil)
	switch provisioningCode(err) {
	case commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_RESOURCE_CHANGED, commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_RESOURCE_IN_USE:
		log.Warn("a drive has the name of a scratch drive and isn't an unused one of the attempt; left alone", "work_item", ref.WorkItemID, "node", node, "drive_id", drive.ID, "err", err)
		return nil
	}
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	return err
}
