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

// StartAgent starts agentID's persistent container, or creates it from spec
// when it has none. A nil spec only starts an existing container. Refusals
// (no container and no spec, no usable agent provider, an invalid spec) are
// results with WakeStatusNotWakeable, not errors. The call never asks Hive to
// wake the agent, so Hive may call it from its own wake.
func (s *Service) StartAgent(ctx context.Context, agentID string, spec *domain.AgentWakeSpec) (domain.WakeAgentResult, error) {
	rt := s.agentRuntime()
	if rt == nil {
		return domain.WakeAgentResult{}, ErrNoAgentRuntime
	}
	res, err := rt.WakeAgent(ctx, domain.WakeAgentRequest{AgentID: agentID})
	if err != nil || res.Status != domain.WakeStatusNotWakeable {
		return res, err
	}
	notWakeable := func(reason string) (domain.WakeAgentResult, error) {
		return domain.WakeAgentResult{Status: domain.WakeStatusNotWakeable, AgentID: agentID, Error: reason}, nil
	}
	if spec == nil {
		return notWakeable(noWakeSpec)
	}
	cs, err := s.agentContainerSpec(ctx, agentID, spec)
	var unusable unusableProviderError
	switch {
	case errors.As(err, &unusable), errors.Is(err, domain.ErrValidation):
		return notWakeable(err.Error())
	case err != nil:
		return domain.WakeAgentResult{}, err
	}
	res, err = rt.CreateAgent(ctx, cs)
	switch {
	case errors.Is(err, domain.ErrValidation):
		return notWakeable(err.Error())
	case errors.Is(err, domain.ErrInvalidState):
		// The name belongs to a container that is not the agent's.
		return notWakeable("container name " + agentContainerPrefix + agentID + " is in use by another container")
	case err != nil:
		return domain.WakeAgentResult{}, err
	}
	log.Info("persistent agent container created", "agent", agentID, "container", res.NexusVMID, "image", cs.Image, "agent_provider", cs.AgentProvider)
	return res, nil
}

// StopAgent stops agentID's persistent container and keeps it. Stopping an
// agent that is stopped or has no container succeeds.
func (s *Service) StopAgent(ctx context.Context, agentID string) error {
	rt := s.agentRuntime()
	if rt == nil {
		return ErrNoAgentRuntime
	}
	return rt.StopAgent(ctx, agentID)
}

// agentContainerSpec builds an agent's container from its wake spec with what
// a worker gets: the default agent provider's settings and secrets, the
// company network settings, the daemon's worker env and sizing.
func (s *Service) agentContainerSpec(ctx context.Context, agentID string, ws *domain.AgentWakeSpec) (domain.AgentContainerSpec, error) {
	d := s.workers.defaults
	env := DefaultWorkerEnv()
	maps.Copy(env, d.Env)
	image := d.Image
	var files []domain.WorkerSecret
	var provider *domain.AgentProvider
	if s.workersNeedProvider() {
		p, err := s.findAgentProvider(ctx, "")
		if err != nil {
			return domain.AgentContainerSpec{}, err
		}
		switch p.Status {
		case domain.AgentProviderKeyRejected:
			return domain.AgentContainerSpec{}, &rejectedKeyError{name: p.Name}
		case domain.AgentProviderSignInRequired:
			return domain.AgentContainerSpec{}, &signInRequiredError{name: p.Name}
		}
		provider = p
		var settings map[string]string
		settings, files = providerEnv(p)
		if !p.Kind.IsSignIn() {
			image = d.AgentProviders.APIImage
		}
		delete(env, envACPMode)
		maps.Copy(env, settings)
	}
	for k, v := range ws.Env {
		if agentEnvAllowed(k) {
			env[k] = v
		} else {
			log.Warn("wake spec env variable ignored: Flow sets it", "agent", agentID, "name", k)
		}
	}
	if provider != nil && provider.Kind.IsSignIn() {
		stripSignInEnv(env, provider)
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
	network, err := s.withNetwork(ctx, domain.WorkerSpec{Env: env, Secrets: files})
	if err != nil {
		return domain.AgentContainerSpec{}, err
	}
	shares := make([]string, 0, len(ws.Shares))
	for _, sh := range ws.Shares {
		if sh = strings.TrimSpace(sh); sh != "" {
			shares = append(shares, sh)
		}
	}
	cs := domain.AgentContainerSpec{
		AgentID:         agentID,
		Principal:       cmp.Or(strings.TrimSpace(ws.RunsAs), agentID),
		Image:           image,
		Env:             network.Env,
		Secrets:         network.Secrets,
		HostGateway:     provider != nil,
		NetworkID:       d.NetworkID,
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
	return cs, nil
}

// agentEnvAllowed reports whether a wake spec may set the env variable name.
// Whoever writes a wake spec may be another agent, so it must not choose where
// Flow's secrets go: the service addresses that keys and git credentials are
// sent to, the key and secret files, the agent provider's address and auth,
// and the work item variables of workers.
func agentEnvAllowed(name string) bool {
	if slices.Contains(workerServiceVars, name) || slices.Contains(domain.SignInStrippedEnv, name) {
		return false
	}
	for _, p := range []string{"GIT_CONFIG_", "ADJUTANT_NATIVE_", "ADJUTANT_ANTHROPIC_", "FLOW_WORK_ITEM_", "FLOW_INSTANCE_"} {
		if strings.HasPrefix(name, p) {
			return false
		}
	}
	return name != "" && !strings.HasSuffix(name, "_TOKEN_FILE") && name != "ADJUTANT_PROVIDER" &&
		name != proxyFileVar && name != extraCAVar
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
// returns. specs may be nil; then only existing containers are started.
func (s *Service) LocalAgentWaker(specs domain.AgentWakeSpecSource) domain.AgentWaker {
	return &localAgentWaker{s: s, specs: specs}
}

type localAgentWaker struct {
	s     *Service
	specs domain.AgentWakeSpecSource
}

// WakeAgent implements domain.AgentWaker. The wake spec is only fetched when
// the agent has no container.
func (w *localAgentWaker) WakeAgent(ctx context.Context, req domain.WakeAgentRequest) (domain.WakeAgentResult, error) {
	res, err := w.s.StartAgent(ctx, req.AgentID, nil)
	if err != nil || res.Status != domain.WakeStatusNotWakeable || res.Error != noWakeSpec || w.specs == nil {
		return res, err
	}
	spec, err := w.specs.GetAgentWakeSpec(ctx, req.AgentID)
	if err != nil {
		return domain.WakeAgentResult{}, fmt.Errorf("get wake spec of %s: %w", req.AgentID, err)
	}
	if spec == nil {
		return res, nil
	}
	return w.s.StartAgent(ctx, req.AgentID, spec)
}
