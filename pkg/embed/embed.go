// SPDX-License-Identifier: Apache-2.0

// Package embed runs Flow inside another Go program, such as a fort that has all
// its services in one process. It serves the same HTTP handler as the flow daemon,
// on the same database schema, but binds no port, reads no flags or environment,
// handles no signals and never ends the process. Several modules can run at once,
// each on a database or schema of its own.
//
//	m, err := embed.Start(ctx, embed.Config{DatabaseDSN: dsn, FortID: id, RequireAuth: true, RequirePolicy: true})
//	if err != nil {
//		return err
//	}
//	srv := &http.Server{Handler: m.Handler()}
//	srv.RegisterOnShutdown(m.CloseStreams)
//	...
//	err = errors.Join(srv.Shutdown(ctx), m.Close(ctx))
package embed

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"sync"
	"time"

	"github.com/Work-Fort/Flow/internal/audit"
	flowauth "github.com/Work-Fort/Flow/internal/auth"
	flowdaemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra"
	combineinfra "github.com/Work-Fort/Flow/internal/infra/combine"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	ghinfra "github.com/Work-Fort/Flow/internal/infra/github"
	hiveinfra "github.com/Work-Fort/Flow/internal/infra/hive"
	"github.com/Work-Fort/Flow/internal/infra/nexusjobs"
	"github.com/Work-Fort/Flow/internal/infra/push"
	"github.com/Work-Fort/Flow/internal/infra/runtime/nexus"
	sharkfininfra "github.com/Work-Fort/Flow/internal/infra/sharkfin"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
	"github.com/Work-Fort/Flow/internal/liveness"
	"github.com/Work-Fort/Flow/internal/media"
	"github.com/Work-Fort/Flow/internal/metrics"
	"github.com/Work-Fort/Flow/internal/nexustrust"
	"github.com/Work-Fort/Flow/internal/notifications"
	"github.com/Work-Fort/Flow/internal/peers"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/scheduler"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// startCleanupTimeout bounds the wait for what a failed Start already began.
const startCleanupTimeout = 10 * time.Second

// Module is a running Flow.
type Module struct {
	log     *slog.Logger
	handler *flowdaemon.Handler
	mtls    http.Handler // nil unless enabled
	metrics *metrics.Metrics
	policy  *policy.Manager

	cancel context.CancelFunc
	loops  sync.WaitGroup
	drains flowdaemon.Drains
	// closers release what was opened, in the order of opening.
	closers []func() error

	closeOnce sync.Once
	closeErr  error
}

// Start opens and migrates the database and starts Flow on it. The background loops
// stop when ctx ends; Close is needed in any case. After an error nothing is left
// running or open.
func Start(ctx context.Context, cfg Config) (*Module, error) {
	cfg, err := cfg.withDefaults()
	if err != nil {
		return nil, fmt.Errorf("flow: invalid config: %w", err)
	}
	m := &Module{log: cfg.Logger.With("module", "flow", "fort_id", cfg.FortID)}
	ctx, m.cancel = context.WithCancel(ctx)
	if err := m.start(ctx, cfg); err != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), startCleanupTimeout)
		defer cancel()
		return nil, errors.Join(fmt.Errorf("flow: %w", err), m.Close(cleanup))
	}
	m.log.Info("flow started", "version", cfg.Version)
	return m, nil
}

func (m *Module) start(ctx context.Context, cfg Config) error {
	store, sink, err := m.openStore(cfg)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := workflow.SeedVocabularies(ctx, store); err != nil {
		return fmt.Errorf("seed vocabularies: %w", err)
	}
	if err := workflow.SeedBuiltinTemplates(ctx, store); err != nil {
		return fmt.Errorf("seed builtin templates: %w", err)
	}
	if cfg.BotKeysDir != "" {
		flowdaemon.SweepOrphanBotKeyFiles(ctx, cfg.BotKeysDir, store)
	}

	health, loops := flowdaemon.NewHealthService(), liveness.New()
	health.RegisterDatabaseCheck(store)
	health.WatchLoops(loops)
	m.metrics = metrics.New(metrics.Config{Version: cfg.Version, Store: store, Loops: loops})

	unifiedPush := push.NewUnifiedPush()
	sc := flowdaemon.ServerConfig{
		Version: cfg.Version, FortID: cfg.FortID, Evaluators: evaluators.New(), Store: store, AuditArchive: sink,
		Health: health, Metrics: m.metrics, Loops: loops, Drains: &m.drains, BackgroundCtx: ctx, Background: &m.loops,
		ServicePrincipals: cfg.ServicePrincipals, RequireAuth: cfg.RequireAuth, RequirePolicy: cfg.RequirePolicy,
		DefaultNotifyChannel: cfg.DefaultNotifyChannel, ProjectChatChannel: cfg.ProjectChatChannel,
		WebhookBaseURL: cfg.WebhookBaseURL, BotKeysDir: cfg.BotKeysDir,
		Push:                      &flowdaemon.PushConfig{UnifiedPush: unifiedPush, Endpoints: unifiedPush},
		GitHubEventsInterval:      cfg.GitHubEventsInterval,
		ScheduleTickInterval:      cfg.ScheduleTickInterval,
		RuleScheduleInterval:      cfg.RuleScheduleInterval,
		StaleSweepInterval:        cfg.StaleSweepInterval,
		ModelIssueInterval:        cfg.ModelIssueInterval,
		AdvisoryInterval:          cfg.AdvisoryInterval,
		MediaSweepInterval:        cfg.MediaSweepInterval,
		WorkerLivenessInterval:    cfg.WorkerLivenessInterval,
		TeardownReconcileInterval: cfg.TeardownReconcileInterval,
		RuntimeSeed: func() (domain.RuntimeSettings, error) {
			return domain.RuntimeSettings{AutoSwitch: domain.AutoSwitchOff, WakeController: cfg.WakeController}, nil
		},
	}
	if err := m.signIn(ctx, cfg, &sc); err != nil {
		return err
	}
	if err := m.loadPolicy(ctx, cfg, store); err != nil {
		return err
	}
	sc.Policy = m.policy
	if sc.Forges, err = forges(cfg); err != nil {
		return err
	}
	if sc.Media, err = mediaConfig(cfg, store); err != nil {
		return err
	}
	if cfg.Nexus != nil {
		if err := useNexus(*cfg.Nexus, &sc); err != nil {
			return fmt.Errorf("nexus: %w", err)
		}
	}
	if err := connectPeers(cfg, &sc); err != nil {
		return err
	}
	if m.handler, err = flowdaemon.NewHandler(sc); err != nil {
		return err
	}
	if cfg.EnableMTLS {
		m.mtls = m.handler.MTLSHandler(cfg.MTLSSANSuffix)
	}
	m.startLoops(ctx, cfg, sc)
	return nil
}

// openStore opens the database and the audit sink. sink says whether there is one.
func (m *Module) openStore(cfg Config) (_ domain.Store, sink bool, err error) {
	store, err := infra.Open(cfg.DatabaseDSN)
	if err != nil {
		return nil, false, fmt.Errorf("open database: %w", err)
	}
	m.closers = append(m.closers, store.Close)
	if cfg.AuditSinkFile != "" {
		target, seq, head, err := audit.OpenFileTarget(cfg.AuditSinkFile)
		if err != nil {
			return nil, false, fmt.Errorf("init audit sink: %w", err)
		}
		chain := audit.NewChainSink(seq, head, target)
		m.closers = append(m.closers, chain.Close)
		store, sink = audit.WrapStore(store, chain), true
	}
	return notifications.WrapStore(store), sink, nil
}

// signIn connects the OIDC issuers.
func (m *Module) signIn(ctx context.Context, cfg Config, sc *flowdaemon.ServerConfig) error {
	if cfg.OIDCIssuer == "" {
		return nil
	}
	mainCfg, extraCfgs, err := cfg.issuers()
	if err != nil {
		return err
	}
	connect := func(c flowauth.OIDCConfig) (*flowauth.OIDCProvider, error) {
		p, err := flowauth.NewOIDCProvider(ctx, c)
		if err != nil {
			return nil, fmt.Errorf("init oidc provider: %w", err)
		}
		m.closers = append(m.closers, func() error { p.Close(); return nil })
		return p, nil
	}
	mainCfg.Loops = sc.Loops
	p, err := connect(mainCfg)
	if err != nil {
		return err
	}
	sc.OIDCValidator, sc.OIDCIssuer = p, p.Issuer()
	if len(extraCfgs) == 0 {
		return nil
	}
	providers := []*flowauth.OIDCProvider{p}
	sc.ExternalIssuers = map[string]flowauth.Namespace{}
	for _, c := range extraCfgs {
		extra, err := connect(c)
		if err != nil {
			return err
		}
		providers = append(providers, extra)
		sc.ExternalNamespaces = append(sc.ExternalNamespaces, *c.Namespace)
		sc.ExternalIssuers[extra.Issuer()] = *c.Namespace
	}
	all, err := flowauth.NewMultiIssuer(providers...)
	if err != nil {
		return err
	}
	sc.OIDCValidator = all
	return nil
}

// loadPolicy reads the policy in the database, after importing the configured one
// if there is none.
func (m *Module) loadPolicy(ctx context.Context, cfg Config, store domain.Store) error {
	mgr, err := policy.NewManager(ctx, store, nil, cfg.BootstrapAdmins)
	if err != nil {
		return fmt.Errorf("load policy: %w", err)
	}
	if !mgr.Configured() {
		switch {
		case cfg.PolicyFile != "":
			err = mgr.SeedFromFile(ctx, cfg.PolicyFile)
		case cfg.PolicyContent != "":
			err = mgr.SeedFromContent(ctx, []byte(cfg.PolicyContent))
		}
		if err != nil {
			return fmt.Errorf("import policy: %w", err)
		}
	}
	if len(cfg.ExtraIssuers) > 0 && mgr.Current() == nil {
		return errors.New("ExtraIssuers need a policy; without one everyone who signs in has full access")
	}
	m.policy = mgr
	return nil
}

func forges(cfg Config) (*domain.ForgeRegistry, error) {
	reg := domain.NewForgeRegistry()
	if cfg.CombineURL != "" {
		ad, err := combineinfra.New(combineinfra.Config{BaseURL: cfg.CombineURL, Token: cfg.ServiceToken, Transport: cfg.HTTPTransport})
		if err != nil {
			return nil, fmt.Errorf("init combine adapter: %w", err)
		}
		reg.Register(ad)
	}
	if cfg.GitHubToken != "" || cfg.GitHubSyncInterval > 0 {
		ad, err := ghinfra.New(ghinfra.Config{APIBaseURL: ghinfra.DefaultAPIBaseURL, Token: cfg.GitHubToken})
		if err != nil {
			return nil, fmt.Errorf("init github adapter: %w", err)
		}
		reg.Register(ad)
	}
	return reg, nil
}

func mediaConfig(cfg Config, db domain.MediaObjectStore) (_ workflow.MediaConfig, err error) {
	var files media.Store
	switch {
	case cfg.MediaS3 != nil:
		c := cfg.MediaS3
		files, err = media.NewS3Store(media.S3Config{
			Endpoint: c.Endpoint, Bucket: c.Bucket, Prefix: cmp.Or(c.Prefix, cfg.FortID), Region: c.Region,
			AccessKey: c.AccessKey, SecretKey: c.SecretKey, CACertPath: c.CACertFile, Direct: c.Direct,
		})
	case cfg.MediaInDatabase:
		files = media.NewDBStore(db)
	case cfg.MediaDir != "":
		files, err = media.NewFSStore(cfg.MediaDir)
	default:
		return workflow.MediaConfig{}, nil
	}
	if err != nil {
		return workflow.MediaConfig{}, fmt.Errorf("init media store: %w", err)
	}
	secret := []byte(cfg.MediaSigningSecret)
	if len(secret) == 0 { // only with a MediaDir
		if secret, err = media.LoadOrCreateSecret(filepath.Join(cfg.MediaDir, ".media-signing.key")); err != nil {
			return workflow.MediaConfig{}, err
		}
	}
	signer, err := media.NewSigner(secret)
	if err != nil {
		return workflow.MediaConfig{}, err
	}
	return workflow.MediaConfig{
		Store: files, Signer: signer, MaxUploadBytes: cfg.MediaMaxUploadBytes, URLTTL: media.DefaultURLTTL,
		Quota: cfg.MediaQuota, UploadsPerMinute: cfg.MediaUploadsPerMinute,
	}, nil
}

// useNexus sets the runtime of workers and the client for jobs.
func useNexus(n Nexus, sc *flowdaemon.ServerConfig) error {
	timeout := uint32(domain.DefaultWorkerTimeoutSeconds)
	switch {
	case n.WorkerTimeout < 0:
		timeout = 0
	case n.WorkerTimeout > 0:
		s := n.WorkerTimeout / time.Second
		if s == 0 || n.WorkerTimeout%time.Second != 0 || int64(s) > int64(^uint32(0)) {
			return fmt.Errorf("the worker timeout %s is not a whole number of seconds, or too long", n.WorkerTimeout)
		}
		timeout = uint32(s)
	}
	sc.WorkerTimeoutSeed = func() (uint32, error) { return timeout, nil }

	var creds []domain.NexusCredential
	if n.Token != "" || n.TokenFile != "" {
		creds = append(creds, domain.NexusCredentialWorkerKey)
	}
	if n.ClientCertFile != "" {
		creds = append(creds, domain.NexusCredentialClientCertificate)
	}
	uses := domain.NexusCredentials{domain.NexusPurposeWorkers: creds, domain.NexusPurposeJobs: creds, domain.NexusPurposeReplay: creds}
	gate := nexustrust.New(uses)
	driver, err := nexus.NewStrict(nexus.Config{
		ServiceToken: n.Token, TokenFile: n.TokenFile,
		ClientCertFile: n.ClientCertFile, ClientKeyFile: n.ClientKeyFile, CACertFile: n.CAFile, Gate: gate,
	})
	if err != nil {
		return err
	}
	jobs, err := nexusjobs.New(nexusjobs.Config{
		Token: n.Token, TokenFile: n.TokenFile, Gate: gate,
		TLS: nexus.TLSConfig{ClientCertFile: n.ClientCertFile, ClientKeyFile: n.ClientKeyFile, CACertFile: n.CAFile},
	})
	if err != nil {
		return err
	}
	seed, err := domain.NexusSettings{
		URLs: n.URLs, DefaultJobsURL: n.JobsURL, VMImage: n.VMImage, Network: n.Network, WorkerShares: n.WorkerShares,
	}.Canonical()
	if err != nil {
		return err
	}
	sc.Runtime, sc.Workers, sc.Nexus = driver, driver, jobs
	sc.WorkerDefaults = workflow.WorkerDefaults{Env: nexus.DefaultWorkerEnv()}
	sc.NexusRuntime = &flowdaemon.NexusRuntime{
		Gate: gate, Live: workflow.NewNexusLive(gate),
		Seed: func() (domain.NexusSettings, error) { return seed, nil },
		Configure: func(s domain.NexusSettings) {
			driver.Configure(s.URLs, s.VMImage)
			jobs.Configure(s)
		},
	}
	return nil
}

// connectPeers connects Hive, Sharkfin, Combine and Pylon.
func connectPeers(cfg Config, sc *flowdaemon.ServerConfig) error {
	hive := svcclient.Config{Name: "hive", BaseURL: cfg.HiveURL, Token: cfg.ServiceToken, Transport: cfg.HTTPTransport}
	if hive.BaseURL != "" {
		waker, err := hiveinfra.NewWakeClient(hive)
		if err != nil {
			return fmt.Errorf("init hive wake client: %w", err)
		}
		specs, err := hiveinfra.NewWakeSpecClient(hive)
		if err != nil {
			return fmt.Errorf("init hive wake spec client: %w", err)
		}
		sc.AgentWaker, sc.AgentWakeSpecs = waker, specs
	}
	p := peers.Config{
		ServiceToken: cfg.ServiceToken, Transport: cfg.HTTPTransport,
		PylonURL: cfg.PylonURL, PylonHive: "hive", PylonSharkfin: "sharkfin", WakeViaPylon: hive.BaseURL == "",
		Hive:    hive,
		Combine: svcclient.Config{BaseURL: cfg.CombineURL, Token: cfg.ServiceToken},
	}
	if cfg.SharkfinURL != "" {
		p.Sharkfin = sharkfininfra.Config{BaseURL: cfg.SharkfinURL, APIKey: cfg.ServiceToken}
	}
	return p.Connect(sc)
}

// startLoops starts the loops that the daemon command runs beside its handler.
func (m *Module) startLoops(ctx context.Context, cfg Config, sc flowdaemon.ServerConfig) {
	if cfg.HealthCheckInterval > 0 {
		m.loops.Go(func() { sc.Health.StartPeriodic(ctx, cfg.HealthCheckInterval) })
	}
	if cfg.AuditRetentionInterval > 0 {
		pruner := audit.NewRetentionPruner(audit.RetentionConfig{Projects: sc.Store, Audit: sc.Store, Interval: cfg.AuditRetentionInterval, Loops: sc.Loops})
		m.loops.Go(func() { pruner.Run(ctx) })
	} else {
		sc.Loops.Add(liveness.AuditRetention, 0, 0)
	}
	if sched := m.handler.Scheduler; sched != nil && cfg.LeaseRenewerInterval >= 0 {
		renewer := scheduler.NewLeaseRenewer(scheduler.RenewerConfig{
			Scheduler: sched, Hive: sched.HiveClient(), Interval: cfg.LeaseRenewerInterval, LeaseTTL: cfg.LeaseTTL, Loops: sc.Loops,
		})
		m.loops.Go(func() { renewer.Run(ctx) })
	}
	if cfg.GitHubSyncInterval > 0 {
		svc := workflow.New(sc.Store, nil, sc.Evaluators).WithForges(sc.Forges).WithMetrics(m.metrics)
		if sc.NexusRuntime != nil {
			svc = svc.WithWorkers(sc.Workers, sc.WorkerDefaults).WithNexusLive(sc.NexusRuntime.Live)
		}
		sync := flowdaemon.NewGitHubReconciler(sc.Store, svc, cfg.GitHubSyncInterval).WithLoops(sc.Loops)
		m.loops.Go(func() { sync.Run(ctx) })
	} else {
		sc.Loops.Add(liveness.GitHubSync, 0, 0)
	}
}

// Name returns "flow", the service's name.
func (m *Module) Name() string { return "flow" }

// Prefix returns "/flow", the path to mount the handlers below.
func (m *Module) Prefix() string { return "/flow" }

// Handler returns everything that Flow serves, as the daemon does on its main
// listener. It expects Flow's paths (/v1/, /mcp, /ui/, /media/, /healthz, ...) at
// the root, so a program that mounts it below a prefix must strip that.
func (m *Module) Handler() http.Handler { return m.handler }

// MTLSHandler returns what Handler does, for callers that sign in with a client
// certificate instead of a token. It is nil unless the configuration enables it. It
// takes only certificates that the TLS listener verified, so that needs the CA of the
// clients and tls.RequireAndVerifyClientCert.
func (m *Module) MTLSHandler() http.Handler { return m.mtls }

// MetricsHandler returns the Prometheus metrics of this module, without
// authentication.
func (m *Module) MetricsHandler() http.Handler { return m.metrics.Handler() }

// ReloadPolicy reads the policy in the database again, after another process
// changed it. After an error the policy stays as it was.
func (m *Module) ReloadPolicy(ctx context.Context) error { return m.policy.Refresh(ctx) }

// CloseStreams ends the open event streams. Register it with
// http.Server.RegisterOnShutdown: Shutdown would wait for them. Close does it too.
func (m *Module) CloseStreams() { m.handler.CloseStreams() }

// Close stops Flow: it ends the loops and the event streams, waits for running work
// such as rule runs until ctx ends, and then closes the OIDC issuers, the audit sink
// and the database, whether or not the work is done. Stop sending requests to the
// handler first. Further calls return the result of the first.
func (m *Module) Close(ctx context.Context) error {
	m.closeOnce.Do(func() { m.closeErr = m.close(ctx) })
	return m.closeErr
}

func (m *Module) close(ctx context.Context) error {
	m.cancel()
	if m.handler != nil {
		m.handler.CloseStreams()
	}
	var errs []error
	// The loops first: they start the work that is drained.
	if !m.waitLoops(ctx) || !m.drains.Wait(ctx) {
		errs = append(errs, fmt.Errorf("flow: background work did not finish in time: %w", context.Cause(ctx)))
	}
	for i := len(m.closers) - 1; i >= 0; i-- {
		if err := m.closers[i](); err != nil {
			errs = append(errs, fmt.Errorf("flow: close: %w", err))
		}
	}
	err := errors.Join(errs...)
	if err != nil {
		m.log.Warn("flow stopped with errors", "err", err)
	} else {
		m.log.Info("flow stopped")
	}
	return err
}

// waitLoops reports whether all loops ended before ctx did.
func (m *Module) waitLoops(ctx context.Context) bool {
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.loops.Wait()
	}()
	select {
	case <-done:
		return true
	case <-ctx.Done():
		return false
	}
}
