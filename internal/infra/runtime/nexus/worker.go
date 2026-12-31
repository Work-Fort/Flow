// SPDX-License-Identifier: Apache-2.0
package nexus

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	nexusv1 "github.com/Work-Fort/Proto/gen/go/workfort/nexus/v1"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Compile-time checks: Driver implements the ephemeral worker ports.
var (
	_ domain.WorkerLauncher        = (*Driver)(nil)
	_ domain.WorkerDriveResolver   = (*Driver)(nil)
	_ domain.WorkerNodeLister      = (*Driver)(nil)
	_ domain.WorkerStopper         = (*Driver)(nil)
	_ domain.WorkerReleaser        = (*Driver)(nil)
	_ domain.WorkerCleanupReporter = (*Driver)(nil)
)

// workerNames returns the deterministic Nexus names for a work item's worker
// VM and its two private drive clones. Determinism lets teardown address the
// resources by name after a Flow restart without persisted handles.
func workerNames(workItemID string) (vm, work, secrets string) {
	return nexusName("worker-" + workItemID), nexusName("wrk-" + workItemID), nexusName("sec-" + workItemID)
}

// workerCandidates resolves placement candidates. A pinned node must be one of
// the configured Nexus endpoints: per-instance config must never redirect
// Flow (and its Nexus credentials) at an arbitrary host.
func (d *Driver) workerCandidates(nodeURL string) ([]string, error) {
	if pinned := strings.TrimRight(strings.TrimSpace(nodeURL), "/"); pinned != "" {
		pinned = domain.NormalizeNexusURL(pinned)
		for _, n := range d.nodeList() {
			if domain.NormalizeNexusURL(n) == pinned {
				return []string{n}, nil
			}
		}
		return nil, fmt.Errorf("node_url %q is not a configured nexus endpoint: %w", pinned, domain.ErrValidation)
	}
	nodes := d.nodeList()
	if len(nodes) == 0 {
		return nil, fmt.Errorf("no nexus nodes configured: %w", domain.ErrRuntimeUnavailable)
	}
	return nodes, nil
}

// WorkerNodes implements domain.WorkerNodeLister.
func (d *Driver) WorkerNodes() []string { return slices.Clone(d.nodeList()) }

// spawnCandidates are the nodes that spec's worker may start on, in the order to
// try them. The node of a kept workspace goes first, also if the config that
// pinned the earlier worker there has changed since.
func (d *Driver) spawnCandidates(spec domain.WorkerSpec) ([]string, error) {
	var candidates []string
	if len(spec.NodeURLs) == 0 {
		var err error
		if candidates, err = d.workerCandidates(spec.NodeURL); err != nil {
			return nil, err
		}
	} else if strings.TrimSpace(spec.NodeURL) != "" {
		return nil, fmt.Errorf("node_url and node_urls are both set: %w", domain.ErrValidation)
	}
	for _, u := range spec.NodeURLs {
		if strings.TrimSpace(u) == "" {
			return nil, fmt.Errorf("node_urls has an empty entry: %w", domain.ErrValidation)
		}
		n, err := d.workerCandidates(u)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(candidates, n[0]) {
			candidates = append(candidates, n[0])
		}
	}
	if holder := strings.TrimRight(strings.TrimSpace(spec.WorkspaceNode), "/"); spec.KeepWorkspace && slices.Contains(d.nodeList(), holder) {
		candidates = nodeFirst(candidates, holder)
	}
	// It may run on a node that the config no longer names.
	if node := d.maybeRunningOn(spec.WorkItemID); slices.Contains(d.nodeList(), node) {
		candidates = nodeFirst(candidates, node)
	}
	return candidates, nil
}

// nodeFirst returns nodes with node, which need not be among them, at the front.
func nodeFirst(nodes []string, node string) []string {
	return slices.Concat([]string{node}, slices.DeleteFunc(slices.Clone(nodes), func(n string) bool { return n == node }))
}

type driveInfo struct {
	ID, Name, MountPath string
	NodeID              string // empty if Nexus did not say
}

// lookupDrive finds a drive on a node by name or ID.
func (d *Driver) lookupDrive(ctx context.Context, node, ref string) (driveInfo, error) {
	var drive nexusv1.Drive
	if err := d.getJSONOn(ctx, node, "/v1/drives/"+url.PathEscape(ref), &drive); err != nil {
		return driveInfo{}, fmt.Errorf("look up drive %q: %w", ref, err)
	}
	if drive.GetId() == "" || drive.GetName() == "" {
		return driveInfo{}, fmt.Errorf("look up drive %q: nexus returned no id or name", ref)
	}
	return driveInfo{ID: drive.GetId(), Name: drive.GetName(), MountPath: drive.GetMountPath(), NodeID: drive.GetNodeId()}, nil
}

// WorkerDriveName implements domain.WorkerDriveResolver.
func (d *Driver) WorkerDriveName(ctx context.Context, ref, nodeURL string) (string, error) {
	candidates, err := d.workerCandidates(nodeURL)
	if err != nil {
		return "", err
	}
	var missing, failed []error
	for _, node := range candidates {
		drive, err := d.lookupDrive(ctx, node, ref)
		switch {
		case err == nil:
			return drive.Name, nil
		case errors.Is(err, domain.ErrNotFound):
			missing = append(missing, err)
		default:
			failed = append(failed, err)
		}
	}
	if len(failed) > 0 { // one of these nodes may have the drive
		return "", errors.Join(failed...)
	}
	return "", errors.Join(missing...)
}

// cloneSource returns what to pass to Nexus to clone the drive ref for a worker
// with resources. Unless these are unlimited, that is the ID of the drive whose
// name was checked: ref itself could be another drive's ID.
func (d *Driver) cloneSource(ctx context.Context, node string, resources *domain.WorkerResources, ref string) (string, error) {
	if resources.Unlimited() {
		return ref, nil
	}
	drive, err := d.lookupDrive(ctx, node, ref)
	if err != nil {
		return "", err
	}
	if err := resources.CheckDrive(drive.Name, ref); err != nil {
		return "", err
	}
	return drive.ID, nil
}

// secretsSource resolves the secrets drive ref on node, always to the exact drive,
// so that the clone's source is known. Any doubt about which drive that is
// refuses the start.
func (d *Driver) secretsSource(ctx context.Context, node string, resources *domain.WorkerResources, ref string) (driveInfo, error) {
	drive, err := d.lookupDrive(ctx, node, ref)
	if err != nil {
		return driveInfo{}, err
	}
	if !resources.Unlimited() {
		if err := resources.CheckDrive(drive.Name, ref); err != nil {
			return driveInfo{}, err
		}
	}
	if ref != drive.ID && ref != drive.Name {
		return driveInfo{}, fmt.Errorf("look up drive %q: nexus answered with another drive, %s (%s): %w", ref, drive.Name, drive.ID, domain.ErrValidation)
	}
	return drive, nil
}

// SpawnWorker boots worker-<work item> on a Nexus node: it clones the warm
// MasterDrive and the SecretsDrive into private per-item drives, creates the
// VM (untagged, so the reaper may collect it), attaches both clones (secrets
// read-only) and starts it. A worker that is already running is returned as-is; a stale stopped
// worker or leftover clones are removed first so a re-entry (rework) starts
// from fresh state. Partial progress is rolled back on failure. When nodes refuse
// because they are at their VM limit and no other node can host the worker, the
// error is a *domain.WorkerCapacityError. A share or drive that spec.Resources
// does not allow is refused with ErrPermissionDenied before anything is created. When the
// folder of spec.CredentialShare is missing on a node and no other one hosts the
// worker or is full, the error wraps ErrCredentialShareRefused.
//
// With spec.KeepWorkspace the worker gets the work drive that ReleaseWorker left
// instead of a new clone, so it can only run on the node that has the drive, also
// if spec's nodes do not include that one any more. It
// fails with ErrRuntimeUnavailable while that node does not answer, and with
// ErrWorkspaceLost, before anything is created, if the drive is gone. A failed
// start never removes a kept drive.
//
// A failed start that had cloned the secrets drive returns a
// *domain.WorkerSpawnError, which tells whether each clone is gone.
func (d *Driver) SpawnWorker(ctx context.Context, spec domain.WorkerSpec) (domain.WorkerHandle, error) {
	var rolledBack []domain.SecretsClone
	h, err := d.spawnWorker(ctx, spec, &rolledBack)
	if err != nil {
		if len(rolledBack) > 0 {
			err = &domain.WorkerSpawnError{Clones: rolledBack, Err: err}
		}
		return domain.WorkerHandle{}, err
	}
	h.RolledBackClones = rolledBack
	return h, nil
}

// spawnWorker is SpawnWorker. It adds the secrets clones of failed tries to rolledBack.
func (d *Driver) spawnWorker(ctx context.Context, spec domain.WorkerSpec, rolledBack *[]domain.SecretsClone) (domain.WorkerHandle, error) {
	if strings.TrimSpace(spec.WorkItemID) == "" {
		return domain.WorkerHandle{}, fmt.Errorf("worker spec missing work item id: %w", domain.ErrValidation)
	}
	if strings.TrimSpace(spec.MasterDrive) == "" || strings.TrimSpace(spec.SecretsDrive) == "" {
		return domain.WorkerHandle{}, fmt.Errorf("worker spec needs master_drive and secrets_drive: %w", domain.ErrValidation)
	}
	if err := spec.WorkerSizing.Validate(); err != nil {
		return domain.WorkerHandle{}, err
	}
	if err := spec.WorkerRoot.Validate(); err != nil {
		return domain.WorkerHandle{}, err
	}
	candidates, err := d.spawnCandidates(spec)
	if err != nil {
		return domain.WorkerHandle{}, err
	}
	vmName, workName, secName := workerNames(spec.WorkItemID)
	image := strings.TrimSpace(spec.Image)
	if image == "" {
		image = d.vmImage()
	}
	if image == "" {
		return domain.WorkerHandle{}, errNoImage
	}

	// A second worker elsewhere would work on the same item, so the node that may
	// already run one has to answer first.
	if node := d.maybeRunningOn(spec.WorkItemID); slices.Contains(candidates, node) {
		if err := d.getJSONOn(ctx, node, "/v1/vms/"+vmName, nil); err != nil && !errors.Is(err, domain.ErrNotFound) {
			return domain.WorkerHandle{}, fmt.Errorf("worker %s may still run on %s: %w: %w", vmName, node, err, domain.ErrRuntimeUnavailable)
		}
	}
	// Idempotency: an already-running worker is reused.
	for _, node := range candidates {
		var vm nexusv1.Vm
		if err := d.getJSONOn(ctx, node, "/v1/vms/"+vmName, &vm); err != nil {
			if isPlacementSkip(err) {
				continue
			}
			return domain.WorkerHandle{}, fmt.Errorf("inspect worker vm: %w", err)
		}
		if vm.GetState() == "running" {
			d.recordVMNode(vm.GetId(), node)
			d.recordWorker(spec.WorkItemID, vmName, vm.GetId())
			d.setMaybeRunning(spec.WorkItemID, "")
			clone, err := d.lookupDrive(ctx, node, secName)
			if err != nil {
				log.Warn("ID of the running worker's secrets clone unknown", "work_item", spec.WorkItemID, "node", node, "drive", secName, "err", err)
			}
			return domain.WorkerHandle{VMName: vmName, VMID: vm.GetId(), Node: node, WorkDrive: workName, SecretsDrive: secName, SecretsCloneDriveID: clone.ID,
				WorkerRoot: domain.WorkerRoot{AllowRoot: vm.GetAllowRoot(), AllowRootReason: vm.GetAllowRootReason()}}, nil
		}
		// Stopped remains here do not rule out a running worker on another node.
	}
	for _, share := range spec.Shares {
		if err := spec.Resources.CheckShare(share); err != nil {
			return domain.WorkerHandle{}, err
		}
	}
	var kept *driveInfo
	uncleared := map[string]error{} // the nodes with an outage during the cleanup
	if spec.KeepWorkspace {
		node, drive, err := d.keptDrive(ctx, candidates, spec)
		if err != nil {
			return domain.WorkerHandle{}, err
		}
		// A copy on another node can only be older.
		others := slices.DeleteFunc(slices.Clone(candidates), func(n string) bool { return n == node })
		if err := d.teardownOn(ctx, others, spec.WorkItemID, teardownOptions{uncleared: uncleared}); err != nil {
			return domain.WorkerHandle{}, fmt.Errorf("clear stale worker: %w", err)
		}
		candidates, kept = []string{node}, &drive
	}
	// Clear any stale (stopped) worker or orphaned clones before re-creating.
	if err := d.teardownOn(ctx, candidates, spec.WorkItemID, teardownOptions{keepWork: kept != nil, uncleared: uncleared}); err != nil {
		return domain.WorkerHandle{}, fmt.Errorf("clear stale worker: %w", err)
	}

	if node := d.maybeRunningOn(spec.WorkItemID); uncleared[node] != nil {
		return domain.WorkerHandle{}, fmt.Errorf("worker %s may still run on %s: %w: %w", vmName, node, uncleared[node], domain.ErrRuntimeUnavailable)
	}
	d.setMaybeRunning(spec.WorkItemID, "") // its node answered, and has been cleared

	var lastErr, fullErr, refusedErr error
	unreachable := false
	var full []string
	for _, node := range candidates {
		if err := uncleared[node]; err != nil { // what is left there would be in the way
			lastErr, unreachable = err, true
			log.Warn("nexus worker placement: node skipped, the stale worker there could not be cleared", "work_item", spec.WorkItemID, "node", node, "err", err)
			continue
		}
		h, err := d.spawnOn(ctx, node, spec, image, vmName, workName, secName, kept, rolledBack)
		if err == nil {
			return h, nil
		}
		if errors.Is(err, domain.ErrWorkerCapacity) {
			full, fullErr = append(full, node), err
			log.Debug("nexus worker placement: node has no room", "node", node)
			continue
		}
		if errors.Is(err, domain.ErrCredentialShareRefused) {
			refusedErr = err
			log.Debug("nexus worker placement: credential folder missing", "node", node, "err", err)
			continue
		}
		// Skip nodes that are unreachable, have VMs disabled, or do not hold
		// the master drive (404 on clone); anything else is a hard failure.
		if len(candidates) > 1 && isPlacementSkip(err) && d.maybeRunningOn(spec.WorkItemID) == "" {
			lastErr = err
			unreachable = unreachable || !errors.Is(err, domain.ErrNotFound)
			log.Debug("nexus worker placement skipped node", "node", node, "err", err)
			continue
		}
		var te transportError
		if errors.As(err, &te) {
			err = fmt.Errorf("%w: %w", err, domain.ErrRuntimeUnavailable)
		}
		return domain.WorkerHandle{}, err
	}
	if len(full) > 0 { // before refusedErr: a full node may have the credential folder
		return domain.WorkerHandle{}, &domain.WorkerCapacityError{Nodes: full, Err: fullErr}
	}
	if refusedErr != nil {
		return domain.WorkerHandle{}, refusedErr
	}
	if !unreachable { // e.g. no node has the master drive, which waiting does not change
		return domain.WorkerHandle{}, fmt.Errorf("no nexus node could host worker %s: %w", vmName, lastErr)
	}
	return domain.WorkerHandle{}, fmt.Errorf("no nexus node could host worker %s (%v): %w", vmName, lastErr, domain.ErrRuntimeUnavailable)
}

func (d *Driver) maybeRunningOn(workItemID string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.maybeRunning[workItemID]
}

// setMaybeRunning sets the node of maybeRunning; an empty one forgets it.
func (d *Driver) setMaybeRunning(workItemID, node string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if node == "" {
		delete(d.maybeRunning, workItemID)
		return
	}
	if d.maybeRunning == nil {
		d.maybeRunning = map[string]string{}
	}
	d.maybeRunning[workItemID] = node
}

// keptDrive finds the work drive that an earlier worker of spec's work item left,
// on the node of that worker or, if that is unknown, on any candidate.
func (d *Driver) keptDrive(ctx context.Context, candidates []string, spec domain.WorkerSpec) (string, driveInfo, error) {
	_, workName, _ := workerNames(spec.WorkItemID)
	if holder := strings.TrimRight(strings.TrimSpace(spec.WorkspaceNode), "/"); holder != "" {
		if !slices.Contains(candidates, holder) { // see spawnCandidates
			return "", driveInfo{}, fmt.Errorf("drive %s is on node %s, which is no longer configured: %w", workName, holder, domain.ErrWorkspaceLost)
		}
		candidates = []string{holder}
	}
	var unknown error
	for _, node := range candidates {
		drive, err := d.lookupDrive(ctx, node, workName)
		if err == nil {
			return node, drive, nil
		}
		if !errors.Is(err, domain.ErrNotFound) {
			unknown = errors.Join(unknown, fmt.Errorf("%s: %w", node, err))
		}
	}
	if unknown != nil { // it may well be there
		return "", driveInfo{}, fmt.Errorf("find the kept work drive: %w: %w", domain.ErrRuntimeUnavailable, unknown)
	}
	return "", driveInfo{}, fmt.Errorf("no drive %s on %s: %w", workName, strings.Join(candidates, ", "), domain.ErrWorkspaceLost)
}

// spawnOn creates and starts the worker on node, with the drive kept as its work
// drive if that is set. If it fails after cloning the secrets drive, it adds the
// clone to rolledBack.
func (d *Driver) spawnOn(ctx context.Context, node string, spec domain.WorkerSpec, image, vmName, workName, secName string, kept *driveInfo, rolledBack *[]domain.SecretsClone) (domain.WorkerHandle, error) {
	type cloneBody struct {
		SourceVolumeRef string `json:"source_volume_ref"`
		Name            string `json:"name"`
		AllowLive       bool   `json:"allow_live,omitempty"`
	}
	masterSource, err := d.cloneSource(ctx, node, spec.Resources, spec.MasterDrive)
	if err != nil {
		return domain.WorkerHandle{}, fmt.Errorf("master drive: %w", err)
	}
	secretsSource, err := d.secretsSource(ctx, node, spec.Resources, spec.SecretsDrive)
	if err != nil {
		return domain.WorkerHandle{}, fmt.Errorf("secrets drive: %w", err)
	}
	var created []string // cleanup paths, newest last
	secPath := "/v1/drives/" + secName
	clone := domain.SecretsClone{SourceDriveID: secretsSource.ID, Drive: secName, Node: node}
	rollback := func(origErr error) error {
		for i := len(created) - 1; i >= 0; i-- {
			delErr := d.deleteOn(context.Background(), node, created[i])
			gone := delErr == nil || errors.Is(delErr, domain.ErrNotFound)
			if !gone {
				origErr = fmt.Errorf("%w (cleanup of %s also failed: %v)", origErr, created[i], delErr)
			}
			if created[i] != secPath {
				continue
			}
			clone.Deleted = gone
			*rolledBack = append(*rolledBack, clone)
			fields := []any{"work_item", spec.WorkItemID, "node", node, "source_id", clone.SourceDriveID, "drive", secName, "drive_id", clone.DriveID, "vm_id", clone.VMID}
			if gone {
				log.Info("secrets clone of a failed worker start deleted", fields...)
			} else {
				log.Error("secrets clone of a failed worker start not deleted; it may still exist", append(fields, "err", delErr)...)
			}
		}
		return origErr
	}

	var work nexusv1.Drive
	if kept != nil {
		work.Id = kept.ID
	} else {
		if err := d.postJSONOn(ctx, node, "/v1/drives/clone", cloneBody{SourceVolumeRef: masterSource, Name: workName, AllowLive: spec.AllowLiveMaster}, &work); err != nil {
			return domain.WorkerHandle{}, fmt.Errorf("clone master drive %s: %w", spec.MasterDrive, err)
		}
		created = append(created, "/v1/drives/"+workName)
	}

	var sec nexusv1.Drive
	if err := d.postJSONOn(ctx, node, "/v1/drives/clone", cloneBody{SourceVolumeRef: secretsSource.ID, Name: secName}, &sec); err != nil {
		if statusCode(err) == 0 { // no answer, or none that can be read: it may exist
			created = append(created, secPath)
		}
		return domain.WorkerHandle{}, rollback(fmt.Errorf("clone secrets drive %s: %w", spec.SecretsDrive, err))
	}
	created = append(created, secPath)
	clone.DriveID = sec.GetId()
	if clone.DriveID == "" {
		return domain.WorkerHandle{}, rollback(fmt.Errorf("clone secrets drive %s: nexus returned no id", spec.SecretsDrive))
	}
	if from, to := secretsSource.NodeID, sec.GetNodeId(); from != "" && to != "" && from != to {
		return domain.WorkerHandle{}, rollback(fmt.Errorf("clone secrets drive %s: the clone is on another node than its source: %w", spec.SecretsDrive, domain.ErrValidation))
	}

	createBody := struct {
		Name      string            `json:"name"`
		Image     string            `json:"image"`
		Env       map[string]string `json:"env,omitempty"`
		Shares    []string          `json:"shares,omitempty"`
		NetworkID string            `json:"network_id,omitempty"` // Nexus resolves an ID or a name
		// RemoteDevices are leased to the VM by Nexus, for Principal.
		RemoteDevices []domain.RemoteDeviceSelector `json:"remote_devices,omitempty"`
		Principal     string                        `json:"principal,omitempty"`
		// Labels go on the VM's webhook events, so that they pass the label
		// filter of Flow's subscription.
		Labels map[string]string `json:"labels"`
		// SecretFiles are for the VM's first run only: secret_files_on_restart
		// stays at its default, drop.
		SecretFiles []secretFileBody `json:"secret_files,omitempty"`
		domain.WorkerRoot
		domain.WorkerSizing
	}{
		Name: vmName, Image: image, Env: spec.Env, Shares: spec.Shares, NetworkID: spec.NetworkID, WorkerRoot: spec.WorkerRoot, WorkerSizing: spec.WorkerSizing,
		Labels:      map[string]string{domain.NexusLabelItem: spec.WorkItemID, domain.NexusLabelInstance: spec.InstanceID},
		SecretFiles: secretFileBodies(spec.SecretFiles),
	}
	if len(spec.RemoteDevices) > 0 {
		createBody.RemoteDevices, createBody.Principal = spec.RemoteDevices, spec.Principal
	}
	var vm nexusv1.Vm
	if err := d.postJSONOn(ctx, node, "/v1/vms", createBody, &vm); err != nil {
		err = secretFilesError(err, spec.SecretFiles)
		if len(spec.RemoteDevices) > 0 {
			err = RemoteDeviceError(err)
		}
		err = credentialShareError(err, spec.CredentialShare)
		return domain.WorkerHandle{}, rollback(fmt.Errorf("create worker vm: %w", err))
	}
	// Rollback runs newest-first, so the (never-started) VM is deleted
	// before the clones; deleting a stopped VM detaches its drives.
	created = append(created, "/v1/vms/"+vmName)
	clone.VMName, clone.VMID = vmName, vm.GetId()

	type attachBody struct {
		VMID     string `json:"vm_id"`
		ReadOnly bool   `json:"read_only,omitempty"`
	}
	if err := d.postJSONOn(ctx, node, "/v1/drives/"+workName+"/attach", attachBody{VMID: vm.GetId()}, nil); err != nil {
		return domain.WorkerHandle{}, rollback(fmt.Errorf("attach work drive: %w", err))
	}
	if err := d.postJSONOn(ctx, node, "/v1/drives/"+secName+"/attach", attachBody{VMID: vm.GetId(), ReadOnly: true}, nil); err != nil {
		return domain.WorkerHandle{}, rollback(fmt.Errorf("attach secrets drive: %w", err))
	}
	d.markIsolatedTranscripts(ctx, node, spec, &vm, kept)
	spec.WillStart(ctx, domain.WorkerPlacement{NodeURL: node, NodeID: cmp.Or(sec.GetNodeId(), vm.GetNodeId()), SecretsDriveID: sec.GetId()})
	if err := d.postJSONOn(ctx, node, "/v1/vms/"+vm.GetId()+"/start", nil, nil); err != nil {
		err = secretFilesError(err, spec.SecretFiles)
		var te transportError
		if errors.As(err, &te) {
			// It may have started. Unless the VM can be removed, that stays open.
			if delErr := d.deleteOn(context.Background(), node, "/v1/vms/"+vmName); delErr != nil && !errors.Is(delErr, domain.ErrNotFound) {
				d.setMaybeRunning(spec.WorkItemID, node)
			}
		}
		return domain.WorkerHandle{}, rollback(fmt.Errorf("start worker vm: %w", credentialShareError(err, spec.CredentialShare)))
	}

	d.recordVMNode(vm.GetId(), node)
	d.recordWorker(spec.WorkItemID, vmName, vm.GetId())
	d.recordDriveNode(work.GetId(), node)
	d.recordDriveNode(sec.GetId(), node)
	h := domain.WorkerHandle{VMName: vmName, VMID: vm.GetId(), Node: node, WorkDrive: workName, SecretsDrive: secName,
		SecretsSourceDriveID: secretsSource.ID, SecretsCloneDriveID: sec.GetId(), WorkerRoot: spec.WorkerRoot}
	if len(spec.RemoteDevices) > 0 {
		h.RemoteDevices = d.vmDeviceLeases(ctx, node, vm.GetId(), spec.RemoteDevices)
	}
	return h, nil
}

// markIsolatedTranscripts sets domain.EnvIsolatedTranscripts on a VM that has not
// started yet, if its transcript folders are its own. Only Nexus knows where the
// VM's shares are mounted, including those that it attaches by itself, and it
// says so once the VM exists. The drives are clones that no other VM has, but a
// kept one was an earlier run's.
//
// Without the variable the worker's usage is only not attributed to its run, so
// a failure does not stop the start.
func (d *Driver) markIsolatedTranscripts(ctx context.Context, node string, spec domain.WorkerSpec, vm *nexusv1.Vm, kept *driveInfo) {
	if spec.RunID == "" {
		return
	}
	targets := map[string]string{}
	for _, m := range vm.GetShareMounts() {
		targets[m.GetEntry()] = m.GetContainerPath()
	}
	var mounts []string
	for _, share := range slices.Concat(spec.Shares, vm.GetShares()) {
		if share = strings.TrimSpace(share); share != "" {
			mounts = append(mounts, targets[share]) // empty, which never qualifies, if Nexus did not say
		}
	}
	mounts = slices.AppendSeq(mounts, maps.Values(targets))
	if kept != nil {
		mounts = append(mounts, kept.MountPath)
	}
	if !domain.TranscriptsIsolated(spec.Env, mounts) {
		return
	}
	body := &nexusv1.PatchVmEnvRequest{Set: map[string]string{domain.EnvIsolatedTranscripts: "1"}}
	if err := d.patchJSONOn(ctx, node, "/v1/vms/"+vm.GetId()+"/env", body, nil); err != nil {
		log.Warn("worker not told that its transcripts are its own; its usage is not attributed to its run", "work_item", spec.WorkItemID, "node", node, "err", err)
	}
}

// missingFolderCode is the code with which Nexus refuses a VM whose share names a
// folder that does not exist.
const missingFolderCode = "share_subpath_not_found"

// credentialShareError marks err as ErrCredentialShareRefused when Nexus answered
// that the account's folder does not exist. Everything else Nexus can say about
// the share, such as a parent without allow_subpaths, is a setup mistake that no
// sign-in fixes, and stays as it is. Older versions of Nexus send no code, only the text.
func credentialShareError(err error, share string) error {
	_, folder, ok := strings.Cut(share, "/")
	if !ok || statusCode(err) != http.StatusBadRequest {
		return err
	}
	switch problemCode(err) {
	case missingFolderCode:
		return fmt.Errorf("%w: %w", domain.ErrCredentialShareRefused, err)
	case "":
	default:
		return err
	}
	missing := regexp.MustCompile(`host share "` + regexp.QuoteMeta(share) + `": directory "[^"]*/` + regexp.QuoteMeta(folder) + `" does not exist`)
	// The message is part of a JSON body, with its quotes escaped.
	if !missing.MatchString(strings.ReplaceAll(err.Error(), `\"`, `"`)) {
		return err
	}
	return fmt.Errorf("%w: %w", domain.ErrCredentialShareRefused, err)
}

// workerStop is how a worker VM is stopped for its removal.
var workerStop = &stopOptions{GraceSec: int(domain.WorkerStopGrace.Seconds())}

// StopWorker stops worker-<work item> and leaves the VM, with its log, for
// TeardownWorker. The last lines of the log can appear shortly afterwards.
func (d *Driver) StopWorker(ctx context.Context, workItemID, nodeURL string, grace time.Duration) error {
	if strings.TrimSpace(workItemID) == "" {
		return fmt.Errorf("stop missing work item id: %w", domain.ErrValidation)
	}
	candidates, err := d.workerCandidates(nodeURL)
	if err != nil {
		return err
	}
	vmName, _, _ := workerNames(workItemID)
	_, node, err := d.findWorker(ctx, candidates, vmName)
	if err != nil {
		return err
	}
	if err := d.stopOn(ctx, node, vmName, &stopOptions{GraceSec: int(grace.Seconds())}); err != nil {
		return fmt.Errorf("%s: stop vm %s: %w", node, vmName, err)
	}
	return nil
}

// TeardownWorker stops and deletes worker-<work item> and its two private
// drive clones. With nodeURL empty every configured node is swept. Missing
// resources are not errors, so teardown is safe to repeat.
func (d *Driver) TeardownWorker(ctx context.Context, workItemID, nodeURL string) error {
	_, err := d.RemoveWorker(ctx, workItemID, nodeURL, false)
	return err
}

// ReleaseWorker is TeardownWorker without deleting the work drive, for a later
// SpawnWorker with KeepWorkspace.
func (d *Driver) ReleaseWorker(ctx context.Context, workItemID, nodeURL string) error {
	_, err := d.RemoveWorker(ctx, workItemID, nodeURL, true)
	return err
}

// RemoveWorker implements domain.WorkerCleanupReporter. The clone counts as
// deleted only if every node that may have it confirmed that.
func (d *Driver) RemoveWorker(ctx context.Context, workItemID, nodeURL string, keepWorkspace bool) (*domain.SecretsClone, error) {
	if strings.TrimSpace(workItemID) == "" {
		return nil, fmt.Errorf("teardown missing work item id: %w", domain.ErrValidation)
	}
	_, _, secName := workerNames(workItemID)
	clone := &domain.SecretsClone{Drive: secName, Node: strings.TrimSpace(nodeURL)}
	candidates, err := d.workerCandidates(nodeURL)
	if err != nil {
		return clone, err // it may be left on a node that was taken out of the configuration
	}
	if len(candidates) == 1 {
		clone.Node = candidates[0]
	}
	if err := d.teardownOn(ctx, candidates, workItemID, teardownOptions{strict: true, keepWork: keepWorkspace, clone: clone}); err != nil {
		var te transportError
		if errors.As(err, &te) {
			err = fmt.Errorf("%w: %w", err, domain.ErrRuntimeUnavailable)
		}
		return clone, err
	}
	d.setMaybeRunning(workItemID, "")
	return clone, nil
}

// driveID returns the ID of a drive that is about to be deleted, or "" if it is
// not known, which does not stop the deletion.
func (d *Driver) driveID(ctx context.Context, node, name string) string {
	drive, err := d.lookupDrive(ctx, node, name)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		log.Debug("drive not looked up before its deletion", "node", node, "drive", name, "err", err)
	}
	return drive.ID
}

type teardownOptions struct {
	// strict reports an unreachable node, because the worker may still be running
	// there. Otherwise (pre-spawn cleanup) the node is only added to uncleared.
	strict bool
	// uncleared, needed unless strict, gets the errors of each node that had an
	// outage. A worker or its drives may be left there.
	uncleared map[string]error
	// keepWork leaves the work drive.
	keepWork bool
	// clone, if set, gets the outcome for the secrets clone.
	clone *domain.SecretsClone
}

// teardownOn removes the worker VM and its clones on each node. Missing
// resources are always fine. The drives of a VM that may be left by an outage are
// not touched.
func (d *Driver) teardownOn(ctx context.Context, nodes []string, workItemID string, opts teardownOptions) error {
	vmName, workName, secName := workerNames(workItemID)
	drives := []string{workName, secName}
	if opts.keepWork {
		drives = []string{secName}
	}
	var errs []error
	cloneLeft := false // on a node before
	// noteClone keeps the outcome for the secrets clone on a node. Of several
	// nodes, one that may still have a clone is reported.
	noteClone := func(node, id string, left bool) {
		if c := opts.clone; c != nil && !cloneLeft {
			c.Node, c.DriveID = node, id
		}
		cloneLeft = cloneLeft || left
	}
	for _, node := range nodes {
		var nodeErrs []error
		vmErr := d.stopAndDeleteOn(ctx, node, vmName, workerStop)
		if errors.Is(vmErr, domain.ErrNotFound) {
			vmErr = nil
		}
		if vmErr != nil {
			nodeErrs = append(nodeErrs, fmt.Errorf("%s: delete vm %s: %w", node, vmName, vmErr))
		}
		if isOutage(vmErr) {
			// The drives are still attached: Nexus would refuse to delete them, and
			// that refusal would hide the outage.
			if opts.clone != nil {
				noteClone(node, d.driveID(ctx, node, secName), true)
			}
		} else {
			// After any other failure, still try the drives: the report should show
			// everything left behind.
			for _, drive := range drives {
				var id string
				if drive == secName {
					id = d.driveID(ctx, node, drive)
				}
				err := d.deleteOn(ctx, node, "/v1/drives/"+drive)
				if errors.Is(err, domain.ErrNotFound) {
					continue
				}
				if err != nil {
					nodeErrs = append(nodeErrs, fmt.Errorf("%s: delete drive %s: %w", node, drive, err))
				}
				if drive != secName {
					continue
				}
				if err == nil {
					log.Info("secrets clone deleted", "work_item", workItemID, "node", node, "drive", drive, "drive_id", id)
				}
				noteClone(node, id, err != nil)
			}
		}
		if !opts.strict && slices.ContainsFunc(nodeErrs, isOutage) {
			opts.uncleared[node] = errors.Join(nodeErrs...)
			continue
		}
		errs = append(errs, nodeErrs...)
	}
	if opts.clone != nil {
		opts.clone.Deleted = !cloneLeft
	}
	return errors.Join(errs...)
}
