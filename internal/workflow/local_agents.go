// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// DefaultAgentRestartPolicy restarts a persistent agent until it is stopped.
const DefaultAgentRestartPolicy = "unless-stopped"

// noWakeSpec explains why an agent without container and wake spec cannot be
// woken.
const noWakeSpec = "no wake spec"

// ErrNoAgentRuntime means that Flow does not run persistent agents: it is not
// in local mode.
var ErrNoAgentRuntime = fmt.Errorf("%w: persistent agents are only run in local mode", domain.ErrInvalidState)

// agentRuntime returns the runtime of persistent agents, or nil outside local
// mode.
func (s *Service) agentRuntime() domain.AgentRuntime {
	if s.workers == nil || s.agentProviderConfig() == nil {
		return nil
	}
	rt, _ := s.workers.launcher.(domain.AgentRuntime)
	return rt
}

// RunsAgents reports whether Flow runs persistent agents (local mode).
func (s *Service) RunsAgents() bool { return s.agentRuntime() != nil }

// HasAgentContainer reports whether agentID has a persistent agent's container,
// running or stopped.
func (s *Service) HasAgentContainer(ctx context.Context, agentID string) (bool, error) {
	rt := s.agentRuntime()
	if rt == nil {
		return false, ErrNoAgentRuntime
	}
	state, err := rt.AgentContainerState(ctx, agentID)
	return err == nil && (state == domain.AgentContainerRunning || state == domain.AgentContainerStopped), err
}

// accountsUnknownError means that Hive could not say which account an agent
// with a stopped container should use now.
type accountsUnknownError struct{ err error }

func (e *accountsUnknownError) Error() string { return e.err.Error() }
func (e *accountsUnknownError) Unwrap() error { return e.err }

// StartAgent starts agentID's persistent container, or creates it from spec
// when it has none or a stopped one that is outdated: created from another
// image, account, provider or spec. A running one is left alone. A nil spec only
// starts an existing container, as it is. Refusals
// (no container and no spec, no usable agent provider, an invalid spec) are
// results with WakeStatusNotWakeable, not errors. The call never asks Hive to
// wake the agent, so Hive may call it from its own wake.
func (s *Service) StartAgent(ctx context.Context, agentID string, spec *domain.AgentWakeSpec) (domain.WakeAgentResult, error) {
	return s.startAgent(ctx, agentID, func(context.Context) (*domain.AgentWakeSpec, error) { return spec, nil })
}

// startAgent is StartAgent with a spec that is only asked for when the agent has
// no running container.
func (s *Service) startAgent(ctx context.Context, agentID string, getSpec func(context.Context) (*domain.AgentWakeSpec, error)) (domain.WakeAgentResult, error) {
	rt := s.agentRuntime()
	if rt == nil {
		return domain.WakeAgentResult{}, ErrNoAgentRuntime
	}
	if reason, held := s.AgentHeld(ctx, agentID); held {
		return domain.WakeAgentResult{Status: domain.WakeStatusHeld, AgentID: agentID, Error: reason}, nil
	}
	state, err := rt.AgentContainerState(ctx, agentID)
	if err != nil {
		return domain.WakeAgentResult{}, err
	}
	asItIs := func() (domain.WakeAgentResult, error) {
		return rt.WakeAgent(ctx, domain.WakeAgentRequest{AgentID: agentID})
	}
	if state == domain.AgentContainerRunning {
		return asItIs()
	}
	stopped := state == domain.AgentContainerStopped
	notWakeable := func(reason string) (domain.WakeAgentResult, error) {
		return domain.WakeAgentResult{Status: domain.WakeStatusNotWakeable, AgentID: agentID, Error: reason}, nil
	}
	// When Hive cannot be asked, an agent that has a container still starts.
	spec, err := getSpec(ctx)
	switch {
	case err != nil && stopped:
		log.Warn("agent started without checking whether its container is outdated: no wake spec from Hive", "agent", agentID, "err", err)
		return asItIs()
	case err != nil:
		return domain.WakeAgentResult{}, err
	case spec == nil && stopped:
		return asItIs()
	case spec == nil:
		return notWakeable(noWakeSpec)
	}
	res, err := s.createAgent(ctx, rt, agentID, spec, stopped)
	var unusable unusableProviderError
	var unknown *accountsUnknownError
	switch {
	case errors.As(err, &unknown):
		log.Warn("agent started without checking whether its container is outdated: no accounts from Hive", "agent", agentID, "err", err)
		return asItIs()
	case errors.As(err, &unusable), errors.Is(err, domain.ErrValidation):
		return notWakeable(err.Error())
	case errors.Is(err, domain.ErrInvalidState):
		// The name belongs to a container that is not the agent's.
		return notWakeable("container name " + agentContainerPrefix + agentID + " is in use by another container")
	case err != nil:
		return domain.WakeAgentResult{}, err
	}
	log.Info("persistent agent container started", "agent", agentID, "container", res.NexusVMID)
	return res, nil
}

// createAgent creates an agent's container with an account from Hive or Flow's
// default agent provider. stopped says that the agent has a stopped container,
// which is started instead if it is not outdated.
func (s *Service) createAgent(ctx context.Context, rt domain.AgentRuntime, agentID string, ws *domain.AgentWakeSpec, stopped bool) (domain.WakeAgentResult, error) {
	if al := s.accountLauncher(); al != nil {
		// Checked before any key is minted. Its image is never started.
		base, err := s.agentContainerSpec(ctx, agentID, ws, nil, nil)
		if err != nil {
			return domain.WakeAgentResult{}, err
		}
		res, err := al.CreateAgentWithAccount(ctx, base, func(ctx context.Context) ([]domain.AgentContainerSpec, error) {
			return s.agentChoices(ctx, agentID, ws, stopped)
		})
		var signIn *domain.AccountSignInError
		if errors.As(err, &signIn) {
			return res, accountSignInError{signIn}
		}
		return res, err
	}
	if err := checkRunsAs(agentID, ws); err != nil {
		return domain.WakeAgentResult{}, err
	}
	var p *domain.AgentProvider
	if s.workersNeedProvider() {
		var err error
		if p, err = s.defaultAgentProvider(ctx); err != nil {
			return domain.WakeAgentResult{}, err
		}
	}
	cs, err := s.agentContainerSpec(ctx, agentID, ws, p, nil)
	if err != nil {
		return domain.WakeAgentResult{}, err
	}
	return rt.CreateAgent(ctx, cs)
}

// defaultAgentProvider returns the default provider if it can be used.
func (s *Service) defaultAgentProvider(ctx context.Context) (*domain.AgentProvider, error) {
	p, err := s.findAgentProvider(ctx, "")
	if err != nil {
		return nil, err
	}
	return p, usable(p)
}

// checkRunsAs refuses another identity than the agent's own. Flow mints service
// keys for the agent and first revokes its old ones, so another identity would
// be taken over.
func checkRunsAs(agentID string, ws *domain.AgentWakeSpec) error {
	if r := strings.TrimSpace(ws.RunsAs); r != "" && r != agentID {
		return fmt.Errorf("%w: runs_as %q is not the agent's own ID", domain.ErrValidation, r)
	}
	return nil
}

// StopAgent stops agentID's persistent container and keeps it. Stopping an
// agent that is stopped or has no container succeeds; wasRunning is then false.
func (s *Service) StopAgent(ctx context.Context, agentID string) (wasRunning bool, err error) {
	rt := s.agentRuntime()
	if rt == nil {
		return false, ErrNoAgentRuntime
	}
	return rt.StopAgent(ctx, agentID)
}

// agentContainerSpec builds an agent's container from its wake spec with what
// a worker gets: the settings and secrets of provider or account, of which at
// most one is set, the company network settings, the daemon's worker env and
// sizing.
func (s *Service) agentContainerSpec(ctx context.Context, agentID string, ws *domain.AgentWakeSpec, provider *domain.AgentProvider, account *domain.RoutingCandidate) (domain.AgentContainerSpec, error) {
	if err := checkRunsAs(agentID, ws); err != nil {
		return domain.AgentContainerSpec{}, err
	}
	d := s.workerDefaults()
	env := DefaultWorkerEnv()
	maps.Copy(env, d.Env)
	image := d.Image
	var files []domain.WorkerSecret
	switch {
	case provider != nil:
		var settings map[string]string
		settings, files = providerEnv(provider)
		if !provider.Kind.IsSignIn() {
			image = d.AgentProviders.APIImage
		}
		delete(env, envACPMode)
		maps.Copy(env, settings)
	case account != nil:
		kind := candidateKind(*account)
		if image = s.accountImage(runtimeInstanceConfig{}, kind); image == "" {
			return domain.AgentContainerSpec{}, errNoAccountImage(kind)
		}
	}
	for k, v := range ws.Env {
		if agentEnvAllowed(k) {
			env[k] = v
		} else {
			log.Warn("wake spec env variable ignored: not allowed in a wake spec", "agent", agentID, "name", k)
		}
	}
	if provider != nil && provider.Kind.IsSignIn() {
		stripSignInEnv(env, provider)
	}
	if account != nil {
		env = accountEnv(env, *account)
	}
	// Set after the wake spec's env, which cannot change it.
	env[EnvHoldTarget] = domain.AgentHoldTarget(agentID)
	for _, k := range reservedRunEnv { // an agent is no worker run, whatever the daemon's worker env says
		delete(env, k)
	}
	if provider == nil && account == nil && s.workersNeedProvider() { // not chosen yet
		image = cmp.Or(image, d.AgentProviders.APIImage)
	}
	if image == "" {
		return domain.AgentContainerSpec{}, fmt.Errorf("%w: no agent image configured", domain.ErrValidation)
	}

	sizing := d.WorkerSizing.Override(domain.WorkerSizing{
		Cores:          ws.Cores,
		MemoryGiB:      ws.MemoryGiB,
		IdleTimeoutSec: ws.MaxIdleMinutes * 60,
		MaxDurationSec: ws.MaxDurationMinutes * 60,
	})
	if err := sizing.Validate(); err != nil {
		return domain.AgentContainerSpec{}, err
	}
	settings, err := s.store.GetAgentNetwork(ctx)
	if err != nil {
		return domain.AgentContainerSpec{}, err
	}
	network := deliverNetwork(domain.WorkerSpec{Env: env, Secrets: files}, settings)
	shares := make([]string, 0, len(ws.Shares))
	for _, sh := range ws.Shares {
		if sh = strings.TrimSpace(sh); sh != "" {
			shares = append(shares, sh)
		}
	}
	cs := domain.AgentContainerSpec{
		AgentID:         agentID,
		Image:           image,
		Env:             network.Env,
		Secrets:         network.Secrets,
		HostGateway:     provider != nil || account != nil,
		NetworkID:       d.NetworkID,
		NetworkSettings: settings.Fingerprint(),
		StateVolume:     cmp.Or(strings.TrimSpace(ws.StateDrive), agentContainerPrefix+agentID+"-state"),
		SecretsVolume:   strings.TrimSpace(ws.SecretsDrive),
		SecretsReadOnly: ws.SecretsDriveReadOnly,
		Shares:          shares,
		RestartPolicy:   agentRestartPolicy(agentID, ws.RestartPolicy),
		WorkerSizing:    sizing,
	}
	if provider != nil {
		cs.AgentProvider, cs.AgentProviderID, cs.AgentProviderGeneration = provider.Name, provider.ID, provider.Generation
		cs.SignIn = signInWorker(provider, true)
	}
	if account != nil {
		cs.Account = workerAccount(*account, nil)
	}
	return cs, nil
}

// Env variables that a wake spec may not set, in upper case. Whoever writes a
// wake spec may be another agent, so it must not choose
//   - where Flow's secrets go: the service addresses that keys and git
//     credentials are sent to, the key and secret files, the address and auth
//     of the agent provider or account, and any proxy on the way;
//   - where the runner keeps its data and its copy of the agent's sign-in, which
//     must not be a share;
//   - which certificates are trusted;
//   - what is executed: the search path, the loader, interpreter and shell
//     start-up, and the programs that git and adjutant run;
//   - who the agent is, or the work item and run variables of workers.
var (
	agentEnvDenied = slices.Concat(workerServiceVars, domain.SignInStrippedEnv, reservedRunEnv, []string{
		"ADJUTANT_PROVIDER", "ADJUTANT_AGENT_NAME", envDispatchProfile, envAllotAccount, proxyFileVar, extraCAVar,
		"ADJUTANT_STATE_DIR", "ADJUTANT_CLAUDE_CONFIG_DIR", "ADJUTANT_GEMINI_DIR", "ADJUTANT_COPILOT_CONFIG_DIR",
		"NODE_EXTRA_CA_CERTS", "NODE_TLS_REJECT_UNAUTHORIZED",
		"PATH", "NODE_OPTIONS", "NODE_PATH", "BASH_ENV", "ENV", "PYTHONPATH", "PYTHONSTARTUP", "PYTHONHOME",
		"GIT_EXEC_PATH", "GIT_ASKPASS", "GIT_EDITOR", "GIT_PAGER", "GIT_EXTERNAL_DIFF", "GIT_PROXY_COMMAND",
	})
	agentEnvDeniedPrefixes = []string{
		"GIT_CONFIG_", "GIT_SSH", "GIT_SSL_", "ADJUTANT_NATIVE_", "ADJUTANT_ANTHROPIC_", "ADJUTANT_AUTH_",
		"FLOW_WORK_ITEM_", "FLOW_INSTANCE_", "SSL_CERT_", "LD_",
	}
	agentEnvDeniedSuffixes = []string{"_TOKEN_FILE", "_PROXY", "_CA_CERT", "_CA_BUNDLE", "_BASE_URL"}
)

// agentEnvAllowed reports whether a wake spec may set the env variable name.
// Case is ignored, because the proxy variables work in either.
func agentEnvAllowed(name string) bool {
	n := strings.ToUpper(name)
	return n != "" && !slices.Contains(agentEnvDenied, n) &&
		!slices.ContainsFunc(agentEnvDeniedPrefixes, func(p string) bool { return strings.HasPrefix(n, p) }) &&
		!slices.ContainsFunc(agentEnvDeniedSuffixes, func(p string) bool { return strings.HasSuffix(n, p) }) &&
		!(strings.HasPrefix(n, "ADJUTANT_") && strings.HasSuffix(n, "_BIN")) &&
		// "A=B" as a name would set A.
		!strings.ContainsAny(n, "=\x00")
}

// agentContainerPrefix starts the names of persistent agent containers and of
// their default state volumes.
const agentContainerPrefix = "workfort-agent-"

// agentRestartPolicy maps a wake spec's restart policy to the engine's. An
// unknown one becomes the default.
func agentRestartPolicy(agentID, p string) string {
	switch v := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(p)), "_", "-"); v {
	case "":
		return DefaultAgentRestartPolicy
	case "no", "never":
		return "no"
	case "always", "unless-stopped", "on-failure":
		return v
	default:
		log.Warn("unknown restart policy in wake spec; using the default", "agent", agentID, "restart_policy", p, "default", DefaultAgentRestartPolicy)
		return DefaultAgentRestartPolicy
	}
}

// LocalAgentWaker returns the waker of persistent agents in local mode: it
// starts an agent's container, or creates it from the wake spec that specs
// returns if there is none or an outdated one. specs may be nil; then only
// existing containers are started.
func (s *Service) LocalAgentWaker(specs domain.AgentWakeSpecSource) domain.AgentWaker {
	return &localAgentWaker{s: s, specs: specs}
}

type localAgentWaker struct {
	s     *Service
	specs domain.AgentWakeSpecSource
}

// WakeAgent implements domain.AgentWaker. The wake spec is only fetched when
// the agent has no running container.
func (w *localAgentWaker) WakeAgent(ctx context.Context, req domain.WakeAgentRequest) (domain.WakeAgentResult, error) {
	return w.s.startAgent(ctx, req.AgentID, func(ctx context.Context) (*domain.AgentWakeSpec, error) {
		if w.specs == nil {
			return nil, nil
		}
		spec, err := w.specs.GetAgentWakeSpec(ctx, req.AgentID)
		if err != nil {
			return nil, fmt.Errorf("get wake spec of %s: %w", req.AgentID, err)
		}
		return spec, nil
	})
}
