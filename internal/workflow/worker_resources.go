// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// driveLookupTimeout bounds the drive lookups for one instance config.
const driveLookupTimeout = 5 * time.Second

// CheckInstanceWorkerResources returns ErrPermissionDenied if inst names a share
// or drive that its project may not use for workers. What prev, the stored
// instance, already used is not checked again; prev is nil for a new instance.
//
// This only shows a mistake early. The launcher makes the check that counts,
// before each start.
func (s *Service) CheckInstanceWorkerResources(ctx context.Context, inst, prev *domain.WorkflowInstance) error {
	return errors.Join(s.refusedWorkerResources(ctx, inst, prev)...)
}

// WarnRefusedWorkerResources logs a warning for each instance whose stored
// config names a share or drive that its project may not use.
func (s *Service) WarnRefusedWorkerResources(ctx context.Context) {
	if s.workers == nil || s.workers.defaults.Resources == nil {
		return
	}
	instances, err := s.loadInstances(ctx, "")
	if err != nil {
		log.Warn("worker resources: list instances", "err", err)
		return
	}
	for _, inst := range instances {
		for _, err := range s.refusedWorkerResources(ctx, inst, nil) {
			log.Warn("workers of this project will not start; check --worker-resource-projects",
				"project", inst.ProjectID, "instance", inst.ID, "err", err)
		}
	}
}

// refusedWorkerResources checks the shares and drives of a worker whose item
// names no repository of its own.
func (s *Service) refusedWorkerResources(ctx context.Context, inst, prev *domain.WorkflowInstance) []error {
	if s.workers == nil || s.workers.defaults.Resources == nil {
		return nil
	}
	resources := s.workers.defaults.Resources
	spec, ok := s.itemlessSpec(inst)
	if !ok {
		return nil
	}
	old, _ := s.itemlessSpec(prev)

	var refused []error
	for _, share := range spec.Shares {
		if slices.Contains(old.Shares, share) {
			continue
		}
		if err := resources.CheckShare(spec.ProjectID, share); err != nil {
			refused = append(refused, err)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, driveLookupTimeout)
	defer cancel()
	for _, drive := range []string{spec.MasterDrive, spec.SecretsDrive} {
		if drive == "" || drive == old.MasterDrive || drive == old.SecretsDrive {
			continue
		}
		if err := s.checkDriveRef(ctx, resources, spec, drive); err != nil {
			refused = append(refused, err)
		}
	}
	return refused
}

func (s *Service) itemlessSpec(inst *domain.WorkflowInstance) (domain.WorkerSpec, bool) {
	cfg, ok := runtimeConfig(inst)
	if !ok {
		return domain.WorkerSpec{}, false
	}
	return s.workerSpec(cfg, inst, &domain.WorkItem{InstanceID: inst.ID}, nil), true
}

// checkDriveRef checks a drive given by name or ID. Whatever is not an allowed
// name is looked up, in case it is the ID of an allowed drive.
func (s *Service) checkDriveRef(ctx context.Context, resources *domain.WorkerResources, spec domain.WorkerSpec, ref string) error {
	refused := resources.CheckDrive(spec.ProjectID, ref, ref)
	resolver, ok := s.workers.launcher.(domain.WorkerDriveResolver)
	if refused == nil || !ok {
		return refused
	}
	name, err := resolver.WorkerDriveName(ctx, ref, spec.NodeURL)
	if err != nil {
		log.Debug("worker resources: drive lookup", "drive", ref, "err", err)
		return refused
	}
	return resources.CheckDrive(spec.ProjectID, name, ref)
}
