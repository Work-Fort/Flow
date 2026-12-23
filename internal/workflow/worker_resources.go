// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// driveLookupTimeout bounds the drive lookups for one instance config.
const driveLookupTimeout = 5 * time.Second

// importLookupTimeout bounds all drive lookups of the import, which delays
// Flow's start.
const importLookupTimeout = 15 * time.Second

// importActor is recorded as who set the imported owners.
const importActor = "flow"

// keepsResourcesInScope reports whether the instance's workers may only use the
// shares and drives that it or its project owns: always, unless its runtime
// config says "keep_resources_in_scope": false.
func keepsResourcesInScope(inst *domain.WorkflowInstance) bool {
	cfg, _ := runtimeConfig(inst)
	return cfg.KeepResourcesInScope == nil || *cfg.KeepResourcesInScope
}

// CheckInstanceRuntimeConfig refuses more than one runtime config. Only the first
// one counts, and which one is first can change when the instance is loaded
// again: the checks of a save would look at another one than its workers use.
func (s *Service) CheckInstanceRuntimeConfig(configs []domain.IntegrationConfig) error {
	n := 0
	for _, ic := range configs {
		if strings.EqualFold(ic.AdapterType, RuntimeAdapterType) {
			n++
		}
	}
	if n > 1 {
		return fmt.Errorf("%w: an instance can have only one runtime config, got %d", domain.ErrValidation, n)
	}
	return nil
}

// CheckInstanceResourceScope refuses a keep_resources_in_scope of the wrong
// type, which would turn the instance's workers off.
func (s *Service) CheckInstanceResourceScope(configs []domain.IntegrationConfig) error {
	for _, ic := range configs {
		if !strings.EqualFold(ic.AdapterType, RuntimeAdapterType) || len(ic.Config) == 0 {
			continue
		}
		var raw map[string]json.RawMessage
		if json.Unmarshal(ic.Config, &raw) != nil {
			continue
		}
		var cfg struct {
			Keep *bool `json:"keep_resources_in_scope"`
		}
		if err := json.Unmarshal(ic.Config, &cfg); err != nil {
			return fmt.Errorf("%w: runtime config: keep_resources_in_scope must be true or false", domain.ErrValidation)
		}
	}
	return nil
}

// LeavesResourceScope reports whether saving inst turns keep_resources_in_scope
// off. prev is the stored instance, nil for a new one.
func (s *Service) LeavesResourceScope(inst, prev *domain.WorkflowInstance) bool {
	return !keepsResourcesInScope(inst) && keepsResourcesInScope(prev)
}

// RecordResourceScope records in the audit log that inst, as stored now, has
// another keep_resources_in_scope than prev, which is nil for a new instance.
func (s *Service) RecordResourceScope(ctx context.Context, inst, prev *domain.WorkflowInstance, actor string) {
	keep := keepsResourcesInScope(inst)
	if keep == keepsResourcesInScope(prev) {
		return
	}
	s.recordAudit(context.WithoutCancel(ctx), inst, domain.AuditEvent{Type: domain.AuditEventWorkerResourceScopeChanged, WorkflowID: inst.ID, AgentID: actor,
		Payload: mustMarshalJSON(map[string]any{"keep_resources_in_scope": keep, "actor": actor})})
}

// workerResources returns what the instance's workers may use, or nil if the
// launcher has no shares and drives.
func (s *Service) workerResources(ctx context.Context, inst *domain.WorkflowInstance) (*domain.WorkerResources, error) {
	if s.workers == nil || !s.workers.limitsResources {
		return nil, nil
	}
	if !keepsResourcesInScope(inst) {
		return domain.UnlimitedWorkerResources(), nil
	}
	recorded, err := s.store.ListWorkerResources(ctx)
	if err != nil {
		return nil, err
	}
	d := s.workers.defaults
	return domain.NewWorkerResources(inst.ID, inst.ProjectID, recorded, slices.Concat(d.Shares, d.RoutingShares)), nil
}

// withResources adds to spec what its instance's workers may use now.
func (s *Service) withResources(ctx context.Context, spec domain.WorkerSpec) (domain.WorkerSpec, error) {
	if !s.workers.limitsResources {
		return spec, nil
	}
	inst, err := s.store.GetInstance(ctx, spec.InstanceID)
	if err != nil {
		return spec, fmt.Errorf("look up the instance's shares and drives: %w", err)
	}
	if spec.Resources, err = s.workerResources(ctx, inst); err != nil {
		return spec, fmt.Errorf("look up the instance's shares and drives: %w", err)
	}
	return spec, nil
}

// CheckInstanceWorkerResources returns ErrPermissionDenied if inst names a share
// or drive that its workers may not use. What prev, the stored instance, already
// used is not checked again. prev is nil for a new instance: nothing can belong
// to it yet, so what nobody owns is let through and has to be assigned before
// its workers start.
//
// This only shows a mistake early. The launcher makes the check that counts,
// before each start.
func (s *Service) CheckInstanceWorkerResources(ctx context.Context, inst, prev *domain.WorkflowInstance) error {
	if _, ok := runtimeConfig(inst); !ok {
		return nil
	}
	resources, err := s.workerResources(ctx, inst)
	if err != nil || resources == nil {
		return err
	}
	if prev == nil {
		resources = resources.AllowUnowned()
	}
	old := map[domain.WorkerResourceRef]bool{}
	// With the setting just turned on again, everything is checked.
	if keepsResourcesInScope(prev) {
		for _, ref := range s.namedResources(prev) {
			old[ref] = true
		}
	}
	var errs []error
	ctx, cancel := context.WithTimeout(ctx, driveLookupTimeout)
	defer cancel()
	for _, ref := range s.namedResources(inst) {
		if !old[ref] {
			errs = append(errs, s.checkResourceRef(ctx, resources, ref, nodeURLOf(inst)))
		}
	}
	return errors.Join(errs...)
}

func nodeURLOf(inst *domain.WorkflowInstance) string {
	cfg, _ := runtimeConfig(inst)
	return strings.TrimSpace(cfg.NodeURL)
}

// namedResources returns the shares and drives that the instance's config names
// for its workers, including the daemon's default shares if it uses them. A
// drive's name may be its ID. The drives of items that name a repository of
// their own are not among them.
func (s *Service) namedResources(inst *domain.WorkflowInstance) []domain.WorkerResourceRef {
	cfg, ok := runtimeConfig(inst)
	if !ok || s.workers == nil {
		return nil
	}
	spec := s.workerSpec(cfg, inst, &domain.WorkItem{InstanceID: inst.ID}, nil)
	var out []domain.WorkerResourceRef
	add := func(kind domain.WorkerResourceKind, name string) {
		ref := domain.WorkerResourceRef{Kind: kind, Name: strings.TrimSpace(name)}
		if ref.Name != "" && !slices.Contains(out, ref) {
			out = append(out, ref)
		}
	}
	add(domain.WorkerResourceDrive, spec.MasterDrive)
	add(domain.WorkerResourceDrive, spec.SecretsDrive)
	shares := slices.Concat(spec.Shares, cfg.RoutingShares, slices.Sorted(maps.Values(cfg.CredentialSourceShares)))
	for _, share := range shares {
		if strings.TrimSpace(share) != s.workers.defaults.AuthParentShare { // never mounted
			add(domain.WorkerResourceShare, share)
		}
	}
	return out
}

// checkResourceRef checks a share, or a drive given by name or ID.
func (s *Service) checkResourceRef(ctx context.Context, resources *domain.WorkerResources, ref domain.WorkerResourceRef, nodeURL string) error {
	if ref.Kind == domain.WorkerResourceShare {
		return resources.CheckShare(ref.Name)
	}
	if resources.Unlimited() {
		return nil
	}
	return resources.CheckDrive(s.driveName(ctx, ref.Name, nodeURL), ref.Name)
}

// driveName returns the name of the drive that a config calls ref. If the
// runtime cannot say, it is ref itself.
func (s *Service) driveName(ctx context.Context, ref, nodeURL string) string {
	name, err := s.lookupDriveName(ctx, ref, nodeURL)
	if err != nil {
		log.Debug("worker resources: drive lookup", "drive", ref, "err", err)
		return ref
	}
	return name
}

// lookupDriveName is driveName for callers that must know when the runtime
// could not say. A drive that does not exist is called ref.
func (s *Service) lookupDriveName(ctx context.Context, ref, nodeURL string) (string, error) {
	resolver, ok := s.workers.launcher.(domain.WorkerDriveResolver)
	if !ok {
		return ref, nil
	}
	name, err := resolver.WorkerDriveName(ctx, ref, nodeURL)
	if errors.Is(err, domain.ErrNotFound) {
		return ref, nil
	}
	return name, err
}

// ImportWorkerResources gives existing instances what they use, once per
// database, so that keep_resources_in_scope can apply to them:
//
//   - The drives that an instance's config names now belong to that instance; if
//     several name the same one, to each of them.
//   - A share that the deprecated --worker-resource-projects lists belongs to the
//     instances that name it.
//   - What else that setting lists is recorded without an owner.
//
// Nobody gets what the deprecated setting refused so far.
//
// If the runtime cannot say what a drive is called, nothing is imported and the
// next start tries again: an owner recorded under a wrong name would stay wrong.
// That is logged and not an error, so that Flow starts without its runtime.
func (s *Service) ImportWorkerResources(ctx context.Context) error {
	if s.workers == nil || !s.workers.limitsResources {
		return nil
	}
	flag := s.workers.defaults.ResourceProjects
	if flag != nil {
		log.Warn("--worker-resource-projects is deprecated; it is imported once and has no effect afterwards. Use 'flow worker-resources' and remove it")
	}
	if done, err := s.store.WorkerResourcesImported(ctx); err != nil || done {
		return err
	}
	instances, err := s.loadInstances(ctx, "")
	if err != nil {
		return fmt.Errorf("import worker resources: %w", err)
	}
	now := time.Now().UTC()
	found := map[domain.WorkerResourceRef]*domain.WorkerResource{}
	record := func(ref domain.WorkerResourceRef) *domain.WorkerResource {
		if found[ref] == nil {
			found[ref] = &domain.WorkerResource{WorkerResourceRef: ref, UpdatedBy: importActor, UpdatedAt: now}
		}
		return found[ref]
	}
	lookupCtx, cancel := context.WithTimeout(ctx, importLookupTimeout)
	defer cancel()
	for _, inst := range instances {
		for _, ref := range s.namedResources(inst) {
			if ref.Kind == domain.WorkerResourceDrive {
				name, err := s.lookupDriveName(lookupCtx, ref.Name, nodeURLOf(inst))
				if errors.Is(err, domain.ErrValidation) {
					// Its node_url is unknown: no worker of it can start, and
					// waiting for a fix would hold up all other instances.
					log.Warn("worker resources: drive not imported", "instance", inst.ID, "drive", ref.Name, "err", err)
					continue
				}
				if err != nil {
					log.Error("worker shares and drives were not imported, so workers may be refused; restart Flow when Nexus answers",
						"instance", inst.ID, "drive", ref.Name, "err", err)
					return nil
				}
				ref.Name = name
			}
			limited := ref.Kind == domain.WorkerResourceShare || flag.Limits(ref.Kind)
			if ref.Validate() != nil || (limited && !flag.Lists(ref, inst.ProjectID)) {
				continue
			}
			r := record(ref)
			r.Owners = append(r.Owners, domain.WorkerResourceOwner{Kind: domain.WorkerResourceOwnerInstance, ID: inst.ID})
		}
	}
	for ref := range flag {
		record(ref)
	}
	list := slices.SortedFunc(maps.Values(found), func(a, b *domain.WorkerResource) int { return cmp.Compare(a.String(), b.String()) })
	imported, err := s.store.ImportWorkerResources(ctx, list)
	if err != nil || !imported { // not imported: another Flow was faster
		return err
	}
	owners := map[string][]string{}
	for _, r := range list {
		names := []string{}
		for _, o := range domain.SortWorkerResourceOwners(r.Owners) {
			names = append(names, o.String())
		}
		owners[r.String()] = names
	}
	log.Info("imported the owners of worker shares and drives", "resources", len(list))
	s.recordAudit(ctx, nil, domain.AuditEvent{Type: domain.AuditEventWorkerResourcesImported, AgentID: importActor,
		Payload: mustMarshalJSON(map[string]any{"resources": owners, "from_flag": flag != nil})})
	return nil
}

// ListWorkerResources returns who owns which share or drive.
func (s *Service) ListWorkerResources(ctx context.Context) ([]*domain.WorkerResource, error) {
	return s.store.ListWorkerResources(ctx)
}

// SetWorkerResourceOwners replaces the owners of a share or drive, given by
// name, and returns the record. Owners must exist. Without owners the record is
// removed: only the daemon's default shares can then still be used.
func (s *Service) SetWorkerResourceOwners(ctx context.Context, ref domain.WorkerResourceRef, owners []domain.WorkerResourceOwner, actor string) (*domain.WorkerResource, error) {
	if err := ref.Validate(); err != nil {
		return nil, err
	}
	for _, o := range owners {
		var err error
		switch o.Kind {
		case domain.WorkerResourceOwnerInstance:
			_, err = s.store.GetInstance(ctx, o.ID)
		case domain.WorkerResourceOwnerProject:
			_, err = s.store.GetProject(ctx, o.ID)
		default:
			return nil, fmt.Errorf("%w: unknown owner kind %q (want instance or project)", domain.ErrValidation, o.Kind)
		}
		if errors.Is(err, domain.ErrNotFound) {
			return nil, fmt.Errorf("%w: there is no %s %q", domain.ErrValidation, o.Kind, o.ID)
		}
		if err != nil {
			return nil, err
		}
	}
	r := &domain.WorkerResource{WorkerResourceRef: ref, Owners: domain.SortWorkerResourceOwners(owners), UpdatedBy: actor, UpdatedAt: time.Now().UTC()}
	previous, err := s.store.PutWorkerResource(ctx, r)
	if err != nil {
		return nil, err
	}
	s.recordAudit(context.WithoutCancel(ctx), nil, domain.AuditEvent{Type: domain.AuditEventWorkerResourceOwnersChanged, AgentID: actor,
		Payload: mustMarshalJSON(map[string]any{"kind": ref.Kind, "name": ref.Name, "actor": actor,
			"owners": append([]domain.WorkerResourceOwner{}, r.Owners...), "previous_owners": append([]domain.WorkerResourceOwner{}, previous...)})})
	return r, nil
}
