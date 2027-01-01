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

// importLookupTimeout bounds all questions of the import to Nexus and Hive while
// it delays Flow's start, importRetryTimeout those of a later try.
const (
	importLookupTimeout = 15 * time.Second
	importRetryTimeout  = 2 * time.Minute
)

// importRetryInterval is how often Flow tries an import again that Nexus or Hive
// held up.
const importRetryInterval = 30 * time.Second

// importActor is recorded as who set the imported owners.
const importActor = "flow"

// keepsResourcesInScope reports whether the instance's workers may only use the
// shares and drives that it or its project owns: always, unless its runtime
// config says "keep_resources_in_scope": false.
func keepsResourcesInScope(inst *domain.WorkflowInstance) bool {
	cfg, _ := runtimeConfig(inst)
	return cfg.KeepResourcesInScope == nil || *cfg.KeepResourcesInScope
}

// CheckInstanceRuntimeConfig refuses bad review_flags, bad nodes, a bad tool_vm, a bad
// max_duration_sec and more than one runtime config. Only the first
// one counts, and which one is first can change when the instance is loaded
// again: the checks of a save would look at another one than its workers use.
func (s *Service) CheckInstanceRuntimeConfig(configs []domain.IntegrationConfig) error {
	n := 0
	for _, ic := range configs {
		if strings.EqualFold(ic.AdapterType, RuntimeAdapterType) {
			n++
			if err := checkReviewFlags(ic.Config); err != nil {
				return err
			}
			if err := s.checkWorkerNodes(ic.Config); err != nil {
				return err
			}
			if err := checkToolVM(ic.Config); err != nil {
				return err
			}
			if err := checkMaxDuration(ic.Config); err != nil {
				return err
			}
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
	d := s.workerDefaults()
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
	spec.Resources = spec.Resources.WithProfileShare(spec.ProfileShare)
	return spec, nil
}

// shareRules says for each share of a started worker which rule allowed it.
func shareRules(spec domain.WorkerSpec) map[string]domain.ShareRule {
	rules := map[string]domain.ShareRule{}
	for _, share := range spec.Shares {
		if rule := spec.Resources.ShareRule(share); rule != "" {
			rules[share] = rule
		}
	}
	return rules
}

// recordImplicitShare records in the audit log that a started worker got its
// credential share by the implicit team rule, once per instance and share.
func (s *Service) recordImplicitShare(ctx context.Context, inst *domain.WorkflowInstance, spec domain.WorkerSpec) {
	share := spec.ProfileShare
	if !spec.Resources.ImplicitShare(share) {
		return
	}
	s.workers.implicitShareMu.Lock()
	defer s.workers.implicitShareMu.Unlock()
	ctx = context.WithoutCancel(ctx)
	events, err := s.store.ListAuditEventsFiltered(ctx, domain.AuditFilter{WorkflowID: spec.InstanceID, EventType: string(domain.AuditEventWorkerShareImplicitlyUsed)})
	if err != nil { // rather twice than never
		log.Warn("worker resources: audit history", "instance", spec.InstanceID, "err", err)
	}
	for _, e := range events {
		var p struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(e.Payload, &p) == nil && p.Name == share {
			return
		}
	}
	payload := map[string]any{"kind": domain.WorkerResourceShare, "name": share, "work_item_id": spec.WorkItemID}
	if spec.Routing != nil {
		payload["candidate_id"], payload["account"] = spec.Routing.CandidateID, spec.Routing.Account
	}
	s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventWorkerShareImplicitlyUsed, WorkflowID: spec.InstanceID, Payload: mustMarshalJSON(payload)})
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
			errs = append(errs, s.checkResourceRef(ctx, resources, ref, s.nodesOf(inst)))
		}
	}
	return errors.Join(errs...)
}

// nodesOf returns the nodes that the instance's workers may start on.
func (s *Service) nodesOf(inst *domain.WorkflowInstance) []string {
	cfg, _ := runtimeConfig(inst)
	return s.candidateNodes(cfg.NodeURL, cfg.NodeURLs)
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
	if tool, err := parseToolVM(cfg.ToolVM); err == nil && tool != nil {
		add(domain.WorkerResourceDrive, tool.DependencyDrive)
	}
	shares := slices.Concat(spec.Shares, cfg.RoutingShares, slices.Sorted(maps.Values(cfg.CredentialSourceShares)))
	for _, share := range shares {
		if strings.TrimSpace(share) != s.workerDefaults().AuthParentShare { // never mounted
			add(domain.WorkerResourceShare, share)
		}
	}
	return out
}

// checkResourceRef checks a share, or a drive given by name or ID, which has to be
// allowed under the name it has on each of nodes.
func (s *Service) checkResourceRef(ctx context.Context, resources *domain.WorkerResources, ref domain.WorkerResourceRef, nodes []string) error {
	if ref.Kind == domain.WorkerResourceShare {
		return resources.CheckShare(ref.Name)
	}
	if resources.Unlimited() {
		return nil
	}
	names, err := s.driveNames(ctx, ref.Name, nodes)
	if err != nil {
		log.Debug("worker resources: drive lookup", "drive", ref.Name, "err", err)
		names = []string{ref.Name}
	}
	for _, name := range names {
		if err := resources.CheckDrive(name, ref.Name); err != nil {
			return err
		}
	}
	return nil
}

// driveNames returns the names of the drives that a config calls ref on nodes: one
// name, unless ref is the ID of different drives. A node without the drive, or that
// does not answer while another one has it, does not count. A drive that no node
// has is called ref. The error means that the runtime could not say.
func (s *Service) driveNames(ctx context.Context, ref string, nodes []string) ([]string, error) {
	resolver, ok := s.workers.launcher.(domain.WorkerDriveResolver)
	if !ok {
		return []string{ref}, nil
	}
	if len(nodes) == 0 {
		nodes = []string{""} // any
	}
	var names []string
	var failed []error
	for _, node := range nodes {
		name, err := resolver.WorkerDriveName(ctx, ref, node)
		switch {
		case errors.Is(err, domain.ErrNotFound):
		case err != nil:
			failed = append(failed, err)
		case !slices.Contains(names, name):
			names = append(names, name)
		}
	}
	if len(names) > 0 {
		return names, nil
	}
	if len(failed) > 0 {
		return nil, errors.Join(failed...)
	}
	return []string{ref}, nil
}

// ImportWorkerResources gives existing instances what their workers use, once
// per database, so that keep_resources_in_scope can apply to them without
// refusing what worked before:
//
//   - The drives that an instance's config names now belong to that instance; if
//     several name the same one, to each of them.
//   - So do the shares that its config names, and the credential shares of the
//     routing candidates of its workers. The daemon's default shares need no
//     owner; one would take them from all other instances.
//   - What else the deprecated --worker-resource-projects lists is recorded
//     without an owner.
//
// Nobody gets what the deprecated setting refused so far. Drives that only work
// items name are not imported.
//
// If Nexus cannot say what a drive is called, or Hive which candidates an agent
// has, nothing is imported: a wrong or missing owner would stay. That is logged
// and not an error, so that Flow starts without them. RetryWorkerResourceImport
// tries again, and until then worker starts wait instead of being refused.
func (s *Service) ImportWorkerResources(ctx context.Context) error {
	if s.workers == nil || !s.workers.limitsResources {
		return nil
	}
	if s.workerDefaults().ResourceProjects != nil {
		log.Warn("--worker-resource-projects is deprecated; it is imported once and has no effect afterwards. Use 'flow worker-resources' and remove it")
	}
	return s.importWorkerResources(ctx, importLookupTimeout)
}

// RetryWorkerResourceImport repeats an import that Nexus or Hive held up until it
// is done or ctx ends, and then tries the worker starts that waited for it.
func (s *Service) RetryWorkerResourceImport(ctx context.Context) {
	s.retryWorkerResourceImport(ctx, importRetryInterval)
}

func (s *Service) retryWorkerResourceImport(ctx context.Context, interval time.Duration) {
	if s.workers == nil || !s.workers.importPending.Load() {
		return
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for s.workers.importPending.Load() {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := s.importWorkerResources(ctx, importRetryTimeout); err != nil {
			log.Error("worker shares and drives were not imported; Flow tries again", "err", err)
		}
	}
	s.retryQueuedSpawns(spawnWake{all: true})
	s.WarnRefusedWorkerResources(ctx)
}

// importHeldUpError means that Nexus or Hive could not say what an instance uses.
type importHeldUpError struct{ err error }

func (e *importHeldUpError) Error() string { return e.err.Error() }
func (e *importHeldUpError) Unwrap() error { return e.err }

func (s *Service) importWorkerResources(ctx context.Context, timeout time.Duration) error {
	done, err := s.store.WorkerResourcesImported(ctx)
	if err != nil {
		return err
	}
	if done {
		s.workers.importPending.Store(false)
		return nil
	}
	list, err := s.resourcesToImport(ctx, timeout)
	var heldUp *importHeldUpError
	if errors.As(err, &heldUp) {
		s.workers.importPending.Store(true)
		log.Error("worker shares and drives were not imported, so worker starts wait; Flow tries again until Nexus and Hive answer", "err", err)
		return nil
	}
	if err != nil {
		return fmt.Errorf("import worker resources: %w", err)
	}
	imported, err := s.store.ImportWorkerResources(ctx, list)
	if err != nil {
		return err
	}
	s.workers.importPending.Store(false)
	if !imported { // another Flow was faster
		return nil
	}
	owners := map[string][]string{}
	for _, r := range list {
		names := []string{}
		for _, o := range r.Owners {
			names = append(names, o.String())
		}
		owners[r.String()] = names
	}
	log.Info("imported the owners of worker shares and drives", "resources", len(list))
	s.recordAudit(ctx, nil, domain.AuditEvent{Type: domain.AuditEventWorkerResourcesImported, AgentID: importActor,
		Payload: mustMarshalJSON(map[string]any{"resources": owners, "from_flag": s.workerDefaults().ResourceProjects != nil})})
	return nil
}

// resourcesToImport returns the records that ImportWorkerResources stores. An
// *importHeldUpError means that Nexus or Hive could not be asked.
func (s *Service) resourcesToImport(ctx context.Context, timeout time.Duration) ([]*domain.WorkerResource, error) {
	instances, err := s.loadInstances(ctx, "")
	if err != nil {
		return nil, err
	}
	d := s.workerDefaults()
	flag := d.ResourceProjects
	now := time.Now().UTC()
	found := map[domain.WorkerResourceRef]*domain.WorkerResource{}
	record := func(ref domain.WorkerResourceRef) *domain.WorkerResource {
		if found[ref] == nil {
			found[ref] = &domain.WorkerResource{WorkerResourceRef: ref, UpdatedBy: importActor, UpdatedAt: now}
		}
		return found[ref]
	}
	// own gives ref to inst, unless the deprecated setting refused it or every
	// instance may use it without an owner.
	own := func(inst *domain.WorkflowInstance, ref domain.WorkerResourceRef) {
		listed := flag.Lists(ref, inst.ProjectID)
		isDefault := ref.Kind == domain.WorkerResourceShare && (slices.Contains(d.Shares, ref.Name) || slices.Contains(d.RoutingShares, ref.Name))
		if ref.Validate() != nil || strings.Contains(ref.Name, "*") || (!listed && (isDefault || flag.Limits(ref.Kind))) {
			return
		}
		r := record(ref)
		r.Owners = append(r.Owners, domain.WorkerResourceOwner{Kind: domain.WorkerResourceOwnerInstance, ID: inst.ID})
	}
	lookupCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for _, inst := range instances {
		cfg, ok := runtimeConfig(inst)
		if !ok {
			continue
		}
		for _, ref := range s.namedResources(inst) {
			if ref.Kind == domain.WorkerResourceDrive {
				names, err := s.driveNames(lookupCtx, ref.Name, s.nodesOf(inst))
				if errors.Is(err, domain.ErrValidation) {
					// Its node_url is unknown: no worker of it can start, and
					// waiting for a fix would hold up all other instances.
					log.Warn("worker resources: drive not imported", "instance", inst.ID, "drive", ref.Name, "err", err)
					continue
				}
				if err != nil {
					return nil, &importHeldUpError{fmt.Errorf("look up drive %q of instance %s: %w", ref.Name, inst.ID, err)}
				}
				for _, name := range names {
					own(inst, domain.WorkerResourceRef{Kind: ref.Kind, Name: name})
				}
				continue
			}
			own(inst, ref)
		}
		// Finished items count, too: the next one may name the same agent.
		items, err := s.store.ListWorkItems(ctx, inst.ID, "", "", "")
		if err != nil {
			return nil, err
		}
		err = s.candidates(lookupCtx, cfg, inst, items, func(_ string, c domain.RoutingCandidate) {
			if share, err := s.configuredShare(cfg, c); err == nil && share != "" {
				own(inst, domain.WorkerResourceRef{Kind: domain.WorkerResourceShare, Name: share})
			}
		}, func(agent string, err error) error {
			if errors.Is(err, domain.ErrValidation) { // its workers cannot start either
				log.Warn("worker resources: credential shares not imported", "instance", inst.ID, "agent", agent, "err", err)
				return nil
			}
			return &importHeldUpError{fmt.Errorf("resolve the routing candidates of agent %q for instance %s: %w", agent, inst.ID, err)}
		})
		if err != nil {
			return nil, err
		}
	}
	for ref := range flag {
		record(ref)
	}
	for _, r := range found {
		r.Owners = domain.SortWorkerResourceOwners(r.Owners)
	}
	return slices.SortedFunc(maps.Values(found), func(a, b *domain.WorkerResource) int { return cmp.Compare(a.String(), b.String()) }), nil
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
