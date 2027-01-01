// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/liveness"
)

// RuntimeAdapterType is the integration_configs adapter_type that opts a
// workflow instance into ephemeral per-work-item worker VMs.
const RuntimeAdapterType = "runtime"

// DefaultWorkerSteps lists the step keys during which a work item keeps a
// worker runtime alive when the instance config does not override it.
var DefaultWorkerSteps = []string{"in_progress"}

// DefaultWorkerEnv is the base environment for every worker VM. The empty
// ADJUTANT_SHARKFIN_HANDLE means the worker claims no role handle (such as
// @combine) at boot; it is still reachable on Sharkfin under its own identity
// (ADJUTANT_AGENT_NAME), which follows its mentions and DMs while it runs.
//
// Flow pins no runtime or model (no ADJUTANT_ACP_MODE): Adjutant hydrates
// those defaults from Hive provisioning (GET /v1/agents/me/provisioning)
// unless quota routing supplies ADJUTANT_DISPATCH_PROFILE_JSON or the daemon
// or instance env sets them explicitly.
func DefaultWorkerEnv() map[string]string {
	return map[string]string{
		"ADJUTANT_SHARKFIN_HANDLE": "",
	}
}

// EnvWorkerTimeout tells the worker's runner when to wrap up and end: a Go duration,
// or 0 for never.
const EnvWorkerTimeout = "ADJUTANT_WORKER_TIMEOUT"

// workerWrapUpSec is how much longer than the worker's timeout its VM may run: 5
// minutes for the runner to push the work after the timeout, and 2 to spare.
const workerWrapUpSec = 7 * 60

func workerTimeoutEnv(seconds int) string {
	if seconds == 0 {
		return "0"
	}
	return fmt.Sprintf("%ds", seconds)
}

// vmMaxDuration returns the max_duration_sec of the VM of a worker with a timeout.
// Nexus takes an int32.
func vmMaxDuration(timeout int) int {
	if timeout <= 0 {
		return timeout // unlimited; a negative one is refused at the start
	}
	return min(timeout, math.MaxInt32-workerWrapUpSec) + workerWrapUpSec
}

// checkMaxDuration refuses a max_duration_sec that no worker could start with.
func checkMaxDuration(config json.RawMessage) error {
	var fields struct {
		Value json.RawMessage `json:"max_duration_sec"`
	}
	if json.Unmarshal(config, &fields) != nil || len(fields.Value) == 0 {
		return nil // a config that is no object has other checks
	}
	var seconds *int
	if err := json.Unmarshal(fields.Value, &seconds); err != nil || seconds != nil && *seconds < 0 {
		return fmt.Errorf("%w: runtime config: max_duration_sec must be a whole number of seconds, or 0 for unlimited", domain.ErrValidation)
	}
	return nil
}

// workerOpTimeout bounds one asynchronous spawn/teardown (image pulls and
// btrfs clones can be slow, but must not hang forever).
const workerOpTimeout = 10 * time.Minute

// teardownRetryDelays are the waits after each failed teardown attempt. When
// they run out the teardown is wedged and needs an operator.
var teardownRetryDelays = []time.Duration{
	5 * time.Second, 30 * time.Second, 2 * time.Minute, 10 * time.Minute,
	30 * time.Minute, time.Hour, 2 * time.Hour,
}

// DefaultTeardownReconcileInterval is how often due teardowns are looked for.
const DefaultTeardownReconcileInterval = 15 * time.Second

// firstWorkerPruneDelay is how long after the start old worker logs and traces
// are first deleted.
const firstWorkerPruneDelay = 4 * time.Minute

// workerLoopGrace is how long one pass of the worker reconciler may take.
const workerLoopGrace = 10 * time.Minute

// WorkerDefaults are daemon-level worker settings that per-instance config
// may override.
type WorkerDefaults struct {
	Image  string
	Shares []string
	Env    map[string]string
	// NetworkID is the network (ID or name) workers join.
	NetworkID string
	// ResourceProjects is the deprecated --worker-resource-projects, which
	// ImportWorkerResources reads once (nil: not set).
	ResourceProjects domain.WorkerResourceProjects
	// AgentProviders is nil except in local mode.
	AgentProviders *AgentProviderConfig
	// Routing enables quota-aware routing of worker starts (nil: off).
	Routing *RoutingDefaults
	// RoutingShares, when non-nil, replaces Shares for routed workers of
	// instances without their own runtime.routing_shares
	// (--nexus-routing-shares); empty means no base shares.
	RoutingShares []string
	// CredentialSourceShares maps a candidate's credential_ref to the host
	// share holding it (--nexus-credential-source-shares), unless the implicit
	// team rule grants Hive's share; an instance's
	// runtime.credential_source_shares entry for the same ref wins.
	CredentialSourceShares map[string]string
	// AuthParentShare holds one folder per account (--nexus-auth-parent-share).
	// An auth_share candidate without an entry in either map gets only its
	// folder <AuthParentShare>/<credential_ref>. Empty: off.
	AuthParentShare string
	domain.WorkerSizing
}

// runtimeInstanceConfig is the per-instance "runtime" integration config.
type runtimeInstanceConfig struct {
	// MasterDrive is the warm repo state drive to clone (default <repo>-state).
	MasterDrive string `json:"master_drive"`
	// SecretsDrive is the repo secrets drive to clone (default <repo>-secrets).
	SecretsDrive string `json:"secrets_drive"`
	// AllowLiveMaster permits a crash-consistent clone of a master drive
	// that a running VM holds read-write (default true).
	AllowLiveMaster *bool `json:"allow_live_master"`
	// NodeURL pins placement to one configured Nexus endpoint, and NodeURLs
	// limits it to several. Only one of them may be set; without either, workers
	// start on any of --nexus-urls. They say nothing about workers that run
	// already: see workerNode.
	NodeURL  string   `json:"node_url"`
	NodeURLs []string `json:"node_urls,omitempty"`
	// Image overrides the daemon --nexus-vm-image.
	Image string `json:"image"`
	// Repo names the repository for drive defaults (default: item
	// combine_repo field, then the instance combine config repo).
	Repo string `json:"repo"`
	// AgentProvider is the name or ID of the agent provider workers use in local
	// mode, and AgentModel replaces its model. A work item's fields of the same
	// name win.
	AgentProvider string `json:"agent_provider,omitempty"`
	AgentModel    string `json:"agent_model,omitempty"`
	// Env is merged over the daemon defaults.
	Env map[string]string `json:"env"`
	// Shares, when non-nil, replaces the daemon default host shares.
	Shares []string `json:"shares"`
	// WorkerSteps lists step keys during which the worker stays up.
	WorkerSteps []string `json:"worker_steps"`
	// AutoStart starts items by itself: true every ready one (auto_start.go),
	// "unblocked" those whose last blocker is done (auto_start_unblocked.go).
	// MaxParallel is how many items may be in worker steps at once (default 1);
	// it only applies to true.
	AutoStart   autoStartMode `json:"auto_start,omitempty"`
	MaxParallel *int          `json:"max_parallel,omitempty"`
	// UnblockedSweepLimit is how many items the sweep at daemon start may start
	// with auto_start "unblocked" (default 10; auto_start_sweep.go).
	UnblockedSweepLimit *int `json:"unblocked_sweep_limit,omitempty"`
	// workerSlots orders and limits the instance's workers against those of
	// other instances (see worker_slots.go).
	workerSlots
	// NetworkID overrides the daemon --nexus-network.
	NetworkID string `json:"network_id,omitempty"`
	// NotifyChannel is the chat channel for worker failure notices.
	NotifyChannel string `json:"notify_channel,omitempty"`
	// NotifyMentions lists the chat handles pinged by worker and GitHub
	// notices. The item field notify_mentions overrides it.
	NotifyMentions handleList `json:"notify_mentions,omitempty"`
	// Kernel names the kernel the instance's worker image boots. The worker
	// trace policy's allowlist pairs an image digest with it; Flow cannot see
	// the kernel itself, so this is the operator's statement.
	Kernel string `json:"kernel,omitempty"`
	// LaunchPolicy names the launch policy of the instance's worker VMs, as in
	// the reports of Adjutant's isolation canary. Like Kernel it is the
	// operator's statement, and only the worker trace policy uses it.
	LaunchPolicy string `json:"launch_policy,omitempty"`
	// WorkerIdentity lists the names workers authenticate to Flow with. These
	// callers may never override the require_commits check.
	WorkerIdentity handleList `json:"worker_identity,omitempty"`
	// Routing set to false turns quota-aware routing off for the instance.
	Routing *bool `json:"routing,omitempty"`
	// RoutingAgent is the Hive agent whose routing candidates workers use
	// (default: the single worker_identity, else <repo>-dev).
	RoutingAgent string `json:"routing_agent,omitempty"`
	// ToolSet names the tool set (Hive's image variant, such as "dev") of the
	// image that routed workers run on (default: that of the usual image).
	ToolSet string `json:"tool_set,omitempty"`
	// CredentialSourceShares maps a candidate's credential_ref to the host
	// share holding it, unless the implicit team rule grants Hive's share; ""
	// means no share in any case. Without an entry an auth_share candidate's share is its
	// folder of the daemon's AuthParentShare, else its credential_ref, and a secret
	// candidate gets no share.
	CredentialSourceShares map[string]string `json:"credential_source_shares,omitempty"`
	// RoutingShares, when non-nil, replaces Shares for routed workers. Either
	// way the credential shares of candidates that were not chosen are left
	// out.
	RoutingShares []string `json:"routing_shares,omitempty"`
	// RemoteDevices asks Nexus for remote devices (such as an ADB phone) for
	// the worker VM and the item's Nexus jobs; a work item's remote_devices
	// field wins. An owner of "requester" is the item's requester.
	RemoteDevices []domain.RemoteDeviceSelector `json:"remote_devices,omitempty"`
	// JobProfiles lists the Nexus build profiles the instance's workers may run
	// jobs with; the first is the default. It is parsed in worker_jobs.go, so
	// that a mistake in it doesn't turn workers off.
	JobProfiles json.RawMessage `json:"job_profiles,omitempty"`
	// MemoryReview sets up the memory_review rule action (memory_review.go). It
	// is parsed there, so that a mistake in it doesn't turn workers off.
	MemoryReview json.RawMessage `json:"memory_review,omitempty"`
	// ReviewFlags lists the path patterns that a hand-in is flagged for
	// (review_flags.go). It is parsed there, so that a mistake in it doesn't
	// turn workers off.
	ReviewFlags json.RawMessage `json:"review_flags,omitempty"`
	// ToolVM sets up the VM in which the agent's tools run (tool_vm.go). It is
	// parsed there, so that a mistake in it doesn't turn workers off.
	ToolVM json.RawMessage `json:"tool_vm,omitempty"`
	// KeepResourcesInScope false lets the workers use any share and drive, not
	// only those that the instance or its project owns (default true;
	// worker_resources.go).
	KeepResourcesInScope *bool `json:"keep_resources_in_scope,omitempty"`
	// WorkerRoot lets an image that starts as root run (worker_root.go).
	domain.WorkerRoot
	// WorkerSizing overrides the daemon's --nexus-vm-* limits per setting.
	domain.WorkerSizing
	// MaxDurationSec is how long a run of the instance's workers may take. Without it
	// the runtime setting worker_timeout_seconds counts, and 0 is unlimited. It hides
	// the field of WorkerSizing, where the two are the same.
	MaxDurationSec *int `json:"max_duration_sec,omitempty"`
}

type workerState struct {
	launcher domain.WorkerLauncher
	defaults WorkerDefaults
	// sync runs operations inline (tests); production runs them async so
	// a transition never waits on VM boot.
	sync bool
	// retryDelays are the waits after failed teardown attempts.
	retryDelays []time.Duration
	wg          sync.WaitGroup
	mu          sync.Mutex
	tail        map[string]chan struct{} // work item ID -> done signal of its latest queued op
	// starting maps a work item ID to the token of the start record that an
	// operation of this process runs, guarded by mu. A start record that is
	// not in it was left behind by an earlier Flow process.
	starting map[string]string
	// startNoticeAfter is how long a start may take before Flow posts a notice.
	startNoticeAfter time.Duration
	// tracesPruned is when expired worker traces were last looked for.
	tracesPruned time.Time

	// Spawn queue passes, guarded by mu: draining while one runs, wake and
	// wakePending for the next one.
	draining    bool
	wakePending bool
	wake        spawnWake

	// implicitShareMu makes concurrent starts record an implicit share once.
	implicitShareMu sync.Mutex
	// limitsResources: the launcher uses shares and drives, which are checked
	// (worker_resources.go).
	limitsResources bool
	// importPending: the owners of shares and drives could not be imported yet,
	// so nobody knows what a start may use.
	importPending atomic.Bool

	// inspector, watcher, heartbeater, releaser, stopper, cleaner and tester are the launcher's
	// optional extensions (nil when it does not implement them).
	inspector   domain.WorkerInspector
	watcher     domain.WorkerEventWatcher
	heartbeater domain.WorkerHeartbeater
	releaser    domain.WorkerReleaser
	stopper     domain.WorkerStopper
	cleaner     domain.WorkerCleanupReporter
	tester      domain.ProviderTester
	toolVMs     domain.ToolVMLauncher

	testLimits providerTestLimits
	testing    map[string]bool // provider IDs with a running test, guarded by mu
	testSweep  sync.Mutex      // held while a sweep of provider tests runs

	// watches holds the running workers' in-memory state by work item ID,
	// guarded by mu.
	watches map[string]*workerWatch
	// livenessInterval is the period of the liveness sweep (0 disables it);
	// spawnGrace is how long after a spawn the sweep leaves a worker alone,
	// unless it evidently exited.
	livenessInterval time.Duration
	spawnGrace       time.Duration
	now              func() time.Time

	lastLogTimeout time.Duration
	lastLogSettle  time.Duration
	// stopTimeout bounds a stop with the given grace.
	stopTimeout    func(grace time.Duration) time.Duration
	saveGrace      time.Duration // grace of an operator's stop or restart
	lastLogsPruned time.Time     // only used by the reconciler
}

// WithWorkers enables ephemeral worker VMs for instances that carry a
// "runtime" integration config. launcher may be nil (feature off).
func (s *Service) WithWorkers(launcher domain.WorkerLauncher, defaults WorkerDefaults) *Service {
	if launcher == nil {
		s.workers = nil
		return s
	}
	w := &workerState{launcher: launcher, defaults: defaults, tail: map[string]chan struct{}{},
		starting:         map[string]string{},
		startNoticeAfter: DefaultWorkerStartNoticeAfter,
		watches:          map[string]*workerWatch{},
		testing:          map[string]bool{},
		testLimits:       defaultProviderTestLimits,
		retryDelays:      teardownRetryDelays,
		livenessInterval: DefaultWorkerLivenessInterval,
		spawnGrace:       DefaultWorkerSpawnGrace,
		now:              time.Now,
		lastLogTimeout:   lastLogTimeout,
		lastLogSettle:    lastLogSettle,
		stopTimeout:      workerStopTimeout,
		saveGrace:        domain.DefaultWorkerSaveGrace,
	}
	w.inspector, _ = launcher.(domain.WorkerInspector)
	w.watcher, _ = launcher.(domain.WorkerEventWatcher)
	w.heartbeater, _ = launcher.(domain.WorkerHeartbeater)
	w.releaser, _ = launcher.(domain.WorkerReleaser)
	w.stopper, _ = launcher.(domain.WorkerStopper)
	w.cleaner, _ = launcher.(domain.WorkerCleanupReporter)
	w.tester, _ = launcher.(domain.ProviderTester)
	w.toolVMs, _ = launcher.(domain.ToolVMLauncher)
	_, w.limitsResources = launcher.(domain.WorkerDriveResolver)
	s.workers = w
	return s
}

// WaitWorkers blocks until in-flight asynchronous worker operations finish.
func (s *Service) WaitWorkers() {
	if s.workers != nil {
		s.workers.wg.Wait()
	}
}

func runtimeConfig(inst *domain.WorkflowInstance) (runtimeInstanceConfig, bool) {
	if inst == nil {
		return runtimeInstanceConfig{}, false
	}
	for _, ic := range inst.IntegrationConfigs {
		if !strings.EqualFold(ic.AdapterType, RuntimeAdapterType) {
			continue
		}
		var cfg runtimeInstanceConfig
		if len(ic.Config) > 0 {
			if err := json.Unmarshal(ic.Config, &cfg); err != nil {
				log.Warn("invalid runtime integration config; workers disabled for instance", "instance", inst.ID, "err", err)
				return runtimeInstanceConfig{}, false
			}
		}
		return cfg, true
	}
	return runtimeInstanceConfig{}, false
}

// reconcileWorker spawns a worker when a committed transition enters the
// worker steps and tears it down when it leaves them. It never fails the
// transition: outcomes are recorded as audit events.
func (s *Service) reconcileWorker(tmpl *domain.WorkflowTemplate, inst *domain.WorkflowInstance, item *domain.WorkItem, transitionID string) {
	_, ok := runtimeConfig(inst)
	if !ok || tmpl == nil || item == nil {
		return
	}
	if s.cannotStartWorkers() {
		log.Warn("instance has runtime config but no worker launcher is configured (set nexus_urls in the runtime settings, or --worker-runtime=local)", "instance", inst.ID)
		return
	}
	var tr *domain.Transition
	for i := range tmpl.Transitions {
		if tmpl.Transitions[i].ID == transitionID {
			tr = &tmpl.Transitions[i]
			break
		}
	}
	if tr == nil {
		return
	}
	s.reconcileWorkerMove(tmpl, inst, item, tr.FromStepID, tr.ToStepID, transitionID)
}

// reconcileWorkerMove starts or stops item's worker for a move from one step
// to another. The steps may differ from the transition's own: an item whose
// pull request is merged during rework closes by the merge transition from
// the step it is at.
func (s *Service) reconcileWorkerMove(tmpl *domain.WorkflowTemplate, inst *domain.WorkflowInstance, item *domain.WorkItem, fromStepID, toStepID, transitionID string) {
	cfg, ok := runtimeConfig(inst)
	if !ok || tmpl == nil || item == nil || s.cannotStartWorkers() {
		return
	}
	keys := make(map[string]string, len(tmpl.Steps))
	for _, st := range tmpl.Steps {
		keys[st.ID] = st.Key
	}
	steps := cfg.WorkerSteps
	if len(steps) == 0 {
		steps = DefaultWorkerSteps
	}
	wasIn := slices.Contains(steps, keys[fromStepID])
	nowIn := slices.Contains(steps, keys[toStepID])

	switch {
	case nowIn && !wasIn:
		s.queueSpawn(inst, s.workerSpec(cfg, inst, item, nil), transitionID)
	case wasIn && !nowIn:
		s.queueTeardown(inst, item, s.workerNode(context.Background(), item, cfg, nil), runEndOfMove(tmpl, fromStepID, toStepID, transitionID))
	}
}

// queueTeardown persists the teardown before running it, so that it survives
// a restart.
func (s *Service) queueTeardown(inst *domain.WorkflowInstance, item *domain.WorkItem, node string, end domain.WorkerRunEnd) {
	s.runTeardown(inst, s.supersedeStart(context.Background(), &domain.WorkerTeardown{WorkItemID: item.ID, InstanceID: item.InstanceID, NodeURL: node}), end)
}

// queueOperatorStop is queueTeardown for an operator's stop or restart, which
// gives the worker time to save its unpushed work. reason is recorded with the
// worker's run. It returns the stop's ID.
func (s *Service) queueOperatorStop(inst *domain.WorkflowInstance, item *domain.WorkItem, node, actor, reason string) string {
	rec := s.supersedeStart(context.Background(), &domain.WorkerTeardown{WorkItemID: item.ID, InstanceID: item.InstanceID, NodeURL: node, SaveWork: true})
	id := rec.Token
	s.runTeardown(inst, rec, domain.WorkerRunEnd{Outcome: domain.WorkerRunStopped, EndedBy: actor, Reason: reason})
	return id
}

func (s *Service) runTeardown(inst *domain.WorkflowInstance, rec *domain.WorkerTeardown, end domain.WorkerRunEnd) {
	s.endStartedRun(context.Background(), rec.WorkItemID, end)
	s.runWorkerOp(rec.WorkItemID, func(ctx context.Context) {
		s.endRunOfMove(ctx, rec.WorkItemID, end) // of a worker whose start was still running above
		_ = s.attemptTeardown(ctx, inst, rec, end.TransitionID)
	})
}

// putTeardown persists a teardown request whose first attempt the caller
// makes itself.
func (s *Service) putTeardown(ctx context.Context, item *domain.WorkItem, node string, keepWorkspace bool) *domain.WorkerTeardown {
	return s.storeTeardown(ctx, &domain.WorkerTeardown{WorkItemID: item.ID, InstanceID: item.InstanceID, NodeURL: node, KeepWorkspace: keepWorkspace})
}

func (s *Service) storeTeardown(ctx context.Context, rec *domain.WorkerTeardown) *domain.WorkerTeardown {
	_ = s.storeTeardownWith(ctx, rec, s.store.PutWorkerTeardown)
	return rec
}

// supersedeStart is storeTeardown that also drops the item's stored start. Both
// happen at once, so that neither a start that is being resumed now nor a Flow
// restart can take the start for one requested after the teardown.
func (s *Service) supersedeStart(ctx context.Context, rec *domain.WorkerTeardown) *domain.WorkerTeardown {
	if err := s.storeTeardownWith(ctx, rec, s.store.PutWorkerTeardownDropStart); err != nil {
		s.dropQueuedSpawn(ctx, rec.WorkItemID)
	}
	return rec
}

func (s *Service) storeTeardownWith(ctx context.Context, rec *domain.WorkerTeardown, put func(context.Context, *domain.WorkerTeardown) error) error {
	rec.Token = rand.Text()
	// Not due yet, so the reconciler leaves the first attempt to us.
	rec.NextRetryAt = time.Now().UTC().Add(teardownRetryDelays[0])
	err := put(ctx, rec)
	_ = s.endLeases(ctx, rec.WorkItemID)
	if err != nil {
		log.Error("worker teardown not persisted; it will not be retried after a restart", "work_item", rec.WorkItemID, "err", err)
	}
	return err
}

// queueSpawn spawns a worker. If a teardown is still outstanding for the item,
// the old worker is removed first, and nothing is spawned while that fails: a
// running worker that is marked for teardown must never be reused. If it fails
// because the runtime cannot be reached, the start waits for the runtime in the
// queue; any other failure ends it. While other
// items wait for a VM slot the new one joins the queue, and so it does while it
// has no agent provider to use. A start of an instance with a slot_share always
// goes through the queue, whose passes count the slots one start at a time.
// Nothing starts for an item that is assigned to a person (person.go) or depends on
// one that is not approved (required_approval.go), and a start
// during a hold or a pause in Hive waits for its end.
//
// The start is stored before it runs and the record is removed once its
// outcome is stored, so a start that Flow stops in the middle of is run again
// by the reconciler after a restart (see attemptQueuedSpawn).
func (s *Service) queueSpawn(inst *domain.WorkflowInstance, spec domain.WorkerSpec, transitionID string) {
	// Read now: a teardown requested after this spawn is not a reason to block it.
	stale, staleErr := s.store.GetWorkerTeardown(context.Background(), spec.WorkItemID)
	peer, peerErr := s.peerBinding(context.Background(), spec.WorkItemID)
	if peer != nil {
		return // see withoutWorker
	}
	spec.RunID = newWorkerRunID()
	token := s.putStart(spec)
	s.runWorkerOp(spec.WorkItemID, func(ctx context.Context) {
		defer s.forgetStart(ctx, spec.WorkItemID, token)
		if peerErr != nil {
			s.spawnFailed(ctx, inst, spec, transitionID, peerErr)
			return
		}
		err := staleErr
		if errors.Is(err, domain.ErrNotFound) {
			err = nil
		} else if err == nil {
			err = s.clearStaleWorker(ctx, inst, stale, transitionID)
		}
		var down error
		if err != nil {
			err = staleWorkerError(err)
			if !errors.Is(err, domain.ErrRuntimeUnavailable) {
				s.spawnFailed(ctx, inst, spec, transitionID, err)
				return
			}
			down = err
		}
		if item, err := s.store.GetWorkItem(ctx, spec.WorkItemID); err != nil {
			log.Warn("worker start: assignee not checked", "work_item", spec.WorkItemID, "err", err)
		} else if person, ok := s.waitsForPerson(ctx, item); ok {
			s.skipForPerson(ctx, inst, item, person)
			return
		}
		if s.startNeedsApproval(ctx, inst, spec.WorkItemID) {
			return
		}
		if held, ok := s.startHeld(ctx, spec.WorkItemID); ok {
			s.holdSpawn(ctx, inst, spec, transitionID, held)
			return
		}
		if down != nil {
			if qerr := s.enqueueSpawn(ctx, inst, spec, transitionID, &runtimeDownError{down}); qerr != nil {
				s.spawnFailed(ctx, inst, spec, transitionID, fmt.Errorf("%w (and the start could not be queued: %v)", down, qerr))
			}
			return
		}
		if spec, err = s.currentSpec(ctx, spec); err != nil {
			s.spawnNotPossible(ctx, inst, spec, transitionID, err)
			return
		}
		if cfg, _ := runtimeConfig(inst); cfg.Share > 0 || s.mustWaitForSlot(ctx, spec) {
			err := s.enqueueSpawn(ctx, inst, spec, transitionID, nil)
			if err == nil {
				s.retryQueuedSpawns(wakeNodes(s.startNodes(ctx, spec)))
				return
			}
			log.Warn("worker start not queued; trying it now", "work_item", spec.WorkItemID, "err", err)
		}
		if spec, err = s.routeSpec(ctx, spec); err != nil {
			s.routingNotPossible(ctx, inst, spec, transitionID, err)
			return
		}
		if spec, err = s.withRemoteDevices(ctx, spec); err != nil {
			s.spawnFailed(ctx, inst, spec, transitionID, err)
			return
		}
		s.spawnWorker(ctx, inst, spec, transitionID)
	})
}

// putStart stores a start that is about to run and returns its token. A failure
// is logged: the start still runs, but is lost if Flow stops before it ends.
func (s *Service) putStart(spec domain.WorkerSpec) string {
	w := s.workers
	now := w.now().UTC()
	q := &domain.QueuedSpawn{
		WorkItemID: spec.WorkItemID, InstanceID: spec.InstanceID, WaitingFor: domain.SpawnWaitStart,
		Token: rand.Text(), RunID: spec.RunID, QueuedAt: now, NextRetryAt: now, KeepWorkspace: spec.KeepWorkspace,
		ExcludedCandidates: spec.ExcludedCandidates, ReadmittedCandidates: spec.ReadmittedCandidates, SignInShares: spec.SignInShares,
	}
	q.Nodes = s.startNodes(context.Background(), spec)
	// Owned before it is stored, so a queue pass never takes it for a leftover.
	w.mu.Lock()
	w.starting[q.WorkItemID] = q.Token
	w.mu.Unlock()
	if err := s.store.PutQueuedSpawn(context.Background(), q); err != nil {
		log.Error("worker start not persisted; it is lost if Flow stops before it ends", "work_item", q.WorkItemID, "err", err)
	}
	return q.Token
}

// forgetStart removes the record of a start whose outcome is stored. A start
// that now waits in the queue has a record with a new token, which stays.
func (s *Service) forgetStart(ctx context.Context, itemID, token string) {
	if err := s.store.DeleteQueuedSpawnToken(context.WithoutCancel(ctx), itemID, token); err != nil {
		log.Warn("worker start record not removed; the start is checked again after a restart", "work_item", itemID, "err", err)
	}
	w := s.workers
	w.mu.Lock()
	if w.starting[itemID] == token {
		delete(w.starting, itemID)
	}
	w.mu.Unlock()
}

// ownsStart reports whether an operation of this process runs the start q.
func (w *workerState) ownsStart(q *domain.QueuedSpawn) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.starting[q.WorkItemID] == q.Token
}

// staleWorkerError says that a start failed because the item's previous worker
// could not be removed.
func staleWorkerError(err error) error {
	return fmt.Errorf("previous worker is still awaiting teardown: %w", err)
}

// clearStaleWorker runs the teardown that was outstanding when a spawn was
// requested, unless it has finished since.
func (s *Service) clearStaleWorker(ctx context.Context, inst *domain.WorkflowInstance, stale *domain.WorkerTeardown, transitionID string) error {
	rec, err := s.store.GetWorkerTeardown(ctx, stale.WorkItemID)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if rec.Token != stale.Token {
		return nil // a newer request, with its own teardown queued behind us
	}
	return s.attemptTeardown(ctx, inst, rec, transitionID)
}

// attemptTeardown makes one attempt and records its outcome. The first attempt
// stops the worker and saves its log. transitionID is empty for attempts made by the
// reconciler. A start that waits in the queue at the first attempt is older than
// the teardown, so it is dropped, unless it is the reason to keep the workspace.
// One that waits at a later attempt was requested after the teardown, and waits
// for it. A start in progress is not dropped either: supersedeStart drops it
// together with storing the teardown, so any that is left was requested after
// the teardown and clears it first.
func (s *Service) attemptTeardown(ctx context.Context, inst *domain.WorkflowInstance, rec *domain.WorkerTeardown, transitionID string) error {
	return s.tryTeardown(ctx, inst, rec, transitionID, true)
}

// attemptTeardownForStart is attemptTeardown for a queued start that waits for
// the teardown. While the runtime cannot be reached, its frequent retries leave
// the teardown's own schedule alone, or they would soon wedge it.
func (s *Service) attemptTeardownForStart(ctx context.Context, inst *domain.WorkflowInstance, rec *domain.WorkerTeardown) error {
	return s.tryTeardown(ctx, inst, rec, "", rec.Attempts == 0)
}

// tryTeardown is attemptTeardown. Unless countOutage is set, an attempt that
// cannot reach the runtime is not recorded.
func (s *Service) tryTeardown(ctx context.Context, inst *domain.WorkflowInstance, rec *domain.WorkerTeardown, transitionID string, countOutage bool) error {
	// The stored teardown makes the lease inactive already, unless storing it
	// failed.
	_ = s.endLeases(ctx, rec.WorkItemID)
	rec.NodeURL = s.teardownNode(ctx, rec)
	remove := s.workers.launcher.TeardownWorker
	if !rec.KeepWorkspace {
		if rec.Attempts == 0 {
			s.dropWaitingSpawn(ctx, rec.WorkItemID)
		}
	} else if s.workers.releaser != nil {
		remove = s.workers.releaser.ReleaseWorker
	}
	if rec.Attempts == 0 {
		s.stopAndSaveLog(ctx, inst, rec)
	}
	// The worker had its grace to send the rest. Its capability ends here, even
	// if the removal fails and is tried again later.
	s.closeTraces(ctx, rec.WorkItemID)
	s.workers.dropWatch(rec.WorkItemID)
	// After the stop, in which the worker may still fetch its work from the tool VM.
	toolErr := s.removeToolVM(ctx, inst, rec.InstanceID, rec.WorkItemID, rec.NodeURL)
	var clone *domain.SecretsClone
	var err error
	if c := s.workers.cleaner; c != nil {
		clone, err = c.RemoveWorker(ctx, rec.WorkItemID, rec.NodeURL, rec.KeepWorkspace)
	} else {
		err = remove(ctx, rec.WorkItemID, rec.NodeURL)
	}
	if toolErr != nil {
		err = errors.Join(err, toolErr)
	}
	if errors.Is(err, domain.ErrNexusBlocked) {
		// Not a failure: it goes on when the node is approved again.
		log.Warn("worker teardown is blocked", "work_item", rec.WorkItemID, "err", domain.ErrNexusBlocked)
		return err
	}
	if !countOutage && errors.Is(err, domain.ErrRuntimeUnavailable) {
		log.Debug("worker teardown for a queued start failed", "work_item", rec.WorkItemID, "err", err)
		return err
	}
	rec.Attempts++
	payload := map[string]any{"work_item_id": rec.WorkItemID, "attempts": rec.Attempts}
	if clone != nil {
		addSecretsClone(payload, *clone)
	}
	if rec.KeepWorkspace && s.workers.releaser != nil {
		payload["workspace_kept"] = true
	}
	if transitionID != "" {
		payload["transition_id"] = transitionID
	}
	audit := func(t domain.AuditEventType) {
		s.recordAudit(ctx, inst, domain.AuditEvent{Type: t, WorkflowID: rec.InstanceID, Payload: mustMarshalJSON(payload)})
	}
	// The outcome must be stored even if the attempt used up ctx.
	storeCtx := context.WithoutCancel(ctx)

	if err == nil {
		s.endLostRun(storeCtx, rec.WorkItemID)        // normally ended already
		derr := s.endLeases(storeCtx, rec.WorkItemID) // without the record, only this keeps the lease inactive
		if derr == nil {
			derr = s.store.DeleteWorkerTeardown(storeCtx, rec.WorkItemID, rec.Token)
		}
		if derr != nil {
			log.Warn("worker teardown record not removed", "work_item", rec.WorkItemID, "err", derr)
		}
		log.Info("worker torn down", "work_item", rec.WorkItemID)
		audit(domain.AuditEventWorkerTornDown)
		// Nexus released the VM's remote devices when it stopped.
		s.recordRemoteDeviceRelease(storeCtx, inst, rec.WorkItemID, rec.InstanceID, "")
		s.retryQueuedSpawns(wakeNodes([]string{rec.NodeURL}))
		return nil
	}

	delays := s.workers.retryDelays
	rec.LastError = err.Error()
	// A validation error (e.g. an unconfigured node_url) cannot succeed later.
	rec.Wedged = errors.Is(err, domain.ErrValidation) || rec.Attempts > len(delays)
	if !rec.Wedged {
		rec.NextRetryAt = time.Now().UTC().Add(delays[rec.Attempts-1])
		payload["next_retry_at"] = rec.NextRetryAt
	}
	if uerr := s.store.UpdateWorkerTeardown(storeCtx, rec); uerr != nil {
		log.Warn("worker teardown record not updated", "work_item", rec.WorkItemID, "err", uerr)
	}
	log.Warn("worker teardown failed", "work_item", rec.WorkItemID, "attempt", rec.Attempts, "err", err)
	payload["error"] = err.Error()
	audit(domain.AuditEventWorkerTeardownFailed)
	if rec.Wedged {
		log.Error("worker teardown wedged; remove its VM and drives by hand", "work_item", rec.WorkItemID, "err", err)
		audit(domain.AuditEventWorkerTeardownWedged)
	}
	return err
}

// RunWorkerReconciler resumes outstanding teardowns and queued worker starts
// until ctx ends. The first pass ignores retry times, so a restart picks
// everything up at once. It also runs the periodic worker liveness sweep and,
// when the launcher supports it, checks a worker as soon as the runtime reports
// it exited or reaped. What provider tests left behind and old worker logs are
// removed here, too.
func (s *Service) RunWorkerReconciler(ctx context.Context, interval time.Duration) {
	if s.workers == nil {
		return
	}
	if interval <= 0 {
		interval = DefaultTeardownReconcileInterval
	}
	// Both share this goroutine, and one sweep asks the runtime about every
	// worker, which takes long while the runtime does not answer.
	s.loops.Add(liveness.WorkerReconciler, interval, workerLoopGrace)
	s.loops.Add(liveness.WorkerLiveness, s.workers.livenessInterval, workerLoopGrace)
	s.sweepProviderTests(ctx)
	// The first deletions wait: many loops write while the daemon starts.
	now := s.workers.now()
	s.workers.lastLogsPruned = now.Add(firstWorkerPruneDelay - lastLogPruneInterval)
	s.workers.tracesPruned = now.Add(firstWorkerPruneDelay - tracePruneInterval)
	s.ReconcileWorkerTeardowns(ctx, true)
	s.retryQueuedSpawns(spawnWake{all: true})
	t := time.NewTicker(interval)
	defer t.Stop()

	var sweep <-chan time.Time
	if li := s.workers.livenessInterval; li > 0 {
		lt := time.NewTicker(li)
		defer lt.Stop()
		sweep = lt.C
	}
	events := s.watchWorkerEvents(ctx)
	s.loops.Beat(liveness.WorkerReconciler)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.sweepProviderTests(ctx)
			s.pruneLastLogs(ctx)
			s.pruneTraces(ctx)
			s.ReconcileWorkerTeardowns(ctx, false)
			s.retryQueuedSpawns(spawnWake{})
			s.loops.Beat(liveness.WorkerReconciler)
		case <-sweep:
			s.SweepWorkerLiveness(ctx)
			s.loops.Beat(liveness.WorkerLiveness)
		case ev, ok := <-events:
			if !ok {
				events = nil
				continue
			}
			s.HandleWorkerEvent(ctx, ev)
		}
	}
}

// ReconcileWorkerTeardowns queues an attempt for every pending teardown that is
// due (or all of them with ignoreSchedule) and has no operation in flight.
func (s *Service) ReconcileWorkerTeardowns(ctx context.Context, ignoreSchedule bool) {
	if s.workers == nil {
		return
	}
	pending, err := s.store.ListPendingWorkerTeardowns(ctx)
	if err != nil {
		log.Warn("list pending worker teardowns", "err", err)
		return
	}
	for _, p := range pending {
		if (!ignoreSchedule && p.NextRetryAt.After(time.Now())) || s.workers.busy(p.WorkItemID) {
			continue
		}
		inst, err := s.store.GetInstance(ctx, p.InstanceID)
		if err != nil {
			log.Warn("worker teardown instance lookup", "instance", p.InstanceID, "err", err)
			inst = nil
		}
		s.runWorkerOp(p.WorkItemID, func(ctx context.Context) {
			rec, err := s.store.GetWorkerTeardown(ctx, p.WorkItemID)
			if err != nil || rec.Token != p.Token || rec.Wedged {
				return // finished or superseded meanwhile
			}
			_ = s.attemptTeardown(ctx, inst, rec, "")
		})
	}
}

// busy reports whether an asynchronous operation is queued for a work item.
func (w *workerState) busy(itemID string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.tail[itemID]
	return ok
}

// workerRepo names the repository a work item's worker serves: the runtime
// config repo, then the item's combine_repo field, then the instance combine
// config repo. Only the last path element is kept.
func workerRepo(cfg runtimeInstanceConfig, inst *domain.WorkflowInstance, item *domain.WorkItem) string {
	repo := strings.TrimSpace(cfg.Repo)
	if repo == "" {
		repo = stringField(item.Fields, "combine_repo")
	}
	if repo == "" {
		repo = strings.TrimSpace(instanceConfig(inst, "combine").Repo)
	}
	repo = path.Base(strings.TrimSuffix(strings.TrimSuffix(repo, "/"), ".git"))
	if repo == "." || repo == "/" {
		repo = ""
	}
	return repo
}

// workerSpec builds the spec of a work item's worker. provider may be nil.
func (s *Service) workerSpec(cfg runtimeInstanceConfig, inst *domain.WorkflowInstance, item *domain.WorkItem, provider *domain.AgentProvider) domain.WorkerSpec {
	repo := workerRepo(cfg, inst, item)
	master, secrets := strings.TrimSpace(cfg.MasterDrive), strings.TrimSpace(cfg.SecretsDrive)
	if master == "" && repo != "" {
		master = repo + "-state"
	}
	if secrets == "" && repo != "" {
		secrets = repo + "-secrets"
	}

	d := s.workerDefaults()
	env := DefaultWorkerEnv()
	maps.Copy(env, d.Env)
	image := d.Image
	var files []domain.WorkerSecret
	if provider != nil {
		var settings map[string]string
		settings, files = providerEnv(provider)
		if !provider.Kind.IsSignIn() {
			image = d.AgentProviders.APIImage // sign-in kinds run adjutant-acp
		}
		// An operator's daemon ADJUTANT_ACP_MODE pin must not fight the
		// local agent provider.
		delete(env, envACPMode)
		maps.Copy(env, settings)
	}
	maps.Copy(env, cfg.Env)
	if provider != nil && provider.Kind.IsSignIn() {
		stripSignInEnv(env, provider)
	}
	env["FLOW_WORK_ITEM_ID"] = item.ID
	env["FLOW_INSTANCE_ID"] = item.InstanceID
	env[EnvHoldTarget] = domain.WorkerHoldTarget(item.ID)
	timeout := s.workerTimeout(cfg)
	if _, pinned := cfg.Env[EnvWorkerTimeout]; !pinned {
		env[EnvWorkerTimeout] = workerTimeoutEnv(timeout)
	}
	sizing := d.WorkerSizing.Override(cfg.WorkerSizing)
	sizing.MaxDurationSec = vmMaxDuration(timeout)

	shares := d.Shares
	if cfg.Shares != nil {
		shares = cfg.Shares
	}
	shares = slices.Clone(shares)
	for i := range shares {
		shares[i] = strings.TrimSpace(shares[i])
	}
	if d.AuthParentShare != "" { // it would give the worker every account
		shares = slices.DeleteFunc(shares, func(sh string) bool { return sh == d.AuthParentShare })
	}
	image = cmp.Or(strings.TrimSpace(cfg.Image), image)
	allowLiveMaster := cfg.AllowLiveMaster == nil || *cfg.AllowLiveMaster
	spec := domain.WorkerSpec{
		WorkItemID:      item.ID,
		InstanceID:      item.InstanceID,
		ProjectID:       inst.ProjectID,
		TeamID:          inst.TeamID,
		MasterDrive:     master,
		SecretsDrive:    secrets,
		AllowLiveMaster: allowLiveMaster,
		NetworkID:       cmp.Or(strings.TrimSpace(cfg.NetworkID), d.NetworkID),
		WorkerRoot:      domain.WorkerRoot{AllowRoot: cfg.AllowRoot, AllowRootReason: strings.TrimSpace(cfg.AllowRootReason)},
		WorkerSizing:    sizing,
		NodeURL:         strings.TrimSpace(cfg.NodeURL),
		NodeURLs:        cfg.NodeURLs,
		Image:           image,
		Env:             env,
		Shares:          shares,
		Secrets:         files,
		HostGateway:     provider != nil,
	}
	if provider != nil {
		spec.AgentProvider, spec.AgentProviderID, spec.AgentProviderGeneration = provider.Name, provider.ID, provider.Generation
		spec.SignIn = signInWorker(provider, true)
	}
	return spec
}

// runWorkerOp runs op for a work item strictly after every op previously
// queued for the same item (FIFO), so a quick spawn→teardown pair can never
// run out of order and strand a VM. Different items run concurrently.
func (s *Service) runWorkerOp(itemID string, op func(ctx context.Context)) {
	w := s.workers
	run := func() {
		ctx, cancel := context.WithTimeout(context.Background(), workerOpTimeout)
		defer cancel()
		op(ctx)
	}
	if w.sync {
		run()
		return
	}
	done := make(chan struct{})
	w.mu.Lock()
	prev := w.tail[itemID]
	w.tail[itemID] = done
	w.mu.Unlock()

	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		if prev != nil {
			<-prev
		}
		run()
		close(done)
		w.mu.Lock()
		if w.tail[itemID] == done {
			delete(w.tail, itemID)
		}
		w.mu.Unlock()
	}()
}

func (s *Service) spawnWorker(ctx context.Context, inst *domain.WorkflowInstance, spec domain.WorkerSpec, transitionID string) {
	h, used, err := s.launchWorker(ctx, spec, "")
	var unusable unusableProviderError
	var budget *budgetWaitError
	switch {
	case errors.As(err, &unusable):
		s.spawnNotPossible(ctx, inst, spec, transitionID, err)
		return
	case errors.As(err, &budget):
		s.routingNotPossible(ctx, inst, spec, transitionID, err)
		return
	}
	if errors.Is(err, domain.ErrCredentialShareRefused) {
		refused := err
		spec.SignInShares = spec.SignInShares.With(spec.CredentialShare, time.Time{})
		q, qerr := s.putQueuedSpawn(ctx, spec, nil)
		if qerr == nil {
			s.noteRefusedAccount(ctx, inst, spec, transitionID, refused)
			_ = s.attemptQueuedSpawn(ctx, q) // the next candidate, if any
			return
		}
		err = fmt.Errorf("%w (and the start could not be queued: %v)", err, qerr)
	}
	if errors.Is(err, domain.ErrWorkerCapacity) || errors.Is(err, domain.ErrRemoteDeviceBusy) {
		qerr := s.enqueueSpawn(ctx, inst, spec, transitionID, err)
		if qerr == nil {
			return
		}
		err = fmt.Errorf("%w (and the start could not be queued: %v)", err, qerr)
	} else if errors.Is(err, domain.ErrRuntimeUnavailable) {
		qerr := s.enqueueSpawn(ctx, inst, spec, transitionID, &runtimeDownError{err})
		if qerr == nil {
			return
		}
		err = fmt.Errorf("%w (and the start could not be queued: %v)", err, qerr)
	}
	if err != nil {
		s.spawnFailed(ctx, inst, spec, transitionID, err)
		return
	}
	s.workerSpawned(ctx, inst, used, transitionID, h, false)
}

// workerSpawned records a successful spawn. adopted marks a worker that was
// already running when Flow, after a restart, ran its start again.
func (s *Service) workerSpawned(ctx context.Context, inst *domain.WorkflowInstance, spec domain.WorkerSpec, transitionID string, h domain.WorkerHandle, adopted bool) {
	log.Info("worker spawned", "work_item", spec.WorkItemID, "vm", h.VMName, "node", h.Node, "adopted", adopted)
	s.recordWorkerAttempt(ctx, spec, h)
	run, open := s.spawnedRun(ctx, spec, h, adopted)
	at := time.Now().UTC()
	if !open { // before the event, which tells that the start is over
		run.SpawnedAt = at
		s.recordRun(ctx, run)
	} else if run.NodeURL == "" { // from before migration 079
		s.recordRunNode(ctx, spec.WorkItemID, run.ID, h.Node)
	}
	payload := map[string]any{
		"worker_run_id": run.ID,
		"work_item_id":  spec.WorkItemID, "transition_id": transitionID,
		"vm_name": h.VMName, "vm_id": h.VMID, "node": h.Node, "image": spec.Image,
	}
	if h.SecretsDrive != "" {
		payload["secrets_source_drive"], payload["secrets_clone_drive"] = spec.SecretsDrive, h.SecretsDrive
		// Left out if unknown, such as the source of an adopted worker.
		if h.SecretsSourceDriveID != "" {
			payload["secrets_source_drive_id"] = h.SecretsSourceDriveID
		}
		if h.SecretsCloneDriveID != "" {
			payload["secrets_clone_drive_id"] = h.SecretsCloneDriveID
		}
	}
	if len(h.RolledBackClones) > 0 {
		payload["rolled_back_secrets_clones"] = h.RolledBackClones
	}
	if adopted {
		payload["adopted"] = true
	}
	if h.AllowRoot {
		payload["allow_root"], payload["allow_root_reason"] = true, h.AllowRootReason
	}
	if spec.AgentProvider != "" {
		payload["agent_provider"] = spec.AgentProvider
		payload["agent_provider_id"], payload["agent_provider_generation"] = spec.AgentProviderID, spec.AgentProviderGeneration
	}
	if spec.TraceAttemptID != "" {
		payload["trace_attempt_id"] = spec.TraceAttemptID
	}
	if len(h.RemoteDevices) > 0 {
		payload["remote_devices"], payload["principal"] = h.RemoteDevices, spec.Principal
	}
	if rules := shareRules(spec); len(rules) > 0 {
		payload["share_rules"] = rules
	}
	maps.Copy(payload, routingAudit(spec))
	s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventWorkerSpawned, WorkflowID: spec.InstanceID, OccurredAt: at, Payload: mustMarshalJSON(payload)})
	s.recordImplicitShare(ctx, inst, spec)
	s.pauseStartedWorker(spec.WorkItemID)
	s.recordRemoteDeviceAttach(ctx, inst, spec.WorkItemID, spec.InstanceID, "", h.VMName, h.RemoteDevices)
}

// addSecretsClone adds a secrets clone and the outcome of its removal to an audit
// payload.
func addSecretsClone(payload map[string]any, c domain.SecretsClone) {
	payload["secrets_clone_drive"], payload["secrets_clone_deleted"] = c.Drive, c.Deleted
	for k, v := range map[string]string{
		"secrets_source_drive_id": c.SourceDriveID, "secrets_clone_drive_id": c.DriveID,
		"node": c.Node, "vm_name": c.VMName, "vm_id": c.VMID,
	} {
		if v != "" {
			payload[k] = v
		}
	}
}

// addRolledBackClones adds the secrets clones of a failed start to its audit
// payload. If there are several, the payload itself describes one that may be
// left, if any.
func addRolledBackClones(payload map[string]any, source string, err error) {
	var failed *domain.WorkerSpawnError
	if !errors.As(err, &failed) || len(failed.Clones) == 0 {
		return
	}
	clones := failed.Clones
	main := clones[len(clones)-1]
	if i := slices.IndexFunc(clones, func(c domain.SecretsClone) bool { return !c.Deleted }); i >= 0 {
		main = clones[i]
	}
	if source != "" {
		payload["secrets_source_drive"] = source
	}
	addSecretsClone(payload, main)
	if len(clones) > 1 {
		payload["rolled_back_secrets_clones"] = clones
	}
}

// spawnNotPossible handles an error from currentSpec: a start without a usable
// agent provider waits for one, and any other start has failed.
func (s *Service) spawnNotPossible(ctx context.Context, inst *domain.WorkflowInstance, spec domain.WorkerSpec, transitionID string, err error) {
	var unusable unusableProviderError
	if errors.As(err, &unusable) {
		qerr := s.enqueueSpawn(ctx, inst, spec, transitionID, err)
		if qerr == nil {
			s.retryQueuedSpawns(spawnWake{}) // the providers may have changed meanwhile
			return
		}
		err = fmt.Errorf("%w (and the start could not be queued: %v)", err, qerr)
	}
	s.spawnFailed(ctx, inst, spec, transitionID, err)
}

// spawnFailed records and announces a spawn failure that needs a person.
func (s *Service) spawnFailed(ctx context.Context, inst *domain.WorkflowInstance, spec domain.WorkerSpec, transitionID string, err error) {
	log.Warn("worker spawn failed", "work_item", spec.WorkItemID, "err", err)
	s.endPendingRun(ctx, spec.WorkItemID, spec.RunID, domain.WorkerRunEnd{Outcome: domain.WorkerRunFailed, Reason: truncate(err.Error(), 400)})
	payload := map[string]any{"work_item_id": spec.WorkItemID, "transition_id": transitionID, "error": err.Error()}
	if spec.RunID != "" {
		payload["worker_run_id"] = spec.RunID
	}
	addRolledBackClones(payload, spec.SecretsDrive, err)
	item, ierr := s.store.GetWorkItem(context.WithoutCancel(ctx), spec.WorkItemID)
	channel := ""
	if ierr == nil {
		cfg, _ := runtimeConfig(inst)
		channel = s.workerNotifyChannel(ctx, inst, cfg, item)
		payload["notify_channel"] = channel
	}
	// These failures are not retried automatically (any more): what may pass by
	// itself waits in the queue, see worker_queue.go. So the notice below is
	// posted once per start.
	s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventWorkerSpawnFailed, WorkflowID: spec.InstanceID, Payload: mustMarshalJSON(payload)})
	if item != nil {
		s.postWorkerNotice(ctx, inst, channel, item, "failed to start: "+truncate(err.Error(), 400), workerLogsHint(item.ID))
	}
}
