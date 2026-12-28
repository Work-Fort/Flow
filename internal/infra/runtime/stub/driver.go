// SPDX-License-Identifier: Apache-2.0

// Package stub provides a test-only RuntimeDriver implementation. It
// records every call so tests can assert on the sequence and returns
// deterministic VolumeRef / RuntimeHandle values. Used by the e2e
// harness's runtime diagnostic endpoint and by scheduler unit tests.
// Never used in production builds.
package stub

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Driver is a test double for domain.RuntimeDriver. Safe for
// concurrent use.
type Driver struct {
	mu      sync.Mutex
	calls   []string
	started map[string]bool
	masters map[string]domain.VolumeRef
	workers map[string]*stubWorker
	nextID  int
}

// New returns an empty Driver.
func New() *Driver {
	return &Driver{
		started: make(map[string]bool),
		masters: make(map[string]domain.VolumeRef),
	}
}

// Calls returns a copy of the recorded call log.
func (d *Driver) Calls() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]string, len(d.calls))
	copy(out, d.calls)
	return out
}

// Reset clears the call log.
func (d *Driver) Reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = nil
	d.started = make(map[string]bool)
	d.masters = make(map[string]domain.VolumeRef)
	d.workers = nil
	d.nextID = 0
}

func (d *Driver) record(s string) {
	d.calls = append(d.calls, s)
}

func (d *Driver) nextRef(kind string) string {
	d.nextID++
	return fmt.Sprintf("%s-%d", kind, d.nextID)
}

// StartAgentRuntime implements domain.RuntimeDriver.
func (d *Driver) StartAgentRuntime(_ context.Context, agentID string, _ domain.VolumeRef, _ domain.VolumeRef) (domain.RuntimeHandle, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.record("StartAgentRuntime:" + agentID)
	h := domain.RuntimeHandle{Kind: "stub", ID: d.nextRef("rt")}
	d.started[h.ID] = true
	return h, nil
}

// StopAgentRuntime implements domain.RuntimeDriver.
func (d *Driver) StopAgentRuntime(_ context.Context, h domain.RuntimeHandle) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.record("StopAgentRuntime")
	d.started[h.ID] = false
	return nil
}

// IsRuntimeAlive implements domain.RuntimeDriver.
func (d *Driver) IsRuntimeAlive(_ context.Context, h domain.RuntimeHandle) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.record("IsRuntimeAlive")
	return d.started[h.ID], nil
}

// CloneWorkItemVolume implements domain.RuntimeDriver.
func (d *Driver) CloneWorkItemVolume(_ context.Context, master domain.VolumeRef, workItemID string) (domain.VolumeRef, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	project := "unknown"
	for p, m := range d.masters {
		if m == master {
			project = p
			break
		}
	}
	d.record("CloneWorkItemVolume:" + project + ":" + workItemID)
	return domain.VolumeRef{Kind: "stub", ID: d.nextRef("work")}, nil
}

// DeleteVolume implements domain.RuntimeDriver.
func (d *Driver) DeleteVolume(_ context.Context, _ domain.VolumeRef) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.record("DeleteVolume")
	return nil
}

// RefreshProjectMaster implements domain.RuntimeDriver.
func (d *Driver) RefreshProjectMaster(_ context.Context, projectID string, gitRef string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.record("RefreshProjectMaster:" + projectID + ":" + gitRef)
	if _, ok := d.masters[projectID]; !ok {
		d.masters[projectID] = domain.VolumeRef{Kind: "stub", ID: d.nextRef("master")}
	}
	return nil
}

// GetProjectMasterRef implements domain.RuntimeDriver.
func (d *Driver) GetProjectMasterRef(projectID string) domain.VolumeRef {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.masters[projectID]
}

// Compile-time checks: the stub also stands in for a worker launcher.
var (
	_ domain.WorkerLauncher  = (*Driver)(nil)
	_ domain.WorkerInspector = (*Driver)(nil)
)

// SpawnWorker implements domain.WorkerLauncher: it records a running worker.
func (d *Driver) SpawnWorker(ctx context.Context, spec domain.WorkerSpec) (domain.WorkerHandle, error) {
	spec.WillStart(ctx, domain.WorkerPlacement{})
	d.mu.Lock()
	defer d.mu.Unlock()
	d.record("SpawnWorker:" + spec.WorkItemID)
	if d.workers == nil {
		d.workers = map[string]*stubWorker{}
	}
	w := &stubWorker{status: domain.WorkerStatus{
		WorkItemID: spec.WorkItemID, VMName: "worker-" + spec.WorkItemID, VMID: d.nextRef("vm"),
		Node: "stub", State: domain.WorkerStateRunning,
		WorkDrive: "wrk-" + spec.WorkItemID, SecretsDrive: "sec-" + spec.WorkItemID,
	}}
	d.workers[spec.WorkItemID] = w
	s := w.status
	return domain.WorkerHandle{VMName: s.VMName, VMID: s.VMID, Node: s.Node, WorkDrive: s.WorkDrive, SecretsDrive: s.SecretsDrive}, nil
}

// TeardownWorker implements domain.WorkerLauncher.
func (d *Driver) TeardownWorker(_ context.Context, workItemID, _ string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.record("TeardownWorker:" + workItemID)
	delete(d.workers, workItemID)
	return nil
}

type stubWorker struct {
	status domain.WorkerStatus
	logs   string
}

// SetWorker installs or replaces a worker's status and logs; logs == ""
// makes WorkerLogs report ErrLogsUnavailable.
func (d *Driver) SetWorker(status domain.WorkerStatus, logs string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.workers == nil {
		d.workers = map[string]*stubWorker{}
	}
	d.workers[status.WorkItemID] = &stubWorker{status: status, logs: logs}
}

// InspectWorker implements domain.WorkerInspector.
func (d *Driver) InspectWorker(_ context.Context, workItemID, _ string) (domain.WorkerStatus, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	w, ok := d.workers[workItemID]
	if !ok {
		return domain.WorkerStatus{}, domain.ErrNotFound
	}
	return w.status, nil
}

// WorkerLogs implements domain.WorkerInspector.
func (d *Driver) WorkerLogs(_ context.Context, workItemID, _ string, _ domain.WorkerLogsOpts) (io.ReadCloser, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	w, ok := d.workers[workItemID]
	if !ok {
		return nil, domain.ErrNotFound
	}
	if w.logs == "" {
		return nil, domain.ErrLogsUnavailable
	}
	return io.NopCloser(strings.NewReader(w.logs)), nil
}
