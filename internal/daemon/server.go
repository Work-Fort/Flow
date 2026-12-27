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
	"time"

	"github.com/charmbracelet/log"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	pylonclient "github.com/Work-Fort/Pylon/client/go"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	botpkg "github.com/Work-Fort/Flow/internal/bot"
	"github.com/Work-Fort/Flow/internal/ceremony"
	"github.com/Work-Fort/Flow/internal/domain"
	combineinfra "github.com/Work-Fort/Flow/internal/infra/combine"
	hiveinfra "github.com/Work-Fort/Flow/internal/infra/hive"
	sharkfininfra "github.com/Work-Fort/Flow/internal/infra/sharkfin"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
	"github.com/Work-Fort/Flow/internal/liveness"
	"github.com/Work-Fort/Flow/internal/notifications"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/publication"
	"github.com/Work-Fort/Flow/internal/scheduler"
	"github.com/Work-Fort/Flow/internal/schedules"
	"github.com/Work-Fort/Flow/internal/stdwebhook"
	"github.com/Work-Fort/Flow/internal/webhookout"
	"github.com/Work-Fort/Flow/internal/workflow"
	flowweb "github.com/Work-Fort/Flow/web"
)

// PylonServices holds the Pylon-registered service names for each downstream dependency.
// Values are passed to pylonClient.ServiceByName — override in config if your
// service is registered under a non-default name (e.g. "borg" instead of "hive").
type PylonServices struct {
	Hive     string
	Sharkfin string
}

// ServerConfig holds configuration for the HTTP server(s).
type ServerConfig struct {
	Bind          string
	Port          int
	Version       string
	OIDCValidator flowauth.Validator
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
	ServiceToken  string
	PylonURL      string
	// Pylon has the credentials for reading the ceremony origins at PylonURL.
	Pylon svcclient.Config
	// FortID names this fort in hardware-key ceremonies. Without it none starts.
	FortID        string
	PylonServices PylonServices
	// Sharkfin, when its BaseURL is set, addresses Sharkfin directly
	// instead of discovering it through Pylon.
	Sharkfin sharkfininfra.Config
	// Hive, when its BaseURL is set, addresses Hive directly (identity,
	// agent pool and agent switches) instead of discovering it through
	// Pylon. A broken Hive config fails server construction.
	Hive svcclient.Config
	// CombineAPI addresses Combine for setting up projects. Empty: plans show it
	// as unavailable.
	CombineAPI svcclient.Config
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
	// Metrics counts events for /metrics; nil counts nothing.
	Metrics domain.MetricsRecorder
	// Loops, when set, tracks the background loops.
	Loops   *liveness.Loops
	Runtime domain.RuntimeDriver
	// Workers launches ephemeral per-work-item worker VMs for instances with
	// a "runtime" integration config; nil disables the feature.
	Workers domain.WorkerLauncher
	// BackgroundCtx, when set, runs the worker teardown reconciler until it ends.
	BackgroundCtx             context.Context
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
	// on hive.model_issue (0 turns it off); ModelIssues reads them, else
	// the Hive that Flow addresses or Pylon discovered does.
	ModelIssueInterval time.Duration
	ModelIssues        domain.ModelIssueSource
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
	// Nexus, when set, runs Nexus jobs from "nexus" hooks. NexusSubscriptions
	// configure the receiver of its events, one per Nexus node.
	Nexus              domain.NexusJobs
	NexusSubscriptions []NexusSubscription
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
	// ScheduleWebhookSigner signs the schedule.fired webhooks of schedules
	// with an http(s) target; nil refuses such targets.
	ScheduleWebhookSigner *stdwebhook.Verifier

	// AutoSwitch moves agents with auto switch on to an account with quota
	// and wakes them (#hive#859). Its Mode is off unless set.
	AutoSwitch AutoSwitchConfig

	// WakeController enables the mention-triggered Wake Controller, which
	// needs Sharkfin, BackgroundCtx and a waker: AgentWaker or, with
	// WakeHiveFallback, the Hive that Pylon discovered.
	WakeController bool
	WakeCooldown   time.Duration
	// WakeMaxAge and WakeMaxHold limit how long a refused wake is tried and
	// how long it holds back new workers (0: 2h and 15m).
	WakeMaxAge, WakeMaxHold time.Duration
	AgentWaker              domain.AgentWaker
	WakeHiveFallback        bool
	// LocalAgentWake makes the Wake Controller start persistent agents with
	// the local runtime (cfg.Workers), creating missing containers from the
	// wake specs that AgentWakeSpecs (or else the Hive that Pylon discovered)
	// returns. It is used when AgentWaker is nil.
	LocalAgentWake bool
	AgentWakeSpecs domain.AgentWakeSpecSource

	// AdvertiseNotificationPath sets notification_path in /ui/health, so
	// that Scope subscribes to GET /v1/notifications/subscribe. The stream
	// is served either way.
	AdvertiseNotificationPath bool

	// Media stores work item attachments and signs their /media playback
	// URLs; a zero value disables attachments.
	Media workflow.MediaConfig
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

func buildMux(cfg ServerConfig) (*http.ServeMux, *scheduler.Scheduler, *AuthzService, *schedules.Service, *workflow.ItemHints, error) {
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

	var identityProvider domain.IdentityProvider
	var hiveAgentClient domain.HiveAgentClient
	var agentSwitches domain.AgentSwitchReader
	var chatAdapter *sharkfininfra.Adapter
	var pylonHiveURL string
	var principals domain.PrincipalDirectory

	if cfg.Hive.BaseURL != "" {
		adapter, err := hiveinfra.NewWithConfig(cfg.Hive)
		if err != nil {
			return nil, nil, nil, nil, nil, fmt.Errorf("init hive identity: %w", err)
		}
		identityProvider = adapter
		hiveAgentClient = adapter
		agentSwitches = adapter
		dir, err := hiveinfra.NewDirectory(cfg.Hive)
		if err != nil {
			return nil, nil, nil, nil, nil, fmt.Errorf("init hive principal directory: %w", err)
		}
		principals = dir
		log.Info("hive identity enabled", "mtls", cfg.Hive.ClientCert != "",
			"token", cfg.Hive.ClientCert == "" && cfg.Hive.TokenFile == "" && strings.TrimSpace(cfg.Hive.Token) != "",
			"token_file", cfg.Hive.ClientCert == "" && cfg.Hive.TokenFile != "")
	}

	// Pylon is asked only for the services not addressed directly.
	if cfg.PylonURL != "" && (cfg.Hive.BaseURL == "" || cfg.Sharkfin.BaseURL == "") {
		pylonClient := pylonclient.New(cfg.PylonURL, cfg.ServiceToken)
		startupCtx, startupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer startupCancel()

		if cfg.Hive.BaseURL == "" {
			if hiveSvc, err := pylonClient.ServiceByName(startupCtx, cfg.PylonServices.Hive); err == nil {
				pylonHiveURL = hiveSvc.BaseURL
				adapter := hiveinfra.New(hiveSvc.BaseURL, cfg.ServiceToken)
				identityProvider = adapter
				hiveAgentClient = adapter
				agentSwitches = adapter
				if dir, err := hiveinfra.NewDirectory(svcclient.Config{BaseURL: hiveSvc.BaseURL, Token: cfg.ServiceToken}); err == nil {
					principals = dir
				}
			} else {
				log.Warn("hive not found in Pylon, identity checks disabled", "err", err)
			}
		}

		if cfg.Sharkfin.BaseURL == "" {
			if sharkfinSvc, err := pylonClient.ServiceByName(startupCtx, cfg.PylonServices.Sharkfin); err == nil {
				chatAdapter = sharkfininfra.New(sharkfinSvc.BaseURL, cfg.ServiceToken)
				watchSharkfin(cfg, chatAdapter)
				registerSharkfin(startupCtx, chatAdapter, cfg.WebhookBaseURL)
			} else {
				log.Warn("sharkfin not found in Pylon, chat disabled", "err", err)
				if cfg.Health != nil {
					// Flow asks Pylon only once. A Pylon that has no
					// Sharkfin is a valid setup, one that fails is not.
					res := CheckResult{Severity: SeverityOK, Message: "not registered in Pylon when Flow started; chat is off"}
					if !errors.Is(err, pylonclient.ErrNotFound) {
						res = CheckResult{Severity: SeverityWarning, Message: "Pylon did not answer when Flow started; chat is off until Flow restarts"}
					}
					cfg.Health.RegisterBootCheck("sharkfin", func(context.Context) CheckResult { return res })
				}
			}
		}
	}
	if cfg.Sharkfin.BaseURL != "" {
		startupCtx, startupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer startupCancel()
		chatAdapter = sharkfininfra.NewWithConfig(cfg.Sharkfin)
		watchSharkfin(cfg, chatAdapter)
		registerSharkfin(startupCtx, chatAdapter, cfg.WebhookBaseURL)
		log.Info("sharkfin chat enabled", "mtls", cfg.Sharkfin.ClientCertFile != "", "api_key", cfg.Sharkfin.APIKey != "")
	}

	if p, ok := cfg.Workers.(domain.RuntimeProber); ok && cfg.Health != nil {
		cfg.Health.RegisterBackgroundCheck("nexus", nexusCheck(p))
	}

	svc := workflow.New(cfg.Store, identityProvider).WithDefaultNotifyChannel(cfg.DefaultNotifyChannel).
		WithMetrics(cfg.Metrics).WithLoops(cfg.Loops)
	if principals != nil {
		svc = svc.WithPrincipals(principals)
	}
	cfg.reserved.setDirectory(principals)
	if chatAdapter != nil {
		svc = svc.WithChat(chatAdapter)
	}
	svc = svc.WithGateSubjectResolver(domain.GateKindCeremony, ceremony.GateResolver{})
	var actions domain.WorkflowActions
	if cfg.Forges != nil {
		svc = svc.WithForges(cfg.Forges)
		if f, ok := cfg.Forges.Get("combine"); ok {
			if r, ok := f.(domain.GateSubjectResolver); ok {
				svc = svc.WithGateSubjectResolver(combineinfra.BundleReleaseKind, r)
			}
			if ad, ok := f.(interface {
				WorkflowActions() domain.WorkflowActions
			}); ok {
				actions = ad.WorkflowActions()
				svc = svc.WithWorkflowActions(actions)
			}
		}
	}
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
		specs := cfg.AgentWakeSpecs
		if specs == nil && pylonHiveURL != "" {
			if c, err := hiveinfra.NewWakeSpecClient(svcclient.Config{BaseURL: pylonHiveURL, Token: cfg.ServiceToken}); err == nil {
				specs = c
			}
		}
		if specs == nil {
			log.Warn("local agent wake: Hive is not configured; only existing agent containers are started")
		}
		cfg.AgentWaker = svc.LocalAgentWaker(specs)
	}
	if waker, err := resolveAgentWaker(cfg, pylonHiveURL); err != nil {
		log.Warn("agents are not woken", "err", err)
	} else {
		cfg.AgentWaker = waker
	}
	if cfg.AgentWaker != nil {
		cfg.AgentWaker = heldWaker{next: cfg.AgentWaker, svc: svc}
	}
	pending, err := newPendingWakes(cfg, svc, chatAdapter)
	if err != nil {
		return nil, nil, nil, nil, nil, err
	}
	if pending != nil {
		cfg.AgentWaker = pending
		svc = svc.WithAgentWakes(pending)
	}

	if cfg.Workers != nil && cfg.BackgroundCtx != nil {
		// On this service, so reconciliation shares the per-item queue.
		go svc.RunWorkerReconciler(cfg.BackgroundCtx, cfg.TeardownReconcileInterval)
		go svc.WarnRefusedWorkerResources(cfg.BackgroundCtx)
		go svc.RetryWorkerResourceImport(cfg.BackgroundCtx)
		go svc.RunHoldStopPoller(cfg.BackgroundCtx)
	}

	if issues := modelIssueSource(cfg, pylonHiveURL); issues != nil {
		svc = svc.WithModelIssues(issues)
	}
	if hiveCfg := hiveReadConfig(cfg, pylonHiveURL); hiveCfg.BaseURL != "" {
		if teams, err := hiveinfra.NewTeamClient(hiveCfg); err != nil {
			log.Warn("hive team directory disabled", "err", err)
		} else {
			svc = svc.WithTeamDirectory(teams)
		}
		if memory, err := hiveinfra.NewMemoryClient(hiveCfg); err != nil {
			log.Warn("hive agent memory disabled", "err", err)
		} else {
			svc = svc.WithAgentMemory(memory)
		}
	}
	if cfg.Nexus != nil {
		svc = svc.WithNexus(cfg.Nexus, nexusSubscriptionIDs(cfg.NexusSubscriptions)...).WithNexusDeviceRetryDelay(cfg.NexusDeviceRetryDelay)
	}
	svc = svc.WithMedia(cfg.Media)
	pub := publication.New(cfg.Store, actions, svc.TeamDirectory())
	svc = svc.WithChangePublisher(pub)

	if cfg.BackgroundCtx != nil {
		go svc.RunGitHubEvents(cfg.BackgroundCtx, cfg.GitHubEventsInterval)
		go svc.RunRuleSchedules(cfg.BackgroundCtx, cfg.RuleScheduleInterval)
		go svc.RunModelIssues(cfg.BackgroundCtx, cfg.ModelIssueInterval)
		go svc.RunStaleSweep(cfg.BackgroundCtx, cfg.StaleSweepInterval)
		go svc.RunAutoStart(cfg.BackgroundCtx)
		go pub.Run(cfg.BackgroundCtx, publicationInterval)
	}
	if cfg.Drains != nil {
		cfg.Drains.Add(svc.WaitRules)
		cfg.Drains.Add(svc.WaitAutoStart)
	}
	if cfg.BackgroundCtx != nil {
		svc.StartNexus(cfg.BackgroundCtx)
	}

	if cfg.BackgroundCtx != nil {
		if ctrl, err := newWakeController(cfg, chatAdapter); err != nil {
			log.Warn("wake controller disabled", "err", err)
		} else if ctrl != nil {
			go ctrl.Run(cfg.BackgroundCtx)
			if cfg.Drains != nil {
				cfg.Drains.Add(ctrl.WaitInflight)
			}
		}
	}

	if cfg.Dispatcher == nil && chatAdapter != nil {
		cfg.Dispatcher = botpkg.New(cfg.Store, chatAdapter).WithChannel(cfg.ProjectChatChannel)
	}

	if cfg.Chat == nil && chatAdapter != nil {
		cfg.Chat = chatAdapter
	}

	var sch *scheduler.Scheduler
	if hiveAgentClient != nil {
		sch = scheduler.New(scheduler.Config{
			Hive:         hiveAgentClient,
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

	registerTemplateRoutes(api, cfg.Store, authz)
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
	registerAgentRoutes(api, hiveAgentClient, authz)
	registerAuditRoutes(api, cfg.Store, authz)
	registerRefRoutes(api, cfg.Store, authz)
	registerWorkItemSearchRoutes(api, cfg.Store, svc, authz)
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
	holdNames := cfg.reserved
	if holdNames == nil { // no sign-in: agents and services are still named
		holdNames = newReservedNames(cfg.ServicePrincipals)
		holdNames.setDirectory(principals)
	}
	holds := NewHoldControl(svc, authz, holdNames)
	if cfg.HoldWebhooks != nil {
		svc.WithHoldEvents(&holdEventPublisher{sender: cfg.HoldWebhooks, authz: authz})
		if cfg.BackgroundCtx != nil {
			go cfg.HoldWebhooks.Run(cfg.BackgroundCtx)
		}
	}
	registerHoldRoutes(mux, holds)
	registerE2ERoutes(mux, svc)

	scheduleCfg := schedules.Config{
		Store:         cfg.Store,
		Switches:      agentSwitches,
		Waker:         cfg.AgentWaker,
		WakeTTL:       cfg.WakeTTL,
		TickInterval:  cfg.ScheduleTickInterval,
		WebhookSigner: cfg.ScheduleWebhookSigner,
		Metrics:       cfg.Metrics,
		Loops:         cfg.Loops,
	}
	if cfg.Store != nil {
		scheduleCfg.Items = scheduleWorkItems{Store: cfg.Store, svc: svc}
	}
	scheduleSvc := schedules.New(scheduleCfg)
	if pending != nil {
		pending.SetNeeded(scheduleSvc.StartNeeded)
		go pending.Run(cfg.BackgroundCtx)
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
		registerInstanceEventRoute(mux, cfg.Store, svc, authz, cfg.WakeKeepAlive)
	}
	switch {
	case cfg.BackgroundCtx == nil || cfg.Store == nil:
	case cfg.ScheduleTickInterval < 0:
		cfg.Loops.Add(liveness.Schedules, 0, 0)
	default:
		go scheduleSvc.Run(cfg.BackgroundCtx)
	}
	startAutoSwitch(cfg, scheduleSvc, chatAdapter, func(ctx context.Context, agentID string) bool {
		_, held := svc.AgentHeld(ctx, agentID)
		return held
	}, svc.FirePoolResets)

	uiFS, err := fs.Sub(flowweb.Dist, "dist")
	if err == nil {
		registerUIRoutes(mux, uiFS, cfg.Version, cfg.AdvertiseNotificationPath, authz, pendingWakeCount(cfg.Store))
	}
	if cfg.Store != nil {
		ceremonies := newCeremonyService(cfg, svc, principals, notifyHub)
		registerCeremonyRoutes(mux, authz, ceremonies)
		if cfg.BackgroundCtx != nil {
			go ceremonies.Run(cfg.BackgroundCtx)
		}
	}
	if notifyHub != nil {
		part := NewFlowPart(cfg.Store, svc, authz)
		registerFlowPartRoutes(mux, cfg.Store, authz, part)
		engine := newProvisioningEngine(cfg, hiveReadConfig(cfg, pylonHiveURL), authz, part, notifyHub)
		registerProvisioningRoutes(mux, engine)
		registerNotificationRoutes(mux, cfg.Store, svc, authz, notifyHub, engine.MayRead, mayReadCeremony(authz))
		if cfg.BackgroundCtx != nil {
			go engine.Run(cfg.BackgroundCtx)
		}
	}
	mux.HandleFunc("GET /v1/health", HandleHealth(cfg.Health))
	registerPublicationRoutes(mux, cfg.Store, authz, pub)
	mux.Handle("POST "+sharkfininfra.WebhookPath, withWebhookAuthz(authz, policy.CapWebhookReceiveSharkfin, HandleSharkfinWebhookWith(SharkfinWebhookConfig{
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
		Subscriptions: cfg.NexusSubscriptions,
		Store:         cfg.Store,
		Service:       nexusService(svc, cfg.Nexus),
	}))

	mcpHandler := NewMCPHandler(MCPDeps{
		Store: cfg.Store,
		Svc:   svc,
		Authz: authz,
		Holds: holds,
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
func watchSharkfin(cfg ServerConfig, a *sharkfininfra.Adapter) {
	a.OnPostFailed(func() { cfg.Metrics.NotificationFailed(domain.NotifySharkfin) })
	if cfg.Health != nil {
		cfg.Health.RegisterBackgroundCheck("sharkfin", sharkfinCheck(a.Probe))
	}
}

// registerSharkfin registers Flow as a Sharkfin service bot and, when Flow
// is reachable, its webhook. Failures only disable inbound chat events.
func registerSharkfin(ctx context.Context, a *sharkfininfra.Adapter, webhookBaseURL string) {
	if err := a.Register(ctx); err != nil {
		log.Warn("sharkfin register failed", "err", err)
	}
	if webhookBaseURL != "" {
		callbackURL := strings.TrimRight(webhookBaseURL, "/") + sharkfininfra.WebhookPath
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
		OIDCIssuer:              cfg.OIDCIssuer,
		CombineAPI:              cfg.CombineAPI,
		ExternalNamespaces:      cfg.ExternalNamespaces,
		ExternalIssuers:         cfg.ExternalIssuers,
		ServicePrincipals:       cfg.ServicePrincipals,
		Policy:                  cfg.Policy,
		RequireAuth:             cfg.RequireAuth,
		RequirePolicy:           cfg.RequirePolicy,
		ServiceToken:            cfg.ServiceToken,
		PylonURL:                cfg.PylonURL,
		PylonServices:           cfg.PylonServices,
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
		NexusSubscriptions:      cfg.NexusSubscriptions,
		ScheduleTickInterval:    cfg.ScheduleTickInterval,
		WakeTTL:                 cfg.WakeTTL,
		WakeKeepAlive:           cfg.WakeKeepAlive,
		ScheduleWebhookSigner:   cfg.ScheduleWebhookSigner,
		WakeController:          cfg.WakeController,
		WakeCooldown:            cfg.WakeCooldown,
		WakeMaxAge:              cfg.WakeMaxAge,
		WakeMaxHold:             cfg.WakeMaxHold,
		AgentWaker:              cfg.AgentWaker,
		WakeHiveFallback:        cfg.WakeHiveFallback,

		AdvertiseNotificationPath: cfg.AdvertiseNotificationPath,
		Media:                     cfg.Media,
	})
	return mainSrv, sch
}

// NewServers constructs the primary HTTP server and, when cfg.MTLSConfig is set
// with a non-empty Addr, a dedicated TLS 1.3 mTLS server for agents and services.
func NewServers(cfg ServerConfig) (*http.Server, *http.Server, *scheduler.Scheduler, error) {
	var notifyHub *notifications.Hub
	cfg.Store, notifyHub = withNotifications(cfg.Store)
	if cfg.OIDCValidator != nil {
		cfg.reserved = newReservedNames(cfg.ServicePrincipals)
		cfg.OIDCValidator = &signInGuard{next: cfg.OIDCValidator, names: cfg.reserved, external: cfg.ExternalNamespaces}
	}
	mux, sch, authz, scheduleSvc, hints, err := buildMux(cfg)
	if err != nil {
		return nil, nil, nil, err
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

	addr := fmt.Sprintf("%s:%d", cfg.Bind, cfg.Port)
	mainSrv := &http.Server{
		Addr:         addr,
		Handler:      withRequestMeta(mainHandler),
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  60 * time.Second,
	}
	// Shutdown waits for open requests; end the event streams.
	mainSrv.RegisterOnShutdown(scheduleSvc.Hub().Close)
	mainSrv.RegisterOnShutdown(hints.Close)
	if notifyHub != nil {
		mainSrv.RegisterOnShutdown(notifyHub.Close)
	}

	if cfg.MTLSConfig == nil || cfg.MTLSConfig.Addr == "" {
		return mainSrv, nil, sch, nil
	}

	reloader, err := flowauth.NewMTLSReloader(*cfg.MTLSConfig)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("init mtls listener: %w", err)
	}
	mtlsMW := flowauth.NewMiddleware(flowauth.MiddlewareOptions{
		MTLSOnly:      true,
		MTLSSANSuffix: cfg.MTLSConfig.SANSuffix,
	})
	mtlsSrv := &http.Server{
		Addr:         cfg.MTLSConfig.Addr,
		Handler:      withRequestMeta(publicPathSkip(mtlsMW(authz.denyWithoutPolicy(mux)), mux)),
		TLSConfig:    reloader.TLSConfig(),
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  60 * time.Second,
	}
	mtlsSrv.RegisterOnShutdown(scheduleSvc.Hub().Close)
	mtlsSrv.RegisterOnShutdown(hints.Close)
	if notifyHub != nil {
		mtlsSrv.RegisterOnShutdown(notifyHub.Close)
	}
	return mainSrv, mtlsSrv, sch, nil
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

// hiveReadConfig is the Hive Flow addresses, else the one Pylon discovered; its
// BaseURL is empty without one.
func hiveReadConfig(cfg ServerConfig, pylonHiveURL string) svcclient.Config {
	if cfg.Hive.BaseURL == "" && pylonHiveURL != "" {
		return svcclient.Config{BaseURL: pylonHiveURL, Token: cfg.ServiceToken}
	}
	return cfg.Hive
}

// modelIssueSource returns where Hive's model issues are read: cfg.ModelIssues,
// else the Hive Flow addresses, else the one Pylon discovered; nil without one.
func modelIssueSource(cfg ServerConfig, pylonHiveURL string) domain.ModelIssueSource {
	if cfg.ModelIssues != nil {
		return cfg.ModelIssues
	}
	hiveCfg := hiveReadConfig(cfg, pylonHiveURL)
	if hiveCfg.BaseURL == "" {
		return nil
	}
	c, err := hiveinfra.NewModelIssueClient(hiveCfg)
	if err != nil {
		log.Warn("hive model issues disabled", "err", err)
		return nil
	}
	return c
}
