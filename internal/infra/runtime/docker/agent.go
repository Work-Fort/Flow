// SPDX-License-Identifier: Apache-2.0
package docker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"
	"unicode"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Compile-time check: in local mode the Driver runs persistent agents.
var _ domain.AgentRuntime = (*Driver)(nil)

// Where a persistent agent's volumes are mounted. The state volume takes the
// workers' workspace mount.
const (
	agentSecretsMount = "/mnt/secrets"
	agentSharesRoot   = "/mnt/shares"
)

// agentRestartPolicies are the engine's restart policies.
var agentRestartPolicies = []string{"no", "always", "unless-stopped", "on-failure"}

// agentContainerName is the container of a persistent agent.
func agentContainerName(agentID string) string { return agentContainerPrefix + agentID }

// agentSessionPrefix starts the names of an agent's isolated sign-in volumes.
// Unlike a worker's, they stay with the agent.
func agentSessionPrefix(agentID string) string { return agentContainerPrefix + agentID + "-session" }

// checkAgentSpec refuses specs that could name or mount something unexpected.
func checkAgentSpec(spec domain.AgentContainerSpec) error {
	if !workItemIDRe.MatchString(spec.AgentID) {
		return fmt.Errorf("agent ID %q is not a valid container name: %w", spec.AgentID, domain.ErrValidation)
	}
	if spec.Principal == "" || strings.ContainsFunc(spec.Principal, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }) {
		return fmt.Errorf("invalid agent principal %q: %w", spec.Principal, domain.ErrValidation)
	}
	if strings.TrimSpace(spec.Image) == "" {
		return fmt.Errorf("no agent image: %w", domain.ErrValidation)
	}
	if err := spec.WorkerSizing.Validate(); err != nil {
		return err
	}
	for _, f := range spec.Secrets {
		if err := checkSecretPath(f.Path); err != nil {
			return err
		}
	}
	if err := checkSignIn(spec.SignIn); err != nil {
		return err
	}
	if !workItemIDRe.MatchString(spec.StateVolume) {
		return fmt.Errorf("invalid state volume %q: %w", spec.StateVolume, domain.ErrValidation)
	}
	if spec.SecretsVolume != "" && (!workItemIDRe.MatchString(spec.SecretsVolume) || spec.SecretsVolume == spec.StateVolume) {
		return fmt.Errorf("invalid secrets volume %q: %w", spec.SecretsVolume, domain.ErrValidation)
	}
	seen := map[string]bool{}
	for _, s := range spec.Shares {
		if !workItemIDRe.MatchString(s) || seen[s] || s == spec.StateVolume || s == spec.SecretsVolume {
			return fmt.Errorf("invalid or duplicate share %q: %w", s, domain.ErrValidation)
		}
		seen[s] = true
	}
	if !slices.Contains(agentRestartPolicies, spec.RestartPolicy) {
		return fmt.Errorf("invalid restart policy %q (want one of %s): %w", spec.RestartPolicy, strings.Join(agentRestartPolicies, ", "), domain.ErrValidation)
	}
	return nil
}

// CreateAgent implements domain.AgentRuntime. It creates workfort-agent-<id>
// with the agent's volumes and freshly minted keys, labelled
// dev.workfort.agent=<id> and never dev.workfort.wi, and starts it. An existing
// container of the agent is started instead. Anything the call created, other
// than volumes, is rolled back on failure. The worker cap does not apply.
func (d *Driver) CreateAgent(ctx context.Context, spec domain.AgentContainerSpec) (domain.WakeAgentResult, error) {
	if err := checkAgentSpec(spec); err != nil {
		return domain.WakeAgentResult{}, err
	}
	// One create at a time, so that two wakes cannot race for the name.
	select {
	case d.spawning <- struct{}{}:
		defer func() { <-d.spawning }()
	case <-ctx.Done():
		return domain.WakeAgentResult{}, ctx.Err()
	}
	if res, err := d.WakeAgent(ctx, domain.WakeAgentRequest{AgentID: spec.AgentID}); err != nil || res.Status != domain.WakeStatusNotWakeable {
		return res, err
	}
	if spec.RootSize != "" || spec.IdleTimeoutSec > 0 || spec.MaxDurationSec > 0 {
		log.Warn("local agent runtime does not enforce root_size, max_idle_minutes or max_duration_minutes", "agent", spec.AgentID)
	}
	// Best effort, as for workers: a service may not know the identity yet.
	if err := d.revokeKeysOf(ctx, spec.Principal); err != nil {
		log.Debug("revoke stale agent keys before create", "agent", spec.AgentID, "err", err)
	}
	id, err := d.launchAgent(ctx, spec)
	if err != nil {
		return domain.WakeAgentResult{}, err
	}
	return domain.WakeAgentResult{Status: domain.WakeStatusWaking, AgentID: spec.AgentID, NexusVMID: id}, nil
}

// launchAgent creates and starts the agent's container, undoing its own steps
// on failure. Volumes stay: they hold the agent's state.
func (d *Driver) launchAgent(ctx context.Context, spec domain.AgentContainerSpec) (_ string, err error) {
	name := agentContainerName(spec.AgentID)
	var undo []func(context.Context) error
	defer func() {
		if err == nil {
			return
		}
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
		defer cancel()
		for _, fn := range slices.Backward(undo) {
			if uerr := fn(cctx); uerr != nil {
				err = fmt.Errorf("%w (rollback also failed: %v)", err, uerr)
			}
		}
	}()

	var modelCredentials []byte
	if f := d.cfg.ModelCredentialsFile; f != "" {
		if modelCredentials, err = os.ReadFile(f); err != nil {
			return "", fmt.Errorf("read model credentials: %w", err)
		}
	}
	uid, gid, err := d.imageUser(ctx, spec.Image)
	if err != nil {
		return "", err
	}

	labels := map[string]string{labelLocal: "1", labelAgent: spec.AgentID}
	if err = d.createVolume(ctx, spec.StateVolume, labels); err != nil {
		return "", err
	}
	mounts := []mount{{Type: "volume", Source: spec.StateVolume, Target: workspaceMount}}
	if d.cfg.ToolsVolume != "" {
		mounts = append(mounts, mount{Type: "volume", Source: d.cfg.ToolsVolume, Target: d.cfg.ToolsMount, ReadOnly: true})
	}
	if spec.SecretsVolume != "" {
		if err = d.createVolume(ctx, spec.SecretsVolume, labels); err != nil {
			return "", err
		}
		mounts = append(mounts, mount{Type: "volume", Source: spec.SecretsVolume, Target: agentSecretsMount, ReadOnly: spec.SecretsReadOnly})
	}
	for _, s := range spec.Shares {
		if err = d.createVolume(ctx, s, map[string]string{labelLocal: "1"}); err != nil {
			return "", err
		}
		mounts = append(mounts, mount{Type: "volume", Source: s, Target: path.Join(agentSharesRoot, s)})
	}
	var ownedDirs []string
	if si := spec.SignIn; si != nil {
		if err = d.createVolume(ctx, si.Volume, signInVolumeLabels(spec.AgentProviderID)); err != nil {
			return "", fmt.Errorf("sign-in volume: %w", err)
		}
		siMounts, isolated, dirs := signInMounts(si, agentSessionPrefix(spec.AgentID))
		sessionLabels := map[string]string{labelLocal: "1", labelAgent: spec.AgentID, labelSession: "1"}
		for _, v := range isolated {
			if err = d.createVolume(ctx, v, sessionLabels); err != nil {
				return "", fmt.Errorf("session volume: %w", err)
			}
		}
		mounts, ownedDirs = append(mounts, siMounts...), dirs
	}

	base := domain.WorkerSpec{HostGateway: spec.HostGateway, NetworkID: spec.NetworkID, WorkerSizing: spec.WorkerSizing}
	body := d.baseBody(base, spec.Image, d.workerEnv(spec.Env), mounts, labels)
	body.HostConfig.RestartPolicy = &restartPolicy{Name: spec.RestartPolicy}

	undo = append(undo, func(ctx context.Context) error { return d.forceRemove(ctx, name) })
	id, err := d.createContainer(ctx, name, body)
	if err != nil {
		return "", fmt.Errorf("create agent container from %s: %w", spec.Image, err)
	}

	undo = append(undo, func(ctx context.Context) error { return d.revokeKeysOf(ctx, spec.Principal) })
	secrets, err := d.mintKeysFor(ctx, spec.Principal, agentRuntime(spec.AgentProvider, spec.SignIn))
	if err != nil {
		return "", err
	}
	if modelCredentials != nil {
		secrets = append(secrets, secretFile{path: d.cfg.ModelCredentialsPath, data: modelCredentials})
	}
	for _, f := range spec.Secrets {
		secrets = append(secrets, secretFile{path: f.Path, data: []byte(f.Data.Reveal())})
	}
	if err = d.startContainer(ctx, id, secrets, ownedDirs, uid, gid); err != nil {
		return "", err
	}
	return id, nil
}

// StopAgent implements domain.AgentRuntime. The container, its keys and its
// volumes stay, so the next wake starts it as it was.
func (d *Driver) StopAgent(ctx context.Context, agentID string) error {
	if !workItemIDRe.MatchString(agentID) {
		return nil // no container can have this name
	}
	c, err := d.findAgentContainer(ctx, agentID)
	if err != nil || c == nil {
		return err
	}
	if err := d.stopContainer(ctx, c.ID); err != nil && !errors.Is(err, domain.ErrNotFound) {
		return fmt.Errorf("stop agent container %s: %w", c.ID, err)
	}
	return nil
}
