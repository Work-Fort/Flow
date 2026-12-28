// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"fmt"

	"github.com/Work-Fort/Flow/internal/domain"
)

// WorkerResourceSnapshot is what a Flow daemon has stored about its workers'
// shares and drives, as far as DryRunWorkerResources needs it.
type WorkerResourceSnapshot struct {
	Instances []*domain.WorkflowInstance // with their integration configs
	Items     map[string][]*domain.WorkItem
	Templates map[string]*domain.WorkflowTemplate
	Projects  map[string]*domain.Project // without those that may not be read
	// Imported: the daemon has records of owners, so its next start imports none.
	Imported  bool
	Resources []*domain.WorkerResource
}

// DryRunWorkerResources reports what this version of Flow would refuse the
// workers in snap, and the records it would have after its start. It stores
// nothing. It fails if Nexus or Hive cannot say what the import needs.
func DryRunWorkerResources(ctx context.Context, snap WorkerResourceSnapshot, launcher domain.WorkerLauncher, defaults WorkerDefaults) (*WorkerResourceReport, []*domain.WorkerResource, error) {
	store := &snapshotStore{snap: snap}
	// No evaluators: neither the import nor the check moves items or runs rules.
	s := New(store, nil, domain.Evaluators{}).WithWorkers(launcher, defaults)
	if s.workers == nil || !s.workers.limitsResources {
		return nil, nil, errors.New("no Nexus worker runtime is configured, so no shares and drives are checked")
	}
	if !snap.Imported {
		list, err := s.resourcesToImport(ctx, importRetryTimeout)
		if err != nil {
			return nil, nil, fmt.Errorf("the import at the start would not succeed: %w", err)
		}
		store.snap.Resources = list
	}
	report, err := s.CheckWorkerResources(ctx, snap.Instances)
	return report, store.snap.Resources, err
}

// snapshotStore answers the reads of the import and the check. It has no other
// method of domain.Store.
type snapshotStore struct {
	domain.Store
	snap WorkerResourceSnapshot
}

func (s *snapshotStore) ListInstances(context.Context, string) ([]*domain.WorkflowInstance, error) {
	return s.snap.Instances, nil
}

func (s *snapshotStore) GetInstance(_ context.Context, id string) (*domain.WorkflowInstance, error) {
	for _, inst := range s.snap.Instances {
		if inst.ID == id {
			return inst, nil
		}
	}
	return nil, fmt.Errorf("%w: instance %s", domain.ErrNotFound, id)
}

func (s *snapshotStore) GetProject(_ context.Context, id string) (*domain.Project, error) {
	if p := s.snap.Projects[id]; p != nil {
		return p, nil
	}
	return nil, fmt.Errorf("%w: project %s", domain.ErrNotFound, id)
}

func (s *snapshotStore) GetTemplate(_ context.Context, id string) (*domain.WorkflowTemplate, error) {
	if t := s.snap.Templates[id]; t != nil {
		return t, nil
	}
	return nil, fmt.Errorf("%w: template %s", domain.ErrNotFound, id)
}

func (s *snapshotStore) ListWorkItems(_ context.Context, instanceID, _, _ string, _ domain.Priority) ([]*domain.WorkItem, error) {
	return append([]*domain.WorkItem(nil), s.snap.Items[instanceID]...), nil // the caller filters it in place
}

func (s *snapshotStore) ListWorkerResources(context.Context) ([]*domain.WorkerResource, error) {
	return s.snap.Resources, nil
}
