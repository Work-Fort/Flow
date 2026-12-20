// SPDX-License-Identifier: Apache-2.0
package nexus

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Compile-time checks: Driver implements the ephemeral worker ports.
var (
	_ domain.WorkerLauncher      = (*Driver)(nil)
	_ domain.WorkerDriveResolver = (*Driver)(nil)
	_ domain.WorkerStopper       = (*Driver)(nil)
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
		for _, n := range d.nodes {
			if n == pinned {
				return []string{n}, nil
			}
		}
		return nil, fmt.Errorf("node_url %q is not a configured nexus endpoint: %w", pinned, domain.ErrValidation)
	}
	if len(d.nodes) == 0 {
		return nil, fmt.Errorf("no nexus nodes configured: %w", domain.ErrRuntimeUnavailable)
	}
	return d.nodes, nil
}

type driveInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// lookupDrive finds a drive on a node by name or ID.
func (d *Driver) lookupDrive(ctx context.Context, node, ref string) (driveInfo, error) {
	var drive driveInfo
	if err := d.getJSONOn(ctx, node, "/v1/drives/"+url.PathEscape(ref), &drive); err != nil {
		return driveInfo{}, fmt.Errorf("look up drive %q: %w", ref, err)
	}
	if drive.ID == "" || drive.Name == "" {
		return driveInfo{}, fmt.Errorf("look up drive %q: nexus returned no id or name", ref)
	}
	return drive, nil
}

// WorkerDriveName implements domain.WorkerDriveResolver.
func (d *Driver) WorkerDriveName(ctx context.Context, ref, nodeURL string) (string, error) {
	candidates, err := d.workerCandidates(nodeURL)
	if err != nil {
		return "", err
	}
	var errs []error
	for _, node := range candidates {
		drive, err := d.lookupDrive(ctx, node, ref)
		if err == nil {
			return drive.Name, nil
		}
		errs = append(errs, err)
	}
	return "", errors.Join(errs...)
}

// cloneSource returns what to pass to Nexus to clone the drive ref for a
// project's worker. Where drives are limited, that is the ID of the drive whose
// name was checked: ref itself could be another drive's ID.
func (d *Driver) cloneSource(ctx context.Context, node, projectID, ref string) (string, error) {
	if !d.cfg.Resources.LimitsDrives() {
		return ref, nil
	}
	drive, err := d.lookupDrive(ctx, node, ref)
	if err != nil {
		return "", err
	}
	if err := d.cfg.Resources.CheckDrive(projectID, drive.Name, ref); err != nil {
		return "", err
	}
	return drive.ID, nil
}

// SpawnWorker boots worker-<work item> on a Nexus node: it clones the warm
// MasterDrive and the SecretsDrive into private per-item drives, creates the
// VM (untagged, so the reaper may collect it), attaches both clones (secrets
// read-only) and starts it. A worker that is already running is returned as-is; a stale stopped
// worker or leftover clones are removed first so a re-entry (rework) starts
// from fresh state. Partial progress is rolled back on failure. When nodes refuse
// because they are at their VM limit and no other node can host the worker, the
// error is a *domain.WorkerCapacityError. A share or drive that the project may
// not use is refused with ErrPermissionDenied before anything is created. When the
// folder of spec.CredentialShare is missing on a node and no other one hosts the
// worker, the error wraps ErrCredentialShareRefused.
func (d *Driver) SpawnWorker(ctx context.Context, spec domain.WorkerSpec) (domain.WorkerHandle, error) {
	if strings.TrimSpace(spec.WorkItemID) == "" {
		return domain.WorkerHandle{}, fmt.Errorf("worker spec missing work item id: %w", domain.ErrValidation)
	}
	if strings.TrimSpace(spec.MasterDrive) == "" || strings.TrimSpace(spec.SecretsDrive) == "" {
		return domain.WorkerHandle{}, fmt.Errorf("worker spec needs master_drive and secrets_drive: %w", domain.ErrValidation)
	}
	if err := spec.WorkerSizing.Validate(); err != nil {
		return domain.WorkerHandle{}, err
	}
	candidates, err := d.workerCandidates(spec.NodeURL)
	if err != nil {
		return domain.WorkerHandle{}, err
	}
	vmName, workName, secName := workerNames(spec.WorkItemID)
	image := strings.TrimSpace(spec.Image)
	if image == "" {
		image = d.cfg.VMImage
	}

	// Idempotency: an already-running worker is reused.
	for _, node := range candidates {
		var vm struct {
			ID    string `json:"id"`
			State string `json:"state"`
		}
		if err := d.getJSONOn(ctx, node, "/v1/vms/"+vmName, &vm); err != nil {
			if isPlacementSkip(err) {
				continue
			}
			return domain.WorkerHandle{}, fmt.Errorf("inspect worker vm: %w", err)
		}
		if vm.State == "running" {
			d.recordVMNode(vm.ID, node)
			d.recordWorker(spec.WorkItemID, vmName, vm.ID)
			return domain.WorkerHandle{VMName: vmName, VMID: vm.ID, Node: node, WorkDrive: workName, SecretsDrive: secName}, nil
		}
		break
	}
	for _, share := range spec.Shares {
		if err := d.cfg.Resources.CheckShare(spec.ProjectID, share); err != nil {
			return domain.WorkerHandle{}, err
		}
	}
	// Clear any stale (stopped) worker or orphaned clones before re-creating.
	if err := d.teardownOn(ctx, candidates, spec.WorkItemID, false); err != nil {
		return domain.WorkerHandle{}, fmt.Errorf("clear stale worker: %w", err)
	}

	var lastErr, fullErr, refusedErr error
	var full []string
	for _, node := range candidates {
		h, err := d.spawnOn(ctx, node, spec, image, vmName, workName, secName)
		if err == nil {
			return h, nil
		}
		if errors.Is(err, domain.ErrWorkerCapacity) {
			full, fullErr = append(full, node), err
			log.Debug("nexus worker placement: node at its vm limit", "node", node)
			continue
		}
		if errors.Is(err, domain.ErrCredentialShareRefused) {
			refusedErr = err
			log.Debug("nexus worker placement: credential folder missing", "node", node, "err", err)
			continue
		}
		// Skip nodes that are unreachable, have VMs disabled, or do not hold
		// the master drive (404 on clone); anything else is a hard failure.
		if len(candidates) > 1 && isPlacementSkip(err) {
			lastErr = err
			log.Debug("nexus worker placement skipped node", "node", node, "err", err)
			continue
		}
		var te transportError
		if errors.As(err, &te) {
			err = fmt.Errorf("%w: %w", err, domain.ErrRuntimeUnavailable)
		}
		return domain.WorkerHandle{}, err
	}
	if refusedErr != nil {
		return domain.WorkerHandle{}, refusedErr
	}
	if len(full) > 0 {
		return domain.WorkerHandle{}, &domain.WorkerCapacityError{Nodes: full, Err: fullErr}
	}
	return domain.WorkerHandle{}, fmt.Errorf("no nexus node could host worker %s (%v): %w", vmName, lastErr, domain.ErrRuntimeUnavailable)
}

func (d *Driver) spawnOn(ctx context.Context, node string, spec domain.WorkerSpec, image, vmName, workName, secName string) (domain.WorkerHandle, error) {
	type cloneBody struct {
		SourceVolumeRef string `json:"source_volume_ref"`
		Name            string `json:"name"`
		AllowLive       bool   `json:"allow_live,omitempty"`
	}
	masterSource, err := d.cloneSource(ctx, node, spec.ProjectID, spec.MasterDrive)
	if err != nil {
		return domain.WorkerHandle{}, fmt.Errorf("master drive: %w", err)
	}
	secretsSource, err := d.cloneSource(ctx, node, spec.ProjectID, spec.SecretsDrive)
	if err != nil {
		return domain.WorkerHandle{}, fmt.Errorf("secrets drive: %w", err)
	}
	var created []string // cleanup paths, newest last
	rollback := func(origErr error) error {
		for i := len(created) - 1; i >= 0; i-- {
			if delErr := d.deleteOn(context.Background(), node, created[i]); delErr != nil && !errors.Is(delErr, domain.ErrNotFound) {
				origErr = fmt.Errorf("%w (cleanup of %s also failed: %v)", origErr, created[i], delErr)
			}
		}
		return origErr
	}

	var work struct {
		ID string `json:"id"`
	}
	if err := d.postJSONOn(ctx, node, "/v1/drives/clone", cloneBody{SourceVolumeRef: masterSource, Name: workName, AllowLive: spec.AllowLiveMaster}, &work); err != nil {
		return domain.WorkerHandle{}, fmt.Errorf("clone master drive %s: %w", spec.MasterDrive, err)
	}
	created = append(created, "/v1/drives/"+workName)

	var sec struct {
		ID string `json:"id"`
	}
	if err := d.postJSONOn(ctx, node, "/v1/drives/clone", cloneBody{SourceVolumeRef: secretsSource, Name: secName}, &sec); err != nil {
		return domain.WorkerHandle{}, rollback(fmt.Errorf("clone secrets drive %s: %w", spec.SecretsDrive, err))
	}
	created = append(created, "/v1/drives/"+secName)

	createBody := struct {
		Name      string            `json:"name"`
		Image     string            `json:"image"`
		Env       map[string]string `json:"env,omitempty"`
		Shares    []string          `json:"shares,omitempty"`
		NetworkID string            `json:"network_id,omitempty"` // Nexus resolves an ID or a name
		// RemoteDevices are leased to the VM by Nexus, for Principal.
		RemoteDevices []domain.RemoteDeviceSelector `json:"remote_devices,omitempty"`
		Principal     string                        `json:"principal,omitempty"`
		domain.WorkerSizing
	}{Name: vmName, Image: image, Env: spec.Env, Shares: spec.Shares, NetworkID: spec.NetworkID, WorkerSizing: spec.WorkerSizing}
	if len(spec.RemoteDevices) > 0 {
		createBody.RemoteDevices, createBody.Principal = spec.RemoteDevices, spec.Principal
	}
	var vm struct {
		ID            string              `json:"id"`
		RemoteDevices []nexusRemoteDevice `json:"remote_devices"`
	}
	if err := d.postJSONOn(ctx, node, "/v1/vms", createBody, &vm); err != nil {
		if len(spec.RemoteDevices) > 0 {
			err = RemoteDeviceError(err)
		}
		err = credentialShareError(err, spec.CredentialShare)
		return domain.WorkerHandle{}, rollback(fmt.Errorf("create worker vm: %w", err))
	}
	// Rollback runs newest-first, so the (never-started) VM is deleted
	// before the clones; deleting a stopped VM detaches its drives.
	created = append(created, "/v1/vms/"+vmName)

	type attachBody struct {
		VMID     string `json:"vm_id"`
		ReadOnly bool   `json:"read_only,omitempty"`
	}
	if err := d.postJSONOn(ctx, node, "/v1/drives/"+workName+"/attach", attachBody{VMID: vm.ID}, nil); err != nil {
		return domain.WorkerHandle{}, rollback(fmt.Errorf("attach work drive: %w", err))
	}
	if err := d.postJSONOn(ctx, node, "/v1/drives/"+secName+"/attach", attachBody{VMID: vm.ID, ReadOnly: true}, nil); err != nil {
		return domain.WorkerHandle{}, rollback(fmt.Errorf("attach secrets drive: %w", err))
	}
	if err := d.postJSONOn(ctx, node, "/v1/vms/"+vm.ID+"/start", nil, nil); err != nil {
		return domain.WorkerHandle{}, rollback(fmt.Errorf("start worker vm: %w", credentialShareError(err, spec.CredentialShare)))
	}

	d.recordVMNode(vm.ID, node)
	d.recordWorker(spec.WorkItemID, vmName, vm.ID)
	d.recordDriveNode(work.ID, node)
	d.recordDriveNode(sec.ID, node)
	h := domain.WorkerHandle{VMName: vmName, VMID: vm.ID, Node: node, WorkDrive: workName, SecretsDrive: secName}
	if len(spec.RemoteDevices) > 0 {
		h.RemoteDevices = remoteDeviceLeases(vm.RemoteDevices, spec.RemoteDevices)
	}
	return h, nil
}

// credentialShareError marks err as ErrCredentialShareRefused when Nexus answered
// that the account's folder does not exist. Everything else Nexus can say about
// the share, such as a parent without allow_subpaths, is a setup mistake that no
// sign-in fixes, and stays as it is.
func credentialShareError(err error, share string) error {
	_, folder, ok := strings.Cut(share, "/")
	if !ok || statusCode(err) != http.StatusBadRequest {
		return err
	}
	missing := regexp.MustCompile(`host share "` + regexp.QuoteMeta(share) + `": directory "[^"]*/` + regexp.QuoteMeta(folder) + `" does not exist`)
	// The message is part of a JSON body, with its quotes escaped.
	if !missing.MatchString(strings.ReplaceAll(err.Error(), `\"`, `"`)) {
		return err
	}
	return fmt.Errorf("%w: %w", domain.ErrCredentialShareRefused, err)
}

// workerStop is how every worker VM is stopped.
var workerStop = &stopOptions{GraceSec: int(domain.WorkerStopGrace.Seconds())}

// StopWorker stops worker-<work item> and leaves the VM, with its log, for
// TeardownWorker. The last lines of the log can appear shortly afterwards.
func (d *Driver) StopWorker(ctx context.Context, workItemID, nodeURL string) error {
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
	if err := d.stopOn(ctx, node, vmName, workerStop); err != nil {
		return fmt.Errorf("%s: stop vm %s: %w", node, vmName, err)
	}
	return nil
}

// TeardownWorker stops and deletes worker-<work item> and its two private
// drive clones. With nodeURL empty every configured node is swept. Missing
// resources are not errors, so teardown is safe to repeat.
func (d *Driver) TeardownWorker(ctx context.Context, workItemID, nodeURL string) error {
	if strings.TrimSpace(workItemID) == "" {
		return fmt.Errorf("teardown missing work item id: %w", domain.ErrValidation)
	}
	candidates, err := d.workerCandidates(nodeURL)
	if err != nil {
		return err
	}
	return d.teardownOn(ctx, candidates, workItemID, true)
}

// teardownOn removes the worker VM and its clones on each node. Missing
// resources are always fine. With strict=false (pre-spawn cleanup) an
// unreachable node is skipped; with strict=true (an explicit teardown) it is
// reported, because the worker may still be running there.
func (d *Driver) teardownOn(ctx context.Context, nodes []string, workItemID string, strict bool) error {
	vmName, workName, secName := workerNames(workItemID)
	ignorable := func(err error) bool {
		if errors.Is(err, domain.ErrNotFound) {
			return true
		}
		if strict {
			return false
		}
		var te transportError
		return errors.As(err, &te) || errors.Is(err, domain.ErrRuntimeUnavailable)
	}
	var errs []error
	for _, node := range nodes {
		if err := d.stopAndDeleteOn(ctx, node, vmName, workerStop); err != nil && !ignorable(err) {
			// Still try the drives: Nexus refuses to delete attached ones,
			// and the report should show everything left behind.
			errs = append(errs, fmt.Errorf("%s: delete vm %s: %w", node, vmName, err))
		}
		for _, drive := range []string{workName, secName} {
			if err := d.deleteOn(ctx, node, "/v1/drives/"+drive); err != nil && !ignorable(err) {
				errs = append(errs, fmt.Errorf("%s: delete drive %s: %w", node, drive, err))
			}
		}
	}
	return errors.Join(errs...)
}
