// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/log"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/autoswitch"
	botpkg "github.com/Work-Fort/Flow/internal/bot"
	"github.com/Work-Fort/Flow/internal/ceremony"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/liveness"
	"github.com/Work-Fort/Flow/internal/notifications"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/provisioning"
	"github.com/Work-Fort/Flow/internal/publication"
	"github.com/Work-Fort/Flow/internal/pushwake"
	"github.com/Work-Fort/Flow/internal/scheduler"
	"github.com/Work-Fort/Flow/internal/schedules"
	"github.com/Work-Fort/Flow/internal/wakecontroller"
	"github.com/Work-Fort/Flow/internal/webhookout"
	"github.com/Work-Fort/Flow/internal/workflow"
	"github.com/Work-Fort/Flow/internal/workflow/bundle"
	flowweb "github.com/Work-Fort/Flow/web"
)

// Hive is what Flow uses of Hive. All of it is nil without Hive.
type Hive struct {
	Identity   domain.IdentityProvider
	Agents     domain.HiveAgentClient
	Switches   domain.AgentSwitchReader
	Principals domain.PrincipalDirectory
	Teams      domain.TeamDirectory
	Pauses     domain.FleetPauseSource
	Memory     domain.AgentMemorySource
	// Missing is set when Pylon was asked for Hive and named none. There may
	// be one, so Flow must not take it for a setup without Hive.
	Missing bool
}

// Sharkfin is the chat that Flow posts to and gets its events from. It may also
// implement the optional chat ports of the domain (questions, attachments).
type Sharkfin interface {
	domain.ChatProvider
	wakecontroller.EventStream
	wakecontroller.Chat
	// OnPostFailed sets what is called for each post that failed.
	OnPostFailed(func())
	// Probe checks that Sharkfin answers.
	Probe(ctx context.Context) error
	// Register registers Flow as a service bot.
	Register(ctx context.Context) error
	// EnsureWebhook registers callbackURL unless it already is, and tells
	// whether it did.
	EnsureWebhook(ctx context.Context, callbackURL string) (id string, created bool, err error)
}

// ServerConfig holds configuration for the HTTP server(s).
type ServerConfig struct {
	Bind          string
	Port          int
	Version       string
	OIDCValidator flowauth.Validator
	// Evaluators evaluate guards, rule filters and cron expressions; required.
	Evaluators domain.Evaluators
	// OIDCIssuer is the main issuer, whose names the policy uses. Empty without
	// JWT sign-in: Flow then acts for nobody (AuthorizeProvisioningActor).
	OIDCIssuer string
	// ExternalNamespaces are those of the additional issuers OIDCValidator
	// trusts.
	ExternalNamespaces []flowauth.Namespace
	// ExternalIssuers are the same namespaces by the exact issuer.
	ExternalIssuers map[string]flowauth.Namespace
	// ServicePrincipals are names no person may sign in with, besides those of
	// the agents in Hive's directory. Only they can hold for a person.
	ServicePrincipals []string
	MTLSConfig        *flowauth.MTLSConfig
	// reserved is set by NewServers; buildMux gives it Hive's directory.
	reserved *reservedNames
	// Policy is a *policy.Manager in the daemon, which also enables the
	// /v1/policy routes.
	Policy      policy.Provider
	RequireAuth bool
	// RequirePolicy denies everything except to bootstrap admins while no
	// policy is configured, instead of allowing everything.
	RequirePolicy bool
	// FortID names this fort in hardware-key ceremonies and for its peers. Without it
	// no ceremony starts and no peer intake is taken.
	FortID string
	// CeremonyOrigins reads the origins that ceremonies may use; nil turns
	// ceremonies off.
	CeremonyOrigins ceremony.Origins
	// CatalogSources reads the approved catalogs, and WorkflowCatalog the workflows in
	// them; nil refuses to import any.
	CatalogSources  domain.CatalogSources
	WorkflowCatalog domain.WorkflowCatalog
	Hive            Hive
	// Sharkfin is nil without chat.
	Sharkfin Sharkfin
	// Provisioning calls the services that set up projects. Plans show those it
	// doesn't know as unavailable; nil knows none.
	Provisioning provisioning.Caller
	// DefaultNotifyChannel, when set, gets the notices for which no channel is
	// configured, instead of one named after the repository or project.
	DefaultNotifyChannel string
	// ProjectChatChannel, when set, gets the vocabulary bot messages of every
	// project, and Flow creates no Sharkfin channel for new projects (the
	// seeded Sharkfin key may not create channels).
	ProjectChatChannel string
	WebhookBaseURL     string
	Health             *HealthService
	Store              domain.Store
	// AuditArchive is whether Store also writes audit events to a file or bucket.
	// Storage usage doesn't measure those.
	AuditArchive bool
	// Metrics counts events for /metrics; nil counts nothing.
	Metrics domain.MetricsRecorder
	// Loops, when set, tracks the background loops.
	Loops   *liveness.Loops
	Runtime domain.RuntimeDriver
	// Workers launches ephemeral per-work-item worker VMs for instances with
	// a "runtime" integration config; nil disables the feature.
	Workers domain.WorkerLauncher
	// BackgroundCtx, when set, runs the worker teardown reconciler until it ends.
	BackgroundCtx context.Context
	// Background, when set, has the loops of BackgroundCtx, so that the caller can
	// wait for them after it ended that context.
	Background                *sync.WaitGroup
	TeardownReconcileInterval time.Duration
	// NexusDeviceRetryDelay is the first wait before a Nexus job whose
	// remote device is leased is submitted again (0 keeps the default).
	NexusDeviceRetryDelay time.Duration
	// WorkerLivenessInterval is the worker liveness sweep period (<= 0
	// disables it); WorkerSpawnGrace is how long a fresh worker is left alone.
	WorkerLivenessInterval time.Duration
	WorkerSpawnGrace       time.Duration
	// WorkerSaveGrace is how long a worker gets to save its work and end on an
	// operator's stop or restart (0 means domain.DefaultWorkerSaveGrace).
	WorkerSaveGrace time.Duration
	// HoldConfirmWindow is how long a runner has to confirm a hold (0 means
	// workflow.DefaultHoldConfirmWindow).
	HoldConfirmWindow time.Duration
	// HoldStopPoll is the first delay of the VM read that ends the wait for
	// a VM stop after a paused_unconfirmed release when no Nexus stop event
	// arrives (0 means workflow.DefaultHoldStopPoll).
	HoldStopPoll   time.Duration
	WorkerDefaults workflow.WorkerDefaults
	// GitHubEventsInterval is how often opted-in instances read Combine's
	// upstream event feed (<= 0 disables it). Requires BackgroundCtx.
	GitHubEventsInterval time.Duration
	// RuleScheduleInterval is how often the schedule rules of instances
	// are checked; 0 disables them.
	RuleScheduleInterval time.Duration
	// ModelIssueInterval is how often Hive's model issues are read for rules
	// on hive.model_issue (0 turns it off); ModelIssues reads them, nil
	// without Hive.
	ModelIssueInterval time.Duration
	ModelIssues        domain.ModelIssueSource
	// AdvisoryInterval is how often the security advisories of CatalogSources are read
	// and compared with the imported templates (<= 0 turns it off). Requires
	// BackgroundCtx.
	AdvisoryInterval time.Duration
	// StaleSweepInterval is how often the item.stale rules of instances
	// are checked; 0 disables them.
	StaleSweepInterval time.Duration
	// Drains, when set, collects background work (rule runs) that a
	// graceful shutdown waits for.
	Drains                  *Drains
	BotKeysDir              string
	Dispatcher              domain.BotDispatcher
	Chat                    domain.ChatProvider
	Forges                  *domain.ForgeRegistry
	GitHubWebhookSecret     string
	GitHubWebhookSecretFile string
	// Nexus, when set, runs Nexus jobs from "nexus" hooks.
	Nexus domain.NexusJobs
	// NexusRuntime connects the Nexus clients to the runtime settings.
	NexusRuntime *NexusRuntime
	// NexusHiveProjects are the operator's Hive projects of Flow projects that
	// no provisioning run made, by Flow project ID.
	NexusHiveProjects map[string]string
	// HoldWebhooks, when set, sends hold state changes to the configured
	// subscribers as Standard Webhooks. Requires BackgroundCtx.
	HoldWebhooks *webhookout.Sender

	// ScheduleTickInterval is how often due schedules fire (0 is the
	// default, < 0 disables the scheduler loop). Requires BackgroundCtx.
	ScheduleTickInterval time.Duration
	// WakeTTL is how long a wake waits to be acknowledged (0: 24h).
	WakeTTL time.Duration
	// WakeKeepAlive is how often an idle wake stream sends a comment (0: 25s).
	WakeKeepAlive time.Duration
	// ScheduleWebhooks delivers the schedule.fired webhooks of schedules
	// with an http(s) target; nil refuses such targets.
	ScheduleWebhooks schedules.WebhookDeliverer

	// AutoSwitch moves agents with auto switch on to an account with quota
	// and wakes them (#hive#859). The runtime settings have its mode.
	AutoSwitch AutoSwitchConfig

	// WakeCooldown is for the Wake Controller, which needs BackgroundCtx and a
	// waker (AgentWaker or LocalAgentWake), and Sharkfin for mentions. The
	// runtime settings switch it on.
	WakeCooldown time.Duration
	// WakeMaxAge and WakeMaxHold limit how long a refused wake is tried and
	// how long it holds back new workers (0: 2h and 15m).
	WakeMaxAge, WakeMaxHold time.Duration
	AgentWaker              domain.AgentWaker
	// LocalAgentWake makes the Wake Controller start persistent agents with
	// the local runtime (cfg.Workers), creating missing containers from the
	// wake specs that AgentWakeSpecs returns. It is used when AgentWaker is
	// nil. With either waker, AgentWakeSpecs also tells which agents a channel
	// message may start: those with a wake spec and, if it is a
	// domain.AgentVMSource, those with a VM.
	LocalAgentWake bool
	AgentWakeSpecs domain.AgentWakeSpecSource

	// RuntimeSeed returns the runtime settings of the startup flags. They are
	// stored at the first start and never read again; until then an error stops
	// the start. nil: everything is off.
	RuntimeSeed func() (domain.RuntimeSettings, error)
	// WorkerTimeoutSeed is RuntimeSeed for the worker timeout in seconds (0:
	// unlimited), which a database from before that setting imports once. nil:
	// domain.DefaultWorkerTimeoutSeconds.
	WorkerTimeoutSeed func() (uint32, error)

	// Push enables waking mobile devices; nil disables it. Requires
	// BackgroundCtx.
	Push *PushConfig

	// Media stores work item attachments and signs their /media playback
	// URLs; a zero value disables attachments.
	Media workflow.MediaConfig
	// MediaSweepInterval is how often stored files that nothing refers to are deleted
	// (<= 0 turns it off). Requires BackgroundCtx.
	MediaSweepInterval time.Duration
}

// notificationStore is a store that writes the notification stream
// (notifications.Store).
type notificationStore interface {
	domain.Store
	Hub() *notifications.Hub
}

// withNotifications returns store wrapped to write the notification stream
// (store itself when it already does), and its hub. A nil store has none.
func withNotifications(store domain.Store) (domain.Store, *notifications.Hub) {
	if store == nil {
		return nil, nil
	}
	if ns, ok := store.(notificationStore); ok {
		return ns, ns.Hub()
	}
	ns := notifications.WrapStore(store)
	return ns, ns.Hub()
}

type storeKeyLookup struct {
	store domain.Store
}

func (l *storeKeyLookup) LookupKeyByHash(ctx context.Context, keyHash string) (*flowauth.ScopedKeyRecord, error) {
	if l.store == nil {
		return nil, domain.ErrNotFound
	}
	if k, err := l.store.GetAPIKeyByHash(ctx, keyHash); err == nil && k != nil {
		return &flowauth.ScopedKeyRecord{
			Principal: k.Principal,
			Project:   k.Project,
			Groups:    k.Groups,
			ExpiresAt: k.ExpiresAt,
			RevokedAt: k.RevokedAt,
			Agent:     k.Agent,
		}, nil
	} else if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return nil, err
	}

	b, err := l.store.GetBotByKeyHash(ctx, keyHash)
	if err != nil {
		return nil, err
	}
	var projectName string
	if p, pErr := l.store.GetProject(ctx, b.ProjectID); pErr == nil && p != nil {
		projectName = p.Name
	}
	return &flowauth.ScopedKeyRecord{
		Principal: b.ID,
		Project:   projectName,
		Groups:    []string{"bot"},
	}, nil
}

// withWebhookAuthz lets only callers with capability through to next.
func withWebhookAuthz(authz *AuthzService, capability string, next http.Handler) http.Handler {
	if authz == nil {
		return next
	}
	// Checked per request: a policy can become active at runtime.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !authz.AuthorizeHTTP(w, r, capability, policy.ProjectRef{}) {
			return
		}
		next.ServeHTTP(w, r)
	})
}

// spawn runs a loop of BackgroundCtx.
func (cfg *ServerConfig) spawn(loop func()) {
	if cfg.Background != nil {
		cfg.Background.Go(loop)
		return
	}
	go loop()
}

func buildMux(cfg ServerConfig) (*http.ServeMux, *scheduler.Scheduler, *AuthzService, *schedules.Service, *workflow.ItemHints, error) {
	if err := cfg.Evaluators.Check(); err != nil {
		return nil, nil, nil, nil, nil, err
	}
	mux := http.NewServeMux()
	var notifyHub *notifications.Hub
	cfg.Store, notifyHub = withNotifications(cfg.Store)
	if cfg.Store != nil {
		cfg.Store = &externalEditStore{Store: cfg.Store}
	}

	if cfg.Metrics == nil {
		cfg.Metrics = domain.NopMetrics{}
	}

	humaCfg := huma.DefaultConfig("Flow API", "1.0.0")
	api := humago.New(mux, humaCfg)

	principals := cfg.Hive.Principals
	chat := cfg.Sharkfin
	if chat != nil {
		startupCtx, startupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		watchSharkfin(cfg, chat)
		registerSharkfin(startupCtx, chat, cfg.WebhookBaseURL)
		startupCancel()
	}

	if p, ok := cfg.Workers.(domain.RuntimeProber); ok && cfg.Health != nil {
		cfg.Health.RegisterBackgroundCheck("nexus", nexusCheck(p))
	}

	svc := workflow.New(cfg.Store, cfg.Hive.Identity, cfg.Evaluators).WithDefaultNotifyChannel(cfg.DefaultNotifyChannel).
		WithMetrics(cfg.Metrics).WithLoops(cfg.Loops)
	if principals != nil {
		svc = svc.WithPrincipals(principals)
	}
	cfg.reserved.setDirectory(principals)
	if chat != nil {
		svc = svc.WithChat(chat)
	}
	svc = svc.WithGateSubjectResolver(domain.GateKindCeremony, ceremony.GateResolver{})
	var actions domain.WorkflowActions
	var revisions domain.PeerRevisions
	if cfg.Forges != nil {
		svc = svc.WithForges(cfg.Forges)
		if f, ok := cfg.Forges.Get("combine"); ok {
			if r, ok := f.(domain.GateSubjectResolver); ok {
				svc = svc.WithGateSubjectResolver(domain.GateKindBundleRelease, r)
			}
			if ad, ok := f.(interface {
				WorkflowActions() domain.WorkflowActions
			}); ok {
				actions = ad.WorkflowActions()
				svc = svc.WithWorkflowActions(actions)
			}
			revisions, _ = f.(domain.PeerRevisions)
		}
	}
	svc = svc.WithPeerIntake(cfg.FortID, revisions)
	if cfg.NexusRuntime != nil {
		svc = svc.WithNexusLive(cfg.NexusRuntime.Live)
	}
	settings, err := openRuntimeSettings(cfg)
	if err != nil {
		return nil, nil, nil, nil, nil, err
	}
	settings.nexus.useService(svc)
	svc = svc.WithHoldConfirmWindow(cfg.HoldConfirmWindow).WithHoldStopPoll(cfg.HoldStopPoll)
	if cfg.Workers != nil {
		svc = svc.WithWorkers(cfg.Workers, cfg.WorkerDefaults).WithWorkerLiveness(cfg.WorkerLivenessInterval, cfg.WorkerSpawnGrace).WithWorkerSaveGrace(cfg.WorkerSaveGrace)
		if vm, ok := cfg.Workers.(workflow.HoldVM); ok { // holds reach the worker's Nexus VM
			svc = svc.WithHoldVM(vm)
		}
		// Before any worker starts. Failing here is better than refusing every start.
		importCtx, cancel := context.WithTimeout(context.Background(), time.Minute)
		err := svc.ImportWorkerResources(importCtx)
		cancel()
		if err != nil {
			return nil, nil, nil, nil, nil, err
		}
	}

	// Before anything starts workers: agents that wait for room go first.
	if cfg.AgentWaker == nil && cfg.LocalAgentWake && svc.RunsAgents() {
		if cfg.AgentWakeSpecs == nil {
			log.Warn("local agent wake: Hive is not configured; only existing agent containers are started")
		}
		cfg.AgentWaker = svc.LocalAgentWaker(cfg.AgentWakeSpecs)
	}
	if cfg.AgentWaker != nil {
		cfg.AgentWaker = heldWaker{next: cfg.AgentWaker, svc: svc}
	}
	pending, err := newPendingWakes(cfg, svc, chat)
	if err != nil {
		return nil, nil, nil, nil, nil, err
	}
	if pending != nil {
		cfg.AgentWaker = pending
		svc = svc.WithAgentWakes(pending)
	}

	if cfg.Hive.Teams != nil {
		svc = svc.WithTeamDirectory(cfg.Hive.Teams)
	}
	if cfg.Workers != nil && cfg.BackgroundCtx != nil {
		if cfg.Hive.Pauses != nil { // before anything starts workers
			svc = svc.WithFleetPause(cfg.Hive.Pauses)
			svc.PrepareFleetPause(cfg.BackgroundCtx)
		}
		// On this service, so reconciliation shares the per-item queue.
		svc := svc // the loops must not read the variable, which is set again below
		cfg.spawn(func() { svc.RunWorkerReconciler(cfg.BackgroundCtx, cfg.TeardownReconcileInterval) })
		cfg.spawn(func() { svc.WarnRefusedWorkerResources(cfg.BackgroundCtx) })
		cfg.spawn(func() { svc.RetryWorkerResourceImport(cfg.BackgroundCtx) })
		cfg.spawn(func() { svc.RunHoldStopPoller(cfg.BackgroundCtx) })
	}

	if cfg.ModelIssues != nil {
		svc = svc.WithModelIssues(cfg.ModelIssues)
	}
	if cfg.Hive.Memory != nil {
		svc = svc.WithAgentMemory(cfg.Hive.Memory)
	}
	if cfg.Nexus != nil {
		svc = svc.WithNexus(cfg.Nexus).WithNexusDeviceRetryDelay(cfg.NexusDeviceRetryDelay).
			WithHiveProjects(cfg.NexusHiveProjects)
	}
	svc = svc.WithMedia(cfg.Media)
	pub := publication.New(cfg.Store, actions, svc.TeamDirectory()).WithCheck(svc.CheckPeerPublication)
	svc = svc.WithChangePublisher(pub)
	advisories := workflow.TemplateAdvisories{Store: cfg.Store, Sources: cfg.CatalogSources, Catalog: cfg.WorkflowCatalog, Loops: cfg.Loops}

	if cfg.BackgroundCtx != nil {
		cfg.spawn(func() { svc.RunGitHubEvents(cfg.BackgroundCtx, cfg.GitHubEventsInterval) })
		cfg.spawn(func() { svc.RunRuleSchedules(cfg.BackgroundCtx, cfg.RuleScheduleInterval) })
		cfg.spawn(func() { svc.RunModelIssues(cfg.BackgroundCtx, cfg.ModelIssueInterval) })
		cfg.spawn(func() { advisories.Run(cfg.BackgroundCtx, cfg.AdvisoryInterval) })
		cfg.spawn(func() { svc.RunStaleSweep(cfg.BackgroundCtx, cfg.StaleSweepInterval) })
		cfg.spawn(func() { svc.RunFleetPause(cfg.BackgroundCtx) })
		cfg.spawn(func() { svc.RunMediaSweep(cfg.BackgroundCtx, cfg.MediaSweepInterval) })
		svc.StartAutoStart(cfg.BackgroundCtx)
		cfg.spawn(func() { pub.Run(cfg.BackgroundCtx, publicationInterval) })
	}
	if cfg.Drains != nil {
		cfg.Drains.Add(svc.WaitRules)
		cfg.Drains.Add(svc.WaitAutoStart)
	}
	if cfg.BackgroundCtx != nil {
		svc.StartNexus(cfg.BackgroundCtx)
	}

	mentions, err := newWakeController(cfg, svc, chat)
	if err != nil {
		return nil, nil, nil, nil, nil, err
	}
	if mentions != nil && cfg.Drains != nil {
		cfg.Drains.Add(mentions.WaitInflight)
	}

	if cfg.Dispatcher == nil && chat != nil {
		cfg.Dispatcher = botpkg.New(cfg.Store, chat).WithChannel(cfg.ProjectChatChannel)
	}

	if cfg.Chat == nil && chat != nil {
		cfg.Chat = chat
	}

	var sch *scheduler.Scheduler
	if cfg.Hive.Agents != nil {
		sch = scheduler.New(scheduler.Config{
			Hive:         cfg.Hive.Agents,
			Audit:        cfg.Store,
			Projects:     cfg.Store,
			Vocabularies: cfg.Store,
			Dispatcher:   cfg.Dispatcher,
		})
	}

	authz := NewAuthzService(cfg.Store, cfg.Policy)
	if mgr, ok := cfg.Policy.(*policy.Manager); ok && mgr != nil {
		authz = NewAuthzService(cfg.Store, mgr, mgr.BootstrapAdmins()...)
		registerPolicyRoutes(api, cfg.Store, mgr, authz)
		registerSharedPolicyRoutes(mux, cfg.Store, mgr, authz, &policyEval{
			store: cfg.Store, mgr: mgr, authz: authz, dir: principals, services: cfg.ServicePrincipals,
		})
	}
	authz.WithExternalNamespaces(cfg.ExternalNamespaces)
	authz.WithExternalIssuers(cfg.ExternalIssuers)
	authz.WithMainIssuer(cfg.OIDCIssuer)
	authz.WithRequirePolicy(cfg.RequirePolicy)
	authz.WithTeamDirectory(svc.TeamDirectory())
	authz.WithKnownPrincipals(principals, cfg.ServicePrincipals)
	if cfg.RequirePolicy && cfg.Health != nil {
		cfg.Health.RegisterPeriodicCheck("policy", policyCheck(authz))
	}
	svc.WithExternalCallers(externalCallers{authz})
	svc.WithGateCardAuthorizer(func(ctx context.Context, handle, instanceID string) error {
		return authz.AuthorizeGateResponder(ctx, svc.Principals(), handle, instanceID)
	})

	registerTemplateRoutes(api, cfg.Store, svc, authz)
	registerTemplateImportRoute(mux, workflow.TemplateImporter{
		Store: cfg.Store, Sources: cfg.CatalogSources, Catalog: cfg.WorkflowCatalog, Evaluators: cfg.Evaluators, Version: cfg.Version,
	}, authz)
	registerTemplateAdvisoriesRoute(mux, advisories, authz)
	registerTemplateSharingRoutes(mux, templateSharing{
		store: cfg.Store, checker: bundle.Checker{Evaluators: cfg.Evaluators}, svc: svc, sources: cfg.CatalogSources, authz: authz,
	})
	registerInstanceRoutes(api, cfg.Store, svc, authz)
	registerBoardRoutes(api, cfg.Store, authz)
	registerWorkItemRoutes(api, cfg.Store, svc, authz)
	registerMilestoneRoutes(api, cfg.Store, svc, authz)
	registerTransitionRoutes(api, svc, authz)
	registerApprovalRoutes(api, cfg.Store, svc, authz)
	registerRuntimeDiagRoutes(api, cfg.Runtime, authz)
	registerSchedulerAndAuditDiagRoutes(api, sch, cfg.Store, authz)
	registerVocabularyRoutes(api, cfg.Store, authz)
	registerConfigDeployRoutes(api, cfg.Store, authz)
	registerProjectRoutes(api, cfg.Store, cfg.BotKeysDir, cfg.Chat, cfg.ProjectChatChannel == "", authz)
	registerBotKeyRoutes(api, cfg.Store, cfg.BotKeysDir, authz)
	registerKeyRoutes(api, cfg.Store, authz)
	registerAgentRoutes(api, cfg.Hive.Agents, authz)
	registerAuditRoutes(api, cfg.Store, authz)
	registerRefRoutes(api, cfg.Store, authz)
	registerWorkItemSearchRoutes(api, cfg.Store, svc, authz)
	registerCommandRoutes(api, cfg.Store, svc, authz)
	registerPreferenceRoutes(api, cfg.Store, authz)
	registerPrincipalRoutes(api, svc, authz)
	registerWorkerRoutes(api, svc, authz)
	registerWorkerJobRoutes(api, svc, authz)
	registerAgentProviderRoutes(api, svc, authz)
	registerAgentNetworkRoutes(api, svc, authz)
	registerWorkerResourceRoutes(api, cfg.Store, svc, authz)
	registerRuntimeAgentRoutes(api, svc, authz)
	registerMediaRoutes(api, mux, svc, authz)
	registerWorkerTraceRoutes(mux, svc, authz)
	registerUsageRoutes(mux, cfg.Store, authz)
	registerStorageUsageRoutes(mux, cfg.Store, authz, svc.MediaKey(storagePagePurpose), cfg.AuditArchive)
	registerWorkerLeaseRoutes(mux, cfg.Store, authz)
	holdNames := cfg.reserved
	if holdNames == nil { // no sign-in: agents and services are still named
		holdNames = newReservedNames(cfg.ServicePrincipals)
		holdNames.setDirectory(principals)
	}
	holds := NewHoldControl(svc, authz, holdNames)
	if cfg.HoldWebhooks != nil {
		svc.WithHoldEvents(&holdEventPublisher{sender: cfg.HoldWebhooks, authz: authz})
		if cfg.BackgroundCtx != nil {
			cfg.spawn(func() { cfg.HoldWebhooks.Run(cfg.BackgroundCtx) })
		}
	}
	registerHoldRoutes(mux, holds)
	registerE2ERoutes(mux, svc)

	scheduleCfg := schedules.Config{
		Store:        cfg.Store,
		Evaluators:   cfg.Evaluators,
		Switches:     cfg.Hive.Switches,
		Waker:        cfg.AgentWaker,
		StartsOff:    true, // until the runtime settings are applied
		WakeTTL:      cfg.WakeTTL,
		TickInterval: cfg.ScheduleTickInterval,
		Webhooks:     cfg.ScheduleWebhooks,
		Metrics:      cfg.Metrics,
		Loops:        cfg.Loops,
	}
	if cfg.Store != nil {
		scheduleCfg.Items = scheduleWorkItems{Store: cfg.Store, svc: svc}
	}
	scheduleSvc := schedules.New(scheduleCfg)
	if pending != nil {
		pending.SetNeeded(scheduleSvc.StartNeeded)
		cfg.spawn(func() { pending.Run(cfg.BackgroundCtx) })
	}
	if cfg.Store != nil {
		svc.WithWorkWakes(workWakes{scheduleSvc}.wake)
		svc.WithRuleWakes(workWakes{scheduleSvc}.wakeForRule)
	}
	if cfg.Drains != nil {
		// In this order: work wakes start agents.
		cfg.Drains.Add(svc.WaitWorkWakes)
		cfg.Drains.Add(scheduleSvc.WaitStarts)
		if pending != nil {
			cfg.Drains.Add(pending.Wait)
		}
	}
	registerScheduleRoutes(api, mux, scheduleSvc, authz, cfg.WakeKeepAlive)
	if cfg.Store != nil {
		registerResourceShareRoutes(mux, resourceShareAPI{svc: scheduleSvc, authz: authz, principals: principals, runsWorkers: svc.RunsWorkers})
		registerInstanceEventRoute(mux, cfg.Store, svc, authz, cfg.WakeKeepAlive)
	}
	switch {
	case cfg.BackgroundCtx == nil || cfg.Store == nil:
	case cfg.ScheduleTickInterval < 0:
		cfg.Loops.Add(liveness.Schedules, 0, 0)
	default:
		cfg.spawn(func() { scheduleSvc.Run(cfg.BackgroundCtx) })
	}
	settings.start(runtimeParts{
		autoSwitch: func() (*autoswitch.Service, string) { return newAutoSwitch(cfg, scheduleSvc, chat, svc) },
		wakeMissing: func() string {
			if pending == nil {
				return "nothing that starts agents (Hive or a local runtime) is configured"
			}
			return ""
		},
		starts: scheduleSvc, pending: pending, mentions: mentions,
	})
	settingsAPI := registerRuntimeSettingsRoutes(mux, settings, authz)

	uiFS, err := fs.Sub(flowweb.Dist, "dist")
	if err == nil {
		registerUIRoutes(mux, uiFS, cfg.Version, settings.advertises, authz, pendingWakeCount(cfg.Store))
	}
	if cfg.Store != nil {
		ceremonies := newCeremonyService(cfg, svc, principals, notifyHub)
		registerCeremonyRoutes(mux, authz, ceremonies)
		registerSetupGrantRoutes(mux, cfg.Store, authz)
		if cfg.BackgroundCtx != nil {
			cfg.spawn(func() { ceremonies.Run(cfg.BackgroundCtx) })
		}
	}
	if notifyHub != nil {
		part := NewFlowPart(cfg.Store, svc, authz)
		registerFlowPartRoutes(mux, cfg.Store, authz, holds, part)
		engine := newProvisioningEngine(cfg, authz, part, notifyHub)
		registerProvisioningRoutes(mux, engine)
		notify := registerNotificationRoutes(mux, cfg.Store, svc, authz, notifyHub, engine.MayRead, mayReadCeremony(authz))
		push := registerPushRoutes(mux, notify, cfg.Push)
		if cfg.BackgroundCtx != nil {
			if cfg.Push != nil {
				wakes := pushwake.New(pushwake.Config{
					Store: cfg.Store, Hub: notifyHub, Sender: cfg.Push.sender, Eligible: push.eligible,
					Metrics: cfg.Metrics, Loops: cfg.Loops, Timing: cfg.Push.Timing,
				})
				cfg.spawn(func() { wakes.Run(cfg.BackgroundCtx) })
			}
			cfg.spawn(func() { engine.Run(cfg.BackgroundCtx) })
		}
	}
	mux.HandleFunc("GET /v1/health", HandleHealth(cfg.Health))
	registerProbeRoutes(mux, cfg.Store)
	registerPublicationRoutes(mux, cfg.Store, authz, pub)
	registerPeerIntakeRoutes(mux, cfg.Store, svc, authz)
	mux.Handle("POST "+domain.SharkfinWebhookPath, withWebhookAuthz(authz, policy.CapWebhookReceiveSharkfin, HandleSharkfinWebhookWith(SharkfinWebhookConfig{
		Commands:  logFlowCommand,
		GateCards: svc,
	})))
	mux.Handle("POST /v1/webhooks/combine", withWebhookAuthz(authz, policy.CapWebhookReceiveCombine, HandleCombineWebhookWithStore(cfg.Store, cfg.Store, cfg.Dispatcher, cfg.Store)))
	mux.Handle("POST /v1/webhooks/github", HandleGitHubWebhook(GitHubWebhookConfig{
		Secret:     cfg.GitHubWebhookSecret,
		SecretFile: cfg.GitHubWebhookSecretFile,
		Store:      cfg.Store,
		Service:    svc,
	}))

	mux.Handle("POST /v1/webhooks/nexus", HandleNexusWebhook(NexusWebhookConfig{
		Subscriptions: settings.nexus.subscriptions,
		Store:         cfg.Store,
		Service:       nexusService(svc, cfg.Nexus),
	}))

	mcpHandler := NewMCPHandler(MCPDeps{
		Store: cfg.Store,
		Svc:   svc,
		Authz: authz,
		Holds: holds,

		RuntimeSettings: settingsAPI,
	})
	mux.Handle("/mcp", mcpHandler)

	return mux, sch, authz, scheduleSvc, svc.ItemHints(), nil
}

// nexusService is svc when Nexus is configured, else nil (the receiver then
// answers 503).
func nexusService(svc *workflow.Service, nexus domain.NexusJobs) *workflow.Service {
	if nexus == nil {
		return nil
	}
	return svc
}

// logFlowCommand logs Flow commands received in chat message metadata. No
// command acts yet: gate decisions arrive only as answers to gate cards,
// whose responders Sharkfin vouches for.
func logFlowCommand(cmd *FlowCommand) {
	log.Info("sharkfin flow command received", "action", cmd.Action, "work_item", cmd.WorkItemID, "from", cmd.FromAgent, "channel", cmd.Channel)
}

// watchSharkfin checks and counts Sharkfin outages.
func watchSharkfin(cfg ServerConfig, a Sharkfin) {
	a.OnPostFailed(func() { cfg.Metrics.NotificationFailed(domain.NotifySharkfin) })
	if cfg.Health != nil {
		cfg.Health.RegisterBackgroundCheck("sharkfin", sharkfinCheck(a.Probe))
	}
}

// registerSharkfin registers Flow as a Sharkfin service bot and, when Flow
// is reachable, its webhook. Failures only disable inbound chat events.
func registerSharkfin(ctx context.Context, a Sharkfin, webhookBaseURL string) {
	if err := a.Register(ctx); err != nil {
		log.Warn("sharkfin register failed", "err", err)
	}
	if webhookBaseURL != "" {
		callbackURL := strings.TrimRight(webhookBaseURL, "/") + domain.SharkfinWebhookPath
		// Registered once: a webhook kept from an earlier start is reused,
		// so answers and messages are not delivered twice. Those of an
		// earlier address are removed.
		if id, created, err := a.EnsureWebhook(ctx, callbackURL); err != nil {
			log.Warn("sharkfin register webhook failed", "err", err)
		} else if created {
			log.Info("sharkfin webhook registered", "id", id)
		}
	}
}

// NewServer creates and configures the primary HTTP server.
func NewServer(cfg ServerConfig) (*http.Server, *scheduler.Scheduler) {
	mainSrv, _, sch, _ := NewServers(ServerConfig{
		Bind:                    cfg.Bind,
		Port:                    cfg.Port,
		Version:                 cfg.Version,
		OIDCValidator:           cfg.OIDCValidator,
		Evaluators:              cfg.Evaluators,
		OIDCIssuer:              cfg.OIDCIssuer,
		CeremonyOrigins:         cfg.CeremonyOrigins,
		CatalogSources:          cfg.CatalogSources,
		WorkflowCatalog:         cfg.WorkflowCatalog,
		Provisioning:            cfg.Provisioning,
		ExternalNamespaces:      cfg.ExternalNamespaces,
		ExternalIssuers:         cfg.ExternalIssuers,
		ServicePrincipals:       cfg.ServicePrincipals,
		Policy:                  cfg.Policy,
		RequireAuth:             cfg.RequireAuth,
		RequirePolicy:           cfg.RequirePolicy,
		Sharkfin:                cfg.Sharkfin,
		Hive:                    cfg.Hive,
		DefaultNotifyChannel:    cfg.DefaultNotifyChannel,
		ProjectChatChannel:      cfg.ProjectChatChannel,
		WebhookBaseURL:          cfg.WebhookBaseURL,
		Health:                  cfg.Health,
		Store:                   cfg.Store,
		Metrics:                 cfg.Metrics,
		Loops:                   cfg.Loops,
		Runtime:                 cfg.Runtime,
		BotKeysDir:              cfg.BotKeysDir,
		Dispatcher:              cfg.Dispatcher,
		Chat:                    cfg.Chat,
		Forges:                  cfg.Forges,
		GitHubWebhookSecret:     cfg.GitHubWebhookSecret,
		GitHubWebhookSecretFile: cfg.GitHubWebhookSecretFile,
		Nexus:                   cfg.Nexus,
		NexusRuntime:            cfg.NexusRuntime,
		ScheduleTickInterval:    cfg.ScheduleTickInterval,
		WakeTTL:                 cfg.WakeTTL,
		WakeKeepAlive:           cfg.WakeKeepAlive,
		ScheduleWebhooks:        cfg.ScheduleWebhooks,
		WakeCooldown:            cfg.WakeCooldown,
		WakeMaxAge:              cfg.WakeMaxAge,
		WakeMaxHold:             cfg.WakeMaxHold,
		AgentWaker:              cfg.AgentWaker,

		RuntimeSeed:       cfg.RuntimeSeed,
		WorkerTimeoutSeed: cfg.WorkerTimeoutSeed,
		Media:             cfg.Media,
	})
	return mainSrv, sch
}

// Handler serves everything of Flow: the REST API, MCP, the webhook receivers, the
// UI and the health routes. It is bound to no address.
type Handler struct {
	http.Handler
	// Scheduler is nil without Hive.
	Scheduler *scheduler.Scheduler

	mux     *http.ServeMux
	authz   *AuthzService
	streams []func()
}

// CloseStreams ends the open event streams, which a graceful shutdown of a server
// would otherwise wait for.
func (h *Handler) CloseStreams() {
	for _, end := range h.streams {
		end()
	}
}

// MTLSHandler serves the same as h, but knows its callers only by their verified
// client certificates. Their names are the DNS names that end in sanSuffix, or
// without it the common names.
func (h *Handler) MTLSHandler(sanSuffix string) http.Handler {
	mw := flowauth.NewMiddleware(flowauth.MiddlewareOptions{MTLSOnly: true, MTLSSANSuffix: sanSuffix})
	return withRequestMeta(publicPathSkip(mw(h.authz.denyWithoutPolicy(h.mux)), h.mux))
}

// NewHandler builds the handler for callers with a bearer token, and starts the
// loops of cfg.BackgroundCtx. It ignores what cfg says about listeners.
func NewHandler(cfg ServerConfig) (*Handler, error) {
	var notifyHub *notifications.Hub
	cfg.Store, notifyHub = withNotifications(cfg.Store)
	if cfg.OIDCValidator != nil {
		cfg.reserved = newReservedNames(cfg.ServicePrincipals)
		cfg.OIDCValidator = &signInGuard{next: cfg.OIDCValidator, names: cfg.reserved, external: cfg.ExternalNamespaces}
	}
	mux, sch, authz, scheduleSvc, hints, err := buildMux(cfg)
	if err != nil {
		return nil, err
	}

	var keyValidator flowauth.Validator
	if cfg.Store != nil {
		keyValidator = flowauth.NewScopedKeyValidator(&storeKeyLookup{store: cfg.Store}).WithExternalNamespaces(cfg.ExternalNamespaces)
	}

	var mainHandler http.Handler = mux
	if cfg.OIDCValidator != nil || (cfg.Policy != nil && cfg.Policy.Current() != nil) || cfg.RequireAuth || cfg.RequirePolicy {
		mw := flowauth.NewMiddleware(flowauth.MiddlewareOptions{
			JWTValidator: cfg.OIDCValidator,
			KeyValidator: keyValidator,
		})
		mainHandler = publicPathSkip(mw(authz.denyWithoutPolicy(mux)), mux)
	}

	h := &Handler{Handler: withRequestMeta(mainHandler), Scheduler: sch, mux: mux, authz: authz,
		streams: []func(){scheduleSvc.Hub().Close, hints.Close}}
	if notifyHub != nil {
		h.streams = append(h.streams, notifyHub.Close)
	}
	return h, nil
}

// NewServers constructs the primary HTTP server and, when cfg.MTLSConfig is set
// with a non-empty Addr, a dedicated TLS 1.3 mTLS server for agents and services.
func NewServers(cfg ServerConfig) (*http.Server, *http.Server, *scheduler.Scheduler, error) {
	h, err := NewHandler(cfg)
	if err != nil {
		return nil, nil, nil, err
	}
	mainSrv := &http.Server{
		Addr:         fmt.Sprintf("%s:%d", cfg.Bind, cfg.Port),
		Handler:      h.Handler,
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  60 * time.Second,
	}
	// Shutdown waits for open requests; end the event streams.
	mainSrv.RegisterOnShutdown(h.CloseStreams)

	if cfg.MTLSConfig == nil || cfg.MTLSConfig.Addr == "" {
		return mainSrv, nil, h.Scheduler, nil
	}

	reloader, err := flowauth.NewMTLSReloader(*cfg.MTLSConfig)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("init mtls listener: %w", err)
	}
	mtlsSrv := &http.Server{
		Addr:         cfg.MTLSConfig.Addr,
		Handler:      h.MTLSHandler(cfg.MTLSConfig.SANSuffix),
		TLSConfig:    reloader.TLSConfig(),
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  60 * time.Second,
	}
	mtlsSrv.RegisterOnShutdown(h.CloseStreams)
	return mainSrv, mtlsSrv, h.Scheduler, nil
}

// ListenAndServe starts the HTTP server on the configured address.
func ListenAndServe(srv *http.Server) error {
	ln, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", srv.Addr, err)
	}
	fmt.Printf("Flow daemon listening on %s\n", ln.Addr())
	return srv.Serve(ln)
}

// ListenAndServeTLS starts the dedicated TLS 1.3 mTLS server on its configured address.
func ListenAndServeTLS(srv *http.Server) error {
	ln, err := tls.Listen("tcp", srv.Addr, srv.TLSConfig)
	if err != nil {
		return fmt.Errorf("listen mTLS %s: %w", srv.Addr, err)
	}
	fmt.Printf("Flow mTLS listener listening on %s\n", ln.Addr())
	return srv.Serve(ln)
}
