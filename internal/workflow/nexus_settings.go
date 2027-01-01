// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// The runtime settings for Nexus: what they give new workers and jobs, and what
// still refers to their servers and subscriptions.

// NexusTrust says which Nexus servers Flow may contact, and keeps changes of that
// and of the settings out while something new starts to refer to them
// (nexustrust.Gate).
type NexusTrust interface {
	Admit() (release func())
	Allowed(url string, purpose domain.NexusPurpose) bool
}

// NexusLive is what the runtime settings change while Flow runs. Every Service on
// one database must have the same one.
type NexusLive struct {
	trust    NexusTrust
	settings atomic.Pointer[domain.NexusSettings]
	// workerTimeout is in seconds, 0 is unlimited, and nil not set yet.
	workerTimeout atomic.Pointer[uint32]

	mu sync.Mutex
	// launching has the instance and the possible nodes of the workers that are
	// being started, by a number of their own.
	launching map[int]NexusReference
	launches  int
}

// NewNexusLive returns a NexusLive without any settings yet.
func NewNexusLive(t NexusTrust) *NexusLive {
	l := &NexusLive{trust: t, launching: map[int]NexusReference{}}
	l.settings.Store(&domain.NexusSettings{})
	return l
}

// Set puts canonical settings into effect for whatever starts from now on.
func (l *NexusLive) Set(n domain.NexusSettings) { l.settings.Store(&n) }

// SetWorkerTimeout sets how many seconds a run of a worker that starts from now on
// may take, on any runtime, unless its instance says otherwise. 0 is unlimited.
func (l *NexusLive) SetWorkerTimeout(seconds uint32) { l.workerTimeout.Store(&seconds) }

// WithNexusLive makes the service take the defaults of Nexus workers, the nodes
// and the webhook subscriptions from l, and ask it before it uses a Nexus.
func (s *Service) WithNexusLive(l *NexusLive) *Service {
	if l != nil {
		s.live = l
	}
	return s
}

// nexusSettings returns the settings in effect, or nil if there are none.
func (s *Service) nexusSettings() *domain.NexusSettings { return s.live.settings.Load() }

// WakeWaitingWorkers tries the waiting worker starts again, for nodes that are new
// or approved again.
func (s *Service) WakeWaitingWorkers() {
	if s.workers != nil {
		s.retryQueuedSpawns(spawnWake{all: true})
	}
}

// admit keeps changes of the settings and approvals out until release is called.
func (s *Service) admit() (release func()) {
	if s.live.trust == nil {
		return func() {}
	}
	return s.live.trust.Admit()
}

// AdmitNexusUse is admit for those who check an instance's config and then save it.
func (s *Service) AdmitNexusUse() (release func()) { return s.admit() }

func (s *Service) nexusAllowed(url string, purpose domain.NexusPurpose) bool {
	return s.live.trust == nil || url == "" || s.live.trust.Allowed(url, purpose)
}

var errNexusBlocked = fmt.Errorf("%w: %w", domain.ErrRuntimeUnavailable, domain.ErrNexusBlocked)

// admitJob is admit for a step on the outcome of j. Nothing may follow from a job
// whose server isn't approved.
func (s *Service) admitJob(j *domain.NexusJob) (release func(), err error) {
	release = s.admit()
	if !s.nexusAllowed(j.NexusURL, domain.NexusPurposeJobs) {
		release()
		return nil, errNexusBlocked
	}
	return release, nil
}

// admitVM is admit for what a Nexus says about the VM of a. Nothing may follow from
// it if the node of that worker isn't approved.
func (s *Service) admitVM(ctx context.Context, a *domain.HoldAttempt) (release func(), err error) {
	release = s.admit()
	if s.live.trust == nil || a.TargetKind != domain.HoldTargetWorker {
		return release, nil
	}
	nodes, err := s.attemptNodes(ctx, a)
	if err != nil {
		release()
		return nil, err
	}
	for _, node := range nodes {
		if !s.nexusAllowed(node, domain.NexusPurposeWorkers) {
			release()
			return nil, errNexusBlocked
		}
	}
	return release, nil
}

// attemptNodes returns the node that the worker of a is on, or all nodes if Flow
// doesn't know it.
func (s *Service) attemptNodes(ctx context.Context, a *domain.HoldAttempt) ([]string, error) {
	itemID := strings.TrimPrefix(a.TargetID, "wkr_")
	runs, err := s.store.ListWorkerRuns(ctx, itemID)
	if err != nil {
		return nil, fmt.Errorf("list worker runs: %w", err)
	}
	for _, r := range slices.Backward(runs) {
		if r.VMID == a.VMID && r.NodeURL != "" {
			return []string{normalizeNode(r.NodeURL)}, nil
		}
	}
	item, err := s.store.GetWorkItem(ctx, itemID)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return nil, fmt.Errorf("read work item: %w", err)
	}
	if err == nil {
		if node := normalizeNode(s.recordedNode(ctx, item, nil)); node != "" {
			return []string{node}, nil
		}
	}
	return s.configuredNodes(), nil
}

// workerDefaults returns the defaults of new workers. The runtime settings only
// have those of Nexus workers.
func (s *Service) workerDefaults() WorkerDefaults {
	d := s.workers.defaults
	if n := s.nexusSettings(); n != nil && s.workers.limitsResources {
		d.Image, d.Shares, d.NetworkID = n.VMImage, n.WorkerShares, n.Network
	}
	return d
}

// workerTimeout returns how many seconds a run of an instance's worker may take: what
// the instance says, else the runtime setting. 0 is unlimited.
func (s *Service) workerTimeout(cfg runtimeInstanceConfig) int {
	if cfg.MaxDurationSec != nil {
		return *cfg.MaxDurationSec
	}
	if t := s.live.workerTimeout.Load(); t != nil {
		return int(*t)
	}
	return s.workers.defaults.MaxDurationSec
}

// cannotStartWorkers reports whether Flow has no runtime for workers, or a Nexus
// runtime without a node.
func (s *Service) cannotStartWorkers() bool {
	if s.workers == nil {
		return true
	}
	n := s.nexusSettings()
	return n != nil && s.workers.limitsResources && len(n.URLs) == 0
}

// beginLaunch notes that a worker is being started, which may end up on any of the
// nodes of its config, until end is called.
func (s *Service) beginLaunch(ctx context.Context, spec domain.WorkerSpec) (end func()) {
	if s.live.trust == nil {
		return func() {}
	}
	defer s.admit()()
	s.live.mu.Lock()
	defer s.live.mu.Unlock()
	id := s.live.launches
	s.live.launches++
	s.live.launching[id] = NexusReference{Nodes: s.startNodes(ctx, spec), InstanceID: spec.InstanceID}
	return func() {
		s.live.mu.Lock()
		defer s.live.mu.Unlock()
		delete(s.live.launching, id)
	}
}

// NexusReference is an active run or job, or the config of an instance or a
// template, and what it needs of the runtime settings.
type NexusReference struct {
	// Template says that a hook of a template names JobURLs. The instance is one that
	// has the template, or empty for the template by itself.
	Template bool
	// Nodes are the nodes of workers.
	Nodes []string
	// JobURLs are the destinations of jobs of this project and instance.
	JobURLs               []string
	ProjectID, InstanceID string
	// Subscription is what the events of a job have to come from.
	// AnySubscription means that Flow doesn't know which one that is.
	Subscription    string
	AnySubscription bool
}

// NexusReferences returns everything that refers to a Nexus server or subscription
// now.
func (s *Service) NexusReferences(ctx context.Context) ([]NexusReference, error) {
	var out []NexusReference
	s.live.mu.Lock()
	for _, r := range s.live.launching {
		out = append(out, r)
	}
	s.live.mu.Unlock()

	runs, err := s.store.ListOpenWorkerRuns(ctx)
	if err != nil {
		return nil, fmt.Errorf("list active worker runs: %w", err)
	}
	for _, r := range runs {
		node := r.NodeURL
		if node == "" && r.Outcome == domain.WorkerRunRunning { // from before migration 079
			node = s.recordedNode(ctx, &domain.WorkItem{ID: r.WorkItemID, InstanceID: r.InstanceID}, nil)
		}
		if node != "" {
			out = append(out, NexusReference{Nodes: []string{normalizeNode(node)}, ProjectID: r.ProjectID, InstanceID: r.InstanceID})
		}
	}
	teardowns, err := s.store.ListPendingWorkerTeardowns(ctx)
	if err != nil {
		return nil, fmt.Errorf("list worker teardowns: %w", err)
	}
	for _, t := range teardowns {
		ref := NexusReference{InstanceID: t.InstanceID}
		if node := normalizeNode(s.teardownNode(ctx, t)); node != "" {
			ref.Nodes = []string{node}
		} else {
			ref.Nodes = s.configuredNodes() // it looks on all of them
		}
		out = append(out, ref)
	}
	instances, err := s.store.ListInstances(ctx, "")
	if err != nil {
		return nil, fmt.Errorf("list instances: %w", err)
	}
	hooks, err := s.templateJobURLs(ctx)
	if err != nil {
		return nil, err
	}
	for _, urls := range hooks {
		out = append(out, NexusReference{Template: true, JobURLs: urls})
	}
	projects := map[string]string{}
	for _, short := range instances {
		inst, err := s.store.GetInstance(ctx, short.ID)
		if errors.Is(err, domain.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read instance: %w", err)
		}
		projects[inst.ID] = inst.ProjectID
		if urls := hooks[inst.TemplateID]; len(urls) > 0 {
			out = append(out, NexusReference{Template: true, JobURLs: urls, ProjectID: inst.ProjectID, InstanceID: inst.ID})
		}
		if ref := configReference(inst, inst.IntegrationConfigs); len(ref.Nodes)+len(ref.JobURLs) > 0 {
			out = append(out, ref)
		}
	}
	jobs, err := s.store.ListUnsettledNexusJobs(ctx)
	if err != nil {
		return nil, fmt.Errorf("list active nexus jobs: %w", err)
	}
	for _, j := range jobs {
		if j.NexusURL == "" {
			continue // refused before it went anywhere
		}
		out = append(out, NexusReference{
			JobURLs: []string{j.NexusURL}, ProjectID: projects[j.InstanceID], InstanceID: j.InstanceID,
			Subscription: j.WebhookSubscriptionID, AnySubscription: j.WebhookSubscriptionID == "",
		})
	}
	return out, nil
}

// templateJobURLs returns the servers that the submit_job hooks of the templates
// name, by the ID of the template.
func (s *Service) templateJobURLs(ctx context.Context) (map[string][]string, error) {
	templates, err := s.store.ListTemplates(ctx)
	if err != nil {
		return nil, fmt.Errorf("list templates: %w", err)
	}
	out := map[string][]string{}
	for _, short := range templates {
		t, err := s.store.GetTemplate(ctx, short.ID)
		if errors.Is(err, domain.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read template: %w", err)
		}
		if urls := hookJobURLs(t.IntegrationHooks); len(urls) > 0 {
			out[t.ID] = urls
		}
	}
	return out, nil
}

// hookJobURLs returns the servers that the submit_job hooks among hooks name.
func hookJobURLs(hooks []domain.IntegrationHook) []string {
	var out []string
	for _, h := range hooks {
		if h.AdapterType != "nexus" || h.Action != "submit_job" {
			continue
		}
		_ = checkNexusURL(h.Config, func(u string) error {
			if u != "" && !slices.Contains(out, u) {
				out = append(out, u)
			}
			return nil
		})
	}
	return out
}

// CheckTemplateNexusTrust is CheckInstanceNexusTrust for the hooks of a template.
func (s *Service) CheckTemplateNexusTrust(hooks, prev []domain.IntegrationHook) error {
	old := hookJobURLs(prev)
	for _, u := range hookJobURLs(hooks) {
		if !slices.Contains(old, u) && !s.nexusAllowed(u, domain.NexusPurposeJobs) {
			return fmt.Errorf("%w: submit_job hook: nexus_url: %w", domain.ErrValidation, domain.ErrNexusBlocked)
		}
	}
	return nil
}

// configReference returns the servers that the configs of inst name.
func configReference(inst *domain.WorkflowInstance, configs []domain.IntegrationConfig) NexusReference {
	ref := NexusReference{ProjectID: inst.ProjectID, InstanceID: inst.ID}
	add := func(list *[]string, u string) {
		if u = domain.NormalizeNexusURL(u); u != "" && !slices.Contains(*list, u) {
			*list = append(*list, u)
		}
	}
	for _, ic := range configs {
		// Each by itself: a mistake in another setting doesn't hide them.
		var raw map[string]json.RawMessage
		if json.Unmarshal(ic.Config, &raw) != nil {
			continue
		}
		str := func(key string) string {
			var v string
			_ = json.Unmarshal(raw[key], &v)
			return v
		}
		switch {
		case strings.EqualFold(ic.AdapterType, RuntimeAdapterType):
			var several []string
			_ = json.Unmarshal(raw["node_urls"], &several)
			for _, u := range append(several, str("node_url")) {
				add(&ref.Nodes, u)
			}
			profiles, _ := jobProfiles(runtimeInstanceConfig{JobProfiles: raw["job_profiles"]})
			for _, p := range profiles {
				add(&ref.JobURLs, p.NexusURL)
			}
		case strings.EqualFold(ic.AdapterType, "nexus"):
			add(&ref.JobURLs, str("nexus_url"))
		}
	}
	return ref
}

// CheckInstanceNexusTrust refuses configs of inst that name a server which isn't
// approved. Those that prev, the stored instance, names already stay allowed, so
// that the rest of it can still be changed; prev is nil for a new one.
func (s *Service) CheckInstanceNexusTrust(inst, prev *domain.WorkflowInstance) error {
	next := configReference(inst, inst.IntegrationConfigs)
	var old NexusReference
	if prev != nil {
		old = configReference(prev, prev.IntegrationConfigs)
	}
	for _, c := range []struct {
		next, old []string
		purpose   domain.NexusPurpose
		setting   string
	}{{next.Nodes, old.Nodes, domain.NexusPurposeWorkers, "node_url"}, {next.JobURLs, old.JobURLs, domain.NexusPurposeJobs, "nexus_url"}} {
		for _, u := range c.next {
			if !slices.Contains(c.old, u) && !s.nexusAllowed(u, c.purpose) {
				return fmt.Errorf("%w: %s: %w", domain.ErrValidation, c.setting, domain.ErrNexusBlocked)
			}
		}
	}
	return nil
}

// CheckDefaultShares returns ErrValidation if an instance whose workers get the
// default shares may not use all of shares.
func (s *Service) CheckDefaultShares(ctx context.Context, shares []string) error {
	if s.workers == nil || !s.workers.limitsResources || len(shares) == 0 {
		return nil
	}
	recorded, err := s.store.ListWorkerResources(ctx)
	if err != nil {
		return fmt.Errorf("list worker resources: %w", err)
	}
	instances, err := s.store.ListInstances(ctx, "")
	if err != nil {
		return fmt.Errorf("list instances: %w", err)
	}
	d := s.workerDefaults()
	for _, short := range instances {
		inst, err := s.store.GetInstance(ctx, short.ID)
		if errors.Is(err, domain.ErrNotFound) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read instance: %w", err)
		}
		cfg, ok := runtimeConfig(inst)
		if !ok || !keepsResourcesInScope(inst) || cfg.Shares != nil {
			continue
		}
		if r := d.Routing; r != nil && r.Resolver != nil && (cfg.Routing == nil || *cfg.Routing) && !s.workersNeedProvider() && (cfg.RoutingShares != nil || d.RoutingShares != nil) {
			continue
		}
		may := domain.NewWorkerResources(inst.ID, inst.ProjectID, recorded, slices.Concat(shares, d.RoutingShares))
		for _, share := range shares {
			if may.ShareRule(share) == "" {
				return fmt.Errorf("%w: nexus_worker_shares: not every instance that gets the default shares may use them; see the worker resources", domain.ErrValidation)
			}
		}
	}
	return nil
}

// ReconcileNexusJobs reads the unsettled jobs at urls again, or submits them, after
// their servers were approved again. What Nexus sent about them meanwhile was
// dropped, so only what it says now counts.
func (s *Service) ReconcileNexusJobs(ctx context.Context, urls []string) {
	if s.nexus == nil || len(urls) == 0 {
		return
	}
	s.nexus.wg.Go(func() {
		jobs, err := s.store.ListUnsettledNexusJobs(ctx)
		if err != nil {
			log.Warn("nexus jobs not read again", "err", err)
			return
		}
		for _, j := range jobs {
			if slices.Contains(urls, j.NexusURL) && s.nexusAllowed(j.NexusURL, domain.NexusPurposeJobs) {
				if err := s.reconcileNexusJob(ctx, j); err != nil {
					log.Warn("nexus job not read again; it can be synced with flow items sync", "job", j.JobID, "err", err)
				}
			}
		}
	})
}

// reconcileNexusJob brings the record of a job in line with its own Nexus.
func (s *Service) reconcileNexusJob(ctx context.Context, j *domain.NexusJob) error {
	switch {
	case j.WorkerRun && j.State == domain.NexusJobSubmitting:
		return nil // the worker asks again
	case j.State == domain.NexusJobWaitingDevice:
		s.retryNexusDeviceJob(j.JobID)
		return nil
	case j.State == domain.NexusJobSubmitFailed:
		return nil // for flow items sync, as ever
	case j.State == domain.NexusJobSubmitting:
		item, err := s.store.GetWorkItem(ctx, j.WorkItemID)
		if err != nil {
			return err
		}
		inst, err := s.store.GetInstance(ctx, item.InstanceID)
		if err != nil {
			return err
		}
		if item.CurrentStepID == j.WaitStepID {
			s.sendNexusJob(ctx, inst, item, j)
		}
		return nil
	}
	st, err := s.nexus.getJob(ctx, j)
	if err != nil {
		return err
	}
	release, err := s.admitJob(j)
	if err != nil {
		return err
	}
	defer release()
	updated, err := s.updateNexusJob(ctx, j.JobID, func(j *domain.NexusJob) {
		applyNexusStatus(j, st)
		j.Settled = j.Settled || j.WorkerRun && domain.NexusJobTerminal(j.State)
	})
	if err != nil || updated.WorkerRun || updated.Settled {
		return err
	}
	if item, err := s.store.GetWorkItem(ctx, updated.WorkItemID); err == nil {
		if _, stale, serr := s.nexusJobStale(ctx, item, updated); serr == nil && !stale {
			s.recordNexusOnItem(ctx, item, updated)
		}
	}
	if updated.ArtifactsKnown || domain.NexusJobTerminal(updated.State) {
		s.settleNexusJobAsync(ctx, updated.JobID)
	}
	return nil
}
