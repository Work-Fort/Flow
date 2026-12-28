// SPDX-License-Identifier: Apache-2.0
package docker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"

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

// labelShare marks the volumes that persistent agents may share. labelLocal is
// not enough: sign-in and workspace volumes have it too.
const labelShare = "dev.workfort.share"

// reservedVolumePrefix starts the names of the volumes of Local WorkFort:
// workspaces, sign-ins, sessions, tools and the agents' default volumes.
const reservedVolumePrefix = "workfort-"

// agentRestartPolicies are the engine's restart policies.
var agentRestartPolicies = []string{"no", "always", "unless-stopped", "on-failure"}

// agentContainerName is the container of a persistent agent.
func agentContainerName(agentID string) string { return agentContainerPrefix + agentID }

// agentSessionPrefix starts the names of an agent's isolated sign-in volumes.
// Unlike a worker's, they stay with the agent.
func agentSessionPrefix(agentID string) string { return agentContainerPrefix + agentID + "-session" }

// checkAgentSpec refuses specs that could name or mount something unexpected.
func (d *Driver) checkAgentSpec(spec domain.AgentContainerSpec) error {
	if !workItemIDRe.MatchString(spec.AgentID) {
		return fmt.Errorf("agent ID %q is not a valid container name: %w", spec.AgentID, domain.ErrValidation)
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
	if err := d.checkAccount(spec.Account); err != nil {
		return err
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
// container of the agent is started instead, unless it is stopped and was
// created from something else: then it is replaced. Anything the call created,
// other than volumes, is rolled back on failure. The worker cap does not apply.
func (d *Driver) CreateAgent(ctx context.Context, spec domain.AgentContainerSpec) (domain.WakeAgentResult, error) {
	choose := func(context.Context) ([]domain.AgentContainerSpec, error) {
		return []domain.AgentContainerSpec{spec}, nil
	}
	return d.createAgent(ctx, spec, choose, func(ctx context.Context, _ agentChooser) (string, error) { return d.launchAgent(ctx, spec, nil) })
}

// createAgent starts the existing container of spec's agent if it is running or
// up to date, or else prepares the agent's volumes, removes the outdated
// container and calls launch. choose is what launch gets, or what it answered if
// it was needed to look at the existing container. That is before any key is
// minted, but the agent still has the existing container's.
func (d *Driver) createAgent(ctx context.Context, spec domain.AgentContainerSpec, choose agentChooser, launch func(context.Context, agentChooser) (string, error)) (domain.WakeAgentResult, error) {
	if err := d.checkAgentSpec(spec); err != nil {
		return domain.WakeAgentResult{}, err
	}
	// One create at a time, so that two wakes cannot race for the name.
	select {
	case d.spawning <- struct{}{}:
		defer func() { <-d.spawning }()
	case <-ctx.Done():
		return domain.WakeAgentResult{}, ctx.Err()
	}
	old, err := d.findAgentContainer(ctx, spec.AgentID)
	if err != nil {
		return domain.WakeAgentResult{}, err
	}
	var next []domain.AgentContainerSpec
	if old != nil {
		current := old.State.Running || !old.flowAgent(spec.AgentID)
		if !current {
			specs, err := choose(ctx)
			if err != nil {
				return domain.WakeAgentResult{}, err
			}
			if next, current, err = d.nextAgentSpecs(ctx, old, spec, specs); err != nil {
				return domain.WakeAgentResult{}, err
			}
		}
		if current {
			return d.WakeAgent(ctx, domain.WakeAgentRequest{AgentID: spec.AgentID})
		}
		choose = func(context.Context) ([]domain.AgentContainerSpec, error) { return next, nil }
	}
	if spec.RootSize != "" || spec.IdleTimeoutSec > 0 || spec.MaxDurationSec > 0 {
		log.Warn("local agent runtime does not enforce root_size, max_idle_minutes or max_duration_minutes", "agent", spec.AgentID)
	}
	if err := d.prepareAgentVolumes(ctx, spec); err != nil {
		return domain.WakeAgentResult{}, err
	}
	if old != nil {
		if err := d.removeStaleAgent(ctx, old, next[0]); err != nil {
			return domain.WakeAgentResult{}, err
		}
	}
	// Best effort, as for workers: a service may not know the identity yet.
	if err := d.revokeKeysOf(ctx, spec.AgentID); err != nil {
		log.Debug("revoke stale agent keys before create", "agent", spec.AgentID, "err", err)
	}
	id, err := launch(ctx, choose)
	if err != nil && old != nil {
		err = fmt.Errorf("the outdated container of agent %s was removed, but the new one did not start; the next start creates it again: %w", spec.AgentID, err)
	}
	if err != nil {
		return domain.WakeAgentResult{}, err
	}
	return domain.WakeAgentResult{Status: domain.WakeStatusWaking, AgentID: spec.AgentID, NexusVMID: id}, nil
}

// agentVolume is a volume that a wake spec names, with what it is used for.
type agentVolume struct {
	use, name string
	labels    map[string]string
	// owner is the label, with its value, that an existing volume must have.
	owner string
	// builtIn is a volume that Flow names itself, not the wake spec.
	builtIn bool
}

// agentVolumes lists the volumes that spec names, and the runner's two.
func agentVolumes(spec domain.AgentContainerSpec) []agentVolume {
	own := map[string]string{labelLocal: "1", labelAgent: spec.AgentID}
	vols := []agentVolume{{use: "state volume", name: spec.StateVolume, labels: own, owner: labelAgent}}
	if spec.SecretsVolume != "" {
		vols = append(vols, agentVolume{use: "secrets volume", name: spec.SecretsVolume, labels: own, owner: labelAgent})
	}
	runner := map[string]string{labelLocal: "1", labelAgent: spec.AgentID, labelRunnerData: "1"}
	vols = append(vols,
		agentVolume{use: "runner data volume", name: runnerDataVolume(spec.AgentID), labels: runner, owner: labelAgent, builtIn: true},
		agentVolume{use: "runner state volume", name: runnerStateVolume(spec.AgentID), labels: runner, owner: labelAgent, builtIn: true})
	for _, s := range spec.Shares {
		vols = append(vols, agentVolume{use: "share", name: s, labels: map[string]string{labelLocal: "1", labelShare: "1"}, owner: labelShare})
	}
	return vols
}

// checkAgentVolumeName refuses names that Flow or the local services use.
// Creating such a volume before its owner does would hand the owner a volume
// that the agent can read and write.
func (d *Driver) checkAgentVolumeName(agentID string, v agentVolume) error {
	if v.builtIn {
		return nil
	}
	own := agentContainerName(agentID)
	if v.owner == labelAgent && (v.name == own+"-state" || v.name == own+"-secrets") {
		return nil
	}
	if strings.HasPrefix(v.name, reservedVolumePrefix) || v.name == d.cfg.ToolsVolume {
		return fmt.Errorf("%s %q has a reserved name: %w", v.use, v.name, domain.ErrValidation)
	}
	return nil
}

// prepareAgentVolumes creates the agent's volumes. Most names come from
// a wake spec, which may be another agent's work, and the engine returns an
// existing volume as it is, so only volumes whose labels show that they are the
// agent's own, or shares, are accepted.
func (d *Driver) prepareAgentVolumes(ctx context.Context, spec domain.AgentContainerSpec) error {
	vols := agentVolumes(spec)
	exists := make([]bool, len(vols))
	// All are checked first, so that a refused spec creates nothing.
	for i, v := range vols {
		if err := d.checkAgentVolumeName(spec.AgentID, v); err != nil {
			return err
		}
		var err error
		if exists[i], err = d.checkAgentVolume(ctx, v); err != nil {
			return err
		}
	}
	for i, v := range vols {
		if exists[i] {
			continue
		}
		if err := d.createVolume(ctx, v.name, v.labels); err != nil {
			return err
		}
		// Someone else may have created it since the first check.
		if ok, err := d.checkAgentVolume(ctx, v); err != nil {
			return err
		} else if !ok {
			return fmt.Errorf("%s %q disappeared after it was created: %w", v.use, v.name, domain.ErrRuntimeUnavailable)
		}
	}
	return nil
}

// checkAgentVolume reports whether v exists, and fails if it exists and is not
// v's to use.
func (d *Driver) checkAgentVolume(ctx context.Context, v agentVolume) (bool, error) {
	labels, err := d.volumeLabels(ctx, v.name)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return false, nil
		}
		return false, fmt.Errorf("inspect volume %s: %w", v.name, err)
	}
	if labels[v.owner] != v.labels[v.owner] {
		return false, fmt.Errorf("%s %q already exists and is not labelled %s=%s: %w", v.use, v.name, v.owner, v.labels[v.owner], domain.ErrValidation)
	}
	return true, nil
}

// launchAgent creates and starts the agent's container, undoing its own steps
// on failure. Volumes stay: they hold the agent's state. The volumes that spec
// names must have been prepared. keys are as for launch.
func (d *Driver) launchAgent(ctx context.Context, spec domain.AgentContainerSpec, keys []secretFile) (_ string, err error) {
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
	imageID, user, err := d.inspectImage(ctx, spec.Image)
	if err != nil {
		return "", err
	}
	fingerprint, err := d.agentFingerprint(spec, imageID)
	if err != nil {
		return "", err
	}
	ownedDirs := runnerDataDirs(user.uid)
	if si := spec.SignIn; si != nil {
		if err = d.createVolume(ctx, si.Volume, signInVolumeLabels(spec.AgentProviderID)); err != nil {
			return "", fmt.Errorf("sign-in volume: %w", err)
		}
		_, isolated, dirs := signInMounts(si, agentSessionPrefix(spec.AgentID))
		sessionLabels := map[string]string{labelLocal: "1", labelAgent: spec.AgentID, labelSession: "1"}
		for _, v := range isolated {
			if err = d.createVolume(ctx, v, sessionLabels); err != nil {
				return "", fmt.Errorf("session volume: %w", err)
			}
		}
		// After the runner's, which some of them are inside.
		ownedDirs = append(ownedDirs, dirs...)
	}
	body := d.agentBody(spec)
	body.Labels[labelFingerprint] = fingerprint

	undo = append(undo, func(ctx context.Context) error { return d.forceRemove(ctx, name) })
	id, err := d.createContainer(ctx, name, body)
	if err != nil {
		return "", d.accountError(spec.Account, fmt.Errorf("create agent container from %s: %w", spec.Image, err))
	}
	if err = d.checkSignedIn(ctx, id, spec.Account); err != nil {
		return "", err
	}
	marker, err := d.settleSignInCopies(ctx, id, spec)
	if err != nil {
		return "", err
	}

	secrets := slices.Clone(keys)
	if keys == nil {
		undo = append(undo, func(ctx context.Context) error { return d.revokeKeysOf(ctx, spec.AgentID) })
		if secrets, err = d.mintKeysFor(ctx, spec.AgentID, agentRuntime(spec.AgentProvider, spec.SignIn, nil)); err != nil {
			return "", err
		}
	}
	if modelCredentials != nil {
		secrets = append(secrets, secretFile{path: d.cfg.ModelCredentialsPath, data: modelCredentials})
	}
	for _, f := range spec.Secrets {
		secrets = append(secrets, secretFile{path: f.Path, data: []byte(f.Data.Reveal())})
	}
	if err = d.startContainer(ctx, id, secrets, ownedDirs, user); err != nil {
		return "", d.accountError(spec.Account, err)
	}
	d.markSignInCopy(ctx, id, spec.AgentID, marker, user)
	return id, nil
}

// agentBody is the engine's request for the agent's container, without its
// fingerprint. It must follow from spec and the driver's settings alone.
func (d *Driver) agentBody(spec domain.AgentContainerSpec) createContainerBody {
	labels := map[string]string{labelLocal: "1", labelAgent: spec.AgentID}
	mounts := []mount{{Type: "volume", Source: spec.StateVolume, Target: workspaceMount},
		{Type: "volume", Source: runnerDataVolume(spec.AgentID), Target: runnerDataMount},
		{Type: "volume", Source: runnerStateVolume(spec.AgentID), Target: runnerStateMount}}
	if d.cfg.ToolsVolume != "" {
		mounts = append(mounts, mount{Type: "volume", Source: d.cfg.ToolsVolume, Target: d.cfg.ToolsMount, ReadOnly: true})
	}
	if spec.SecretsVolume != "" {
		mounts = append(mounts, mount{Type: "volume", Source: spec.SecretsVolume, Target: agentSecretsMount, ReadOnly: spec.SecretsReadOnly})
	}
	for _, s := range spec.Shares {
		mounts = append(mounts, mount{Type: "volume", Source: s, Target: path.Join(agentSharesRoot, s)})
	}
	if spec.SignIn != nil {
		// After the runner's, which some of them are inside.
		signIn, _, _ := signInMounts(spec.SignIn, agentSessionPrefix(spec.AgentID))
		mounts = append(mounts, signIn...)
	}
	if spec.Account != nil {
		mounts = append(mounts, d.accountMount(spec.Account))
		labels[labelCandidate] = spec.Account.CandidateID
	}
	base := domain.WorkerSpec{HostGateway: spec.HostGateway, NetworkID: spec.NetworkID, WorkerSizing: spec.WorkerSizing}
	env := d.workerEnv(spec.Env, agentRuntime(spec.AgentProvider, spec.SignIn, spec.Account))
	body := d.baseBody(base, spec.Image, env, mounts, labels)
	body.HostConfig.RestartPolicy = &restartPolicy{Name: spec.RestartPolicy}
	return body
}

// agentFingerprint identifies what spec's container is created from: the
// request to the engine (image, env, mounts, limits, account), the image that
// its name stands for now, the provider's generation, which changes with its key,
// and the network settings without passwords. Of the secret files only the paths count, never the contents.
func (d *Driver) agentFingerprint(spec domain.AgentContainerSpec, imageID string) (string, error) {
	body, err := json.Marshal(d.agentBody(spec))
	if err != nil {
		return "", fmt.Errorf("fingerprint of agent %s: %w", spec.AgentID, err)
	}
	var secretPaths []string
	for _, f := range spec.Secrets {
		secretPaths = append(secretPaths, f.Path)
	}
	if d.cfg.ModelCredentialsFile != "" {
		secretPaths = append(secretPaths, d.cfg.ModelCredentialsPath)
	}
	// Quoted, so that no two inputs look the same.
	sum := sha256.Sum256(fmt.Appendf(nil, "%q %q %q %d %q %q",
		body, imageID, spec.AgentProviderID, spec.AgentProviderGeneration, spec.NetworkSettings, secretPaths))
	return hex.EncodeToString(sum[:]), nil
}

// StopAgent implements domain.AgentRuntime. The container, its keys and its
// volumes stay, so that the next start needs no new ones if nothing changed.
func (d *Driver) StopAgent(ctx context.Context, agentID string) (wasRunning bool, err error) {
	if !workItemIDRe.MatchString(agentID) {
		return false, nil // no container can have this name
	}
	c, err := d.findAgentContainer(ctx, agentID)
	if err != nil || c == nil {
		return false, err
	}
	if err := d.stopContainer(ctx, c.ID, domain.WorkerStopGrace); err != nil && !errors.Is(err, domain.ErrNotFound) {
		return false, fmt.Errorf("stop agent container %s: %w", c.ID, err)
	}
	return c.State.Running, nil
}
