// SPDX-License-Identifier: Apache-2.0
package docker

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Compile-time check: Driver implements the ephemeral worker ports.
var (
	_ domain.WorkerLauncher = (*Driver)(nil)
	_ domain.WorkerReleaser = (*Driver)(nil)
	_ domain.WorkerStopper  = (*Driver)(nil)
	_ domain.ProviderTester = (*Driver)(nil)
)

// Defaults of the local-mode contract.
const (
	DefaultSocketPath           = "/run/workfort/engine.sock"
	DefaultNetwork              = "workfort-local"
	DefaultToolsVolume          = "workfort-tools"
	DefaultToolsMount           = "/opt/workfort/tools"
	DefaultMaxWorkers           = 2
	DefaultCores                = 2
	DefaultMemoryGiB            = 4
	DefaultModelCredentialsPath = secretsRoot + "/model/credentials"
)

// Resource labels. Every Local WorkFort container carries labelLocal,
// including the services themselves; only workers also carry labelWorkItem, and
// only provider tests labelProviderTest, with the container's name as its value.
const (
	labelLocal        = "dev.workfort.local"
	labelWorkItem     = "dev.workfort.wi"
	labelProviderTest = "dev.workfort.provider-test"
)

const (
	workspaceMount  = "/workspace"
	rollbackTimeout = time.Minute
	// nodeName is reported as the worker's node: there is only one host.
	nodeName = "local"
)

// workItemIDRe is the engine's own character set for names, so a valid ID can
// neither break a container name nor escape a request path.
var workItemIDRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

// Config configures a Driver.
type Config struct {
	// SocketPath is the engine's Unix socket.
	SocketPath string
	// Network is joined by workers whose spec names none.
	Network string
	// Image is used for workers whose spec names none.
	Image string
	// ToolsVolume is mounted read-only at ToolsMount; empty disables it.
	ToolsVolume string
	ToolsMount  string
	// MaxWorkers caps concurrently running workers.
	MaxWorkers int
	// Cores and MemoryGiB size workers whose spec sets no limit.
	Cores     int
	MemoryGiB int
	// Minters issue each worker's service keys.
	Minters []KeyMinter
	// ModelCredentialsFile, when set, is read at every spawn and delivered to
	// the worker at ModelCredentialsPath.
	ModelCredentialsFile string
	ModelCredentialsPath string
	// AuthKeeperDir is the folder, on the engine's host, in which the keeper has
	// one sign-in folder per account from Hive, for every kind but Claude and
	// Antigravity. Empty means that workers get no such accounts.
	AuthKeeperDir string
	// LoginKeeperDir is the same for the login keeper, whose folders are only
	// for Claude, Antigravity and Copilot accounts. It must not be, or lie inside or
	// around, AuthKeeperDir.
	LoginKeeperDir string
}

// Driver launches ephemeral workers as containers on a local engine.
type Driver struct {
	cfg    Config
	engine *engineClient
	// spawning admits one spawn at a time: the concurrency cap is a count
	// followed by a start, so parallel spawns could otherwise exceed it.
	spawning chan struct{}

	// tests holds the container names of provider tests that are running or
	// being cleaned up; the sweep leaves them alone.
	tests sync.Map
	// testCleanupWait is how long a finished test waits for its clean-up.
	testCleanupWait time.Duration
}

// New returns a Driver; unset optional settings take the contract's defaults.
// It does not contact the engine: see Ping.
func New(cfg Config) (*Driver, error) {
	cfg.SocketPath = cmp.Or(cfg.SocketPath, DefaultSocketPath)
	cfg.Network = cmp.Or(cfg.Network, DefaultNetwork)
	cfg.ToolsMount = cmp.Or(cfg.ToolsMount, DefaultToolsMount)
	cfg.Cores = cmp.Or(cfg.Cores, DefaultCores)
	cfg.MemoryGiB = cmp.Or(cfg.MemoryGiB, DefaultMemoryGiB)
	cfg.ModelCredentialsPath = cmp.Or(cfg.ModelCredentialsPath, DefaultModelCredentialsPath)

	if cfg.MaxWorkers < 1 {
		return nil, fmt.Errorf("max workers must be at least 1 (got %d): %w", cfg.MaxWorkers, domain.ErrValidation)
	}
	if err := (domain.WorkerSizing{Cores: cfg.Cores, MemoryGiB: cfg.MemoryGiB}).Validate(); err != nil {
		return nil, err
	}
	if !path.IsAbs(cfg.ToolsMount) {
		return nil, fmt.Errorf("tools mount %q must be an absolute path: %w", cfg.ToolsMount, domain.ErrValidation)
	}
	if err := checkKeeperDirs(cfg.AuthKeeperDir, cfg.LoginKeeperDir); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, m := range cfg.Minters {
		if s := m.Service(); !workItemIDRe.MatchString(s) || seen[s] {
			return nil, fmt.Errorf("invalid or duplicate key minter service %q: %w", s, domain.ErrValidation)
		}
		seen[m.Service()] = true
	}
	// Parent directories of secrets get a new owner and mode, which must
	// not happen to directories the image relies on.
	if err := checkSecretPath(cfg.ModelCredentialsPath); err != nil {
		return nil, fmt.Errorf("model credentials: %w", err)
	}
	return &Driver{cfg: cfg, engine: newEngineClient(cfg.SocketPath), spawning: make(chan struct{}, 1),
		testCleanupWait: defaultTestCleanupWait}, nil
}

func checkSecretPath(p string) error {
	if path.Clean(p) != p || !strings.HasPrefix(p, secretsRoot+"/") || p == keysDir || strings.HasPrefix(p, keysDir+"/") {
		return fmt.Errorf("secret path %q must be a clean path below %s and outside %s: %w", p, secretsRoot, keysDir, domain.ErrValidation)
	}
	return nil
}

// Ping checks that the engine answers on its socket.
func (d *Driver) Ping(ctx context.Context) error {
	return d.engine.get(ctx, "/_ping", nil, nil)
}

// resourceNames returns the container and workspace volume of a work item.
func resourceNames(workItemID string) (container, workspace string) {
	return "workfort-adjutant-" + workItemID, "workfort-ws-" + workItemID
}

func checkWorkItemID(id string) error {
	if !workItemIDRe.MatchString(id) {
		return fmt.Errorf("invalid work item id %q: %w", id, domain.ErrValidation)
	}
	return nil
}

type mount struct {
	Type     string `json:"Type"`
	Source   string `json:"Source"`
	Target   string `json:"Target"`
	ReadOnly bool   `json:"ReadOnly,omitempty"`
}

type hostConfig struct {
	NetworkMode string   `json:"NetworkMode"`
	Mounts      []mount  `json:"Mounts"`
	ExtraHosts  []string `json:"ExtraHosts,omitempty"`
	NanoCpus    int64    `json:"NanoCpus"`
	Memory      int64    `json:"Memory"`
	// RestartPolicy is only set for persistent agents.
	RestartPolicy *restartPolicy `json:"RestartPolicy,omitempty"`
	// CapDrop and SecurityOpt are set by createContainer alone.
	CapDrop     []string `json:"CapDrop"`
	SecurityOpt []string `json:"SecurityOpt"`
}

type restartPolicy struct {
	Name string `json:"Name"`
}

type networkingConfig struct {
	EndpointsConfig map[string]struct{} `json:"EndpointsConfig"`
}

type createContainerBody struct {
	Image            string            `json:"Image"`
	User             string            `json:"User,omitempty"`
	Entrypoint       []string          `json:"Entrypoint,omitempty"`
	Cmd              []string          `json:"Cmd,omitempty"`
	Env              []string          `json:"Env"`
	Labels           map[string]string `json:"Labels"`
	HostConfig       hostConfig        `json:"HostConfig"`
	NetworkingConfig networkingConfig  `json:"NetworkingConfig"`
}

type createVolumeBody struct {
	Name   string            `json:"Name"`
	Labels map[string]string `json:"Labels"`
}

// containerInfo is the subset of GET /containers/{ref}/json the driver reads.
type containerInfo struct {
	ID    string `json:"Id"`
	State struct {
		Status     string    `json:"Status"`
		Running    bool      `json:"Running"`
		OOMKilled  bool      `json:"OOMKilled"`
		ExitCode   int       `json:"ExitCode"`
		Error      string    `json:"Error"`
		StartedAt  time.Time `json:"StartedAt"`
		FinishedAt time.Time `json:"FinishedAt"`
	} `json:"State"`
	Config struct {
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
}

// checkSpec checks the settings that workers and provider tests share.
func (d *Driver) checkSpec(spec domain.WorkerSpec) error {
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
	return checkSignIn(spec.SignIn)
}

// workerImage returns the image a spec's worker runs.
func (d *Driver) workerImage(spec domain.WorkerSpec) (string, error) {
	image := cmp.Or(strings.TrimSpace(spec.Image), d.cfg.Image)
	if image == "" {
		return "", fmt.Errorf("no worker image configured: %w", domain.ErrValidation)
	}
	return image, nil
}

// SpawnWorker starts workfort-adjutant-<work item> with a fresh workspace
// volume and freshly minted keys. A running worker is returned as-is; a
// stopped one is removed first, so rework starts clean. With KeepWorkspace the
// volume is reused instead, and survives a failed start. Anything created is
// rolled back on failure. The spec's drive, share and node settings belong to
// multi-node runtimes and are ignored.
func (d *Driver) SpawnWorker(ctx context.Context, spec domain.WorkerSpec) (domain.WorkerHandle, error) {
	image, err := d.workerImage(spec)
	if err != nil {
		return domain.WorkerHandle{}, err
	}
	return d.spawn(ctx, spec, func(ctx context.Context) (string, error) { return d.launch(ctx, spec, image, nil) })
}

// spawn returns the running worker of spec's work item, or else clears what is
// left of an earlier one and calls launch, if there is room for a worker.
func (d *Driver) spawn(ctx context.Context, spec domain.WorkerSpec, launch func(context.Context) (string, error)) (domain.WorkerHandle, error) {
	if err := checkWorkItemID(spec.WorkItemID); err != nil {
		return domain.WorkerHandle{}, err
	}
	if err := d.checkSpec(spec); err != nil {
		return domain.WorkerHandle{}, err
	}

	select {
	case d.spawning <- struct{}{}:
		defer func() { <-d.spawning }()
	case <-ctx.Done():
		return domain.WorkerHandle{}, ctx.Err()
	}

	// max_duration_sec is left to the worker's runner, which gets it in its env.
	if spec.RootSize != "" || spec.IdleTimeoutSec > 0 {
		log.Warn("local worker runtime does not enforce root_size or idle_timeout_sec", "work_item", spec.WorkItemID)
	}

	container, workspace := resourceNames(spec.WorkItemID)
	handle := domain.WorkerHandle{VMName: container, Node: nodeName, WorkDrive: workspace}

	existing, err := d.inspect(ctx, container)
	switch {
	case err == nil && existing.State.Running:
		handle.VMID = existing.ID
		handle.CandidateID, handle.CredentialRef = existing.Config.Labels[labelCandidate], existing.Config.Labels[labelAccount]
		return handle, nil
	case err != nil && !errors.Is(err, domain.ErrNotFound):
		return domain.WorkerHandle{}, fmt.Errorf("inspect worker container: %w", err)
	}

	if spec.KeepWorkspace {
		err = errors.Join(d.removeContainer(ctx, container), d.removeSessionVolumes(ctx, spec.WorkItemID))
	} else {
		err = d.removeResources(ctx, spec.WorkItemID)
	}
	if err != nil {
		return domain.WorkerHandle{}, fmt.Errorf("clear stale worker: %w", err)
	}
	if err := d.checkCapacity(ctx, spec.WorkItemID); err != nil {
		return domain.WorkerHandle{}, err
	}
	// Best effort: a service may refuse to list keys of an identity it has
	// not seen yet, and teardown revokes every key of the identity anyway.
	if err := d.revokeKeys(ctx, spec.WorkItemID); err != nil {
		log.Debug("revoke stale worker keys before spawn", "work_item", spec.WorkItemID, "err", err)
	}

	id, err := launch(ctx)
	if err != nil {
		return domain.WorkerHandle{}, err
	}
	handle.VMID = id
	return handle, nil
}

// launch creates and starts the worker, undoing its own steps on failure. keys
// are the worker's service keys; if nil, launch mints them, and revokes them on
// failure.
func (d *Driver) launch(ctx context.Context, spec domain.WorkerSpec, image string, keys []secretFile) (_ string, err error) {
	container, workspace := resourceNames(spec.WorkItemID)

	var undo []func(context.Context) error
	defer func() {
		if err == nil {
			return
		}
		// ctx may be what failed, so cleanup gets its own deadline.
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
	user, err := d.imageUser(ctx, image)
	if err != nil {
		return "", err
	}

	labels := map[string]string{labelLocal: "1", labelWorkItem: spec.WorkItemID}
	if spec.Account != nil {
		labels[labelCandidate], labels[labelAccount] = spec.Account.CandidateID, spec.Account.CredentialRef
	}

	// Each undo is registered before its step: a call that timed out may
	// still have taken effect, and removing what is absent succeeds.
	if !spec.KeepWorkspace {
		undo = append(undo, func(ctx context.Context) error { return d.removeVolume(ctx, workspace) })
	}
	// Creating a volume that exists returns it as it is.
	if err = d.engine.post(ctx, "/volumes/create", nil, createVolumeBody{Name: workspace, Labels: labels}, nil); err != nil {
		return "", fmt.Errorf("create workspace volume: %w", err)
	}

	var signInMounts []mount
	var ownedDirs []string
	if spec.SignIn != nil {
		if signInMounts, ownedDirs, err = d.prepareSignIn(ctx, spec, &undo); err != nil {
			return "", err
		}
	}

	undo = append(undo, func(ctx context.Context) error { return d.removeContainer(ctx, container) })
	id, err := d.createContainer(ctx, container, d.containerBody(spec, image, workspace, labels, signInMounts))
	if err != nil {
		return "", d.accountError(spec.Account, fmt.Errorf("create worker container from %s: %w", image, err))
	}
	if err = d.checkSignedIn(ctx, id, spec.Account); err != nil {
		return "", err
	}

	secrets := slices.Clone(keys)
	if keys == nil {
		undo = append(undo, func(ctx context.Context) error { return d.revokeKeys(ctx, spec.WorkItemID) })
		if secrets, err = d.mintKeys(ctx, spec); err != nil {
			return "", err
		}
	}
	if modelCredentials != nil {
		secrets = append(secrets, secretFile{path: d.cfg.ModelCredentialsPath, data: modelCredentials})
	}
	spec.WillStart(ctx, domain.WorkerPlacement{})
	if err = d.startContainer(ctx, id, append(secrets, specSecrets(spec)...), ownedDirs, user); err != nil {
		return "", d.accountError(spec.Account, err)
	}
	return id, nil
}

// copyArchive copies secrets into a created container and gives the volumes
// mounted at ownedDirs to user. See secretArchive for the owners and modes.
func (d *Driver) copyArchive(ctx context.Context, id string, secrets []secretFile, ownedDirs []string, user imageUser) error {
	if len(secrets) == 0 && len(ownedDirs) == 0 {
		return nil
	}
	archive, err := secretArchive(secrets, ownedDirs, user)
	if err != nil {
		return fmt.Errorf("build secret archive: %w", err)
	}
	if err := d.engine.do(ctx, http.MethodPut, "/containers/"+id+"/archive", url.Values{"path": {"/"}}, "application/x-tar", bytes.NewReader(archive), nil); err != nil {
		return fmt.Errorf("copy secrets into worker container: %w", err)
	}
	return nil
}

// startContainer copies secrets into a created container, gives it the volumes
// at ownedDirs, and starts it.
func (d *Driver) startContainer(ctx context.Context, id string, secrets []secretFile, ownedDirs []string, user imageUser) error {
	if err := d.copyArchive(ctx, id, secrets, ownedDirs, user); err != nil {
		return err
	}
	if err := d.engine.post(ctx, "/containers/"+id+"/start", nil, nil, nil); err != nil {
		return fmt.Errorf("start worker container: %w", err)
	}
	return nil
}

// createContainer creates a container and returns its ID. Every container Flow
// creates must go through here, because this is where its rights are limited,
// whatever the body says:
//   - without NET_RAW and NET_ADMIN it cannot intercept other traffic on the
//     container network, which carries secrets over plain HTTP;
//   - no-new-privileges keeps setuid programs and file capabilities from
//     giving rights back;
//   - of the host's files it gets nothing but a read-only account folder.
func (d *Driver) createContainer(ctx context.Context, name string, body createContainerBody) (string, error) {
	if err := d.checkBinds(body.HostConfig.Mounts); err != nil {
		return "", err
	}
	body.HostConfig.CapDrop = []string{"NET_RAW", "NET_ADMIN"}
	body.HostConfig.SecurityOpt = []string{"no-new-privileges"}
	for _, m := range body.HostConfig.Mounts {
		if m.Type != "bind" {
			continue
		}
		if err := d.checkFolderExists(ctx, body.Image, m); err != nil {
			return "", err
		}
	}
	var created struct {
		ID string `json:"Id"`
	}
	err := d.engine.post(ctx, "/containers/create", url.Values{"name": {name}}, body, &created)
	return created.ID, err
}

// prepareSignIn creates the volumes of a worker's sign-in and returns their
// mounts and the directories that must be the worker's. Its undo removes the
// worker's session volumes; the shared sign-in volume always stays.
func (d *Driver) prepareSignIn(ctx context.Context, spec domain.WorkerSpec, undo *[]func(context.Context) error) ([]mount, []string, error) {
	mounts, isolated, dirs := signInMounts(spec.SignIn, sessionPrefix(spec.WorkItemID))
	if err := d.createVolume(ctx, spec.SignIn.Volume, signInVolumeLabels(spec.AgentProviderID)); err != nil {
		return nil, nil, fmt.Errorf("sign-in volume: %w", err)
	}
	*undo = append(*undo, func(ctx context.Context) error { return d.removeSessionVolumes(ctx, spec.WorkItemID) })
	labels := map[string]string{labelLocal: "1", labelWorkItem: spec.WorkItemID, labelSession: "1"}
	for _, name := range isolated {
		if err := d.createVolume(ctx, name, labels); err != nil {
			return nil, nil, fmt.Errorf("session volume: %w", err)
		}
	}
	return mounts, dirs, nil
}

func (d *Driver) containerBody(spec domain.WorkerSpec, image, workspace string, labels map[string]string, signIn []mount) createContainerBody {
	mounts := []mount{{Type: "volume", Source: workspace, Target: workspaceMount}}
	if d.cfg.ToolsVolume != "" {
		mounts = append(mounts, mount{Type: "volume", Source: d.cfg.ToolsVolume, Target: d.cfg.ToolsMount, ReadOnly: true})
	}
	mounts = append(mounts, signIn...)
	if spec.Account != nil {
		mounts = append(mounts, d.accountMount(spec.Account))
	}
	env := d.workerEnv(spec.Env, workerRuntime(spec))
	if spec.RunID != "" && spec.SignIn == nil && domain.TranscriptsIsolated(env, sharedTargets(mounts, workspace, spec.KeepWorkspace)) {
		env[domain.EnvIsolatedTranscripts] = "1"
	}
	return d.baseBody(spec, image, env, mounts, labels)
}

// sharedTargets returns where a worker's mounts are that another run can see or
// has used: all but the workspace, unless that was kept from an earlier worker.
func sharedTargets(mounts []mount, workspace string, kept bool) []string {
	var out []string
	for _, m := range mounts {
		if kept || m.Type != "volume" || m.Source != workspace {
			out = append(out, m.Target)
		}
	}
	return out
}

// baseBody holds what workers and provider tests have in common.
func (d *Driver) baseBody(spec domain.WorkerSpec, image string, vars map[string]string, mounts []mount, labels map[string]string) createContainerBody {
	env := make([]string, 0, len(vars))
	for _, k := range slices.Sorted(maps.Keys(vars)) {
		env = append(env, k+"="+vars[k])
	}
	var extraHosts []string
	if spec.HostGateway {
		// Docker on Linux does not define this name. Podman does, and accepts
		// the entry since 4.7.
		extraHosts = []string{"host.docker.internal:host-gateway"}
	}
	network := cmp.Or(strings.TrimSpace(spec.NetworkID), d.cfg.Network)
	return createContainerBody{
		Image:  image,
		Env:    env,
		Labels: labels,
		HostConfig: hostConfig{
			NetworkMode: network,
			Mounts:      mounts,
			ExtraHosts:  extraHosts,
			NanoCpus:    int64(cmp.Or(spec.Cores, d.cfg.Cores)) * 1e9,
			Memory:      int64(cmp.Or(spec.MemoryGiB, d.cfg.MemoryGiB)) << 30,
		},
		NetworkingConfig: networkingConfig{EndpointsConfig: map[string]struct{}{network: {}}},
	}
}

// checkCapacity enforces the worker cap over other work items' workers. Its
// *domain.WorkerCapacityError makes Flow queue the start instead of failing it.
func (d *Driver) checkCapacity(ctx context.Context, workItemID string) error {
	// Filtering on labelWorkItem too keeps the Local WorkFort service
	// containers, which also carry labelLocal, out of the count.
	filters, err := json.Marshal(map[string][]string{"label": {labelLocal + "=1", labelWorkItem}})
	if err != nil {
		return err
	}
	var running []struct {
		Labels map[string]string `json:"Labels"`
	}
	if err := d.engine.get(ctx, "/containers/json", url.Values{"filters": {string(filters)}}, &running); err != nil {
		return fmt.Errorf("count running workers: %w", err)
	}
	others := 0
	for _, c := range running {
		if c.Labels[labelWorkItem] != workItemID {
			others++
		}
	}
	if others >= d.cfg.MaxWorkers {
		return &domain.WorkerCapacityError{
			Nodes: []string{nodeName},
			Err:   fmt.Errorf("%d local workers already running (limit %d): %w", others, d.cfg.MaxWorkers, domain.ErrRuntimeUnavailable),
		}
	}
	return nil
}

// The users of an agent image that starts as root (see Adjutant's
// docs/deployment.md). The runner needs root only to become a user of its own:
// tools run as toolUID, and so does the runner until it runs as runnerUID. The
// two share no group. Both read the secrets, see secretArchive.
const (
	toolUID, toolGID     = 1000, 1000
	runnerUID, runnerGID = 999, 999
)

// imageUser is the numeric user that the files for an image's tools and agent
// must belong to: the user the image runs as, or toolUID if that is root.
type imageUser struct {
	uid, gid int
	// startsAsRoot is set when the image runs as root, so that its runner and
	// its tools may be different users.
	startsAsRoot bool
}

// imageUser asks the engine for the user of an image.
func (d *Driver) imageUser(ctx context.Context, image string) (imageUser, error) {
	_, user, err := d.inspectImage(ctx, image)
	return user, err
}

// inspectImage returns the ID of the image that a name stands for now, and its
// user.
func (d *Driver) inspectImage(ctx context.Context, image string) (id string, _ imageUser, _ error) {
	var info struct {
		ID     string `json:"Id"`
		Config struct {
			User string `json:"User"`
		} `json:"Config"`
	}
	if err := d.engine.get(ctx, "/images/"+image+"/json", nil, &info); err != nil {
		return "", imageUser{}, fmt.Errorf("inspect worker image %s: %w", image, err)
	}
	user, ok := parseImageUser(info.Config.User)
	if !ok {
		log.Warn("worker image user is not numeric; its secret files will belong to root", "image", image, "user", info.Config.User)
	}
	return info.ID, user, nil
}

// parseImageUser parses an image's "uid" or "uid:gid" user. Root, which is also
// what an unset user means, gives toolUID:toolGID. Any other name is 0; ok is
// false when a name had to be dropped.
func parseImageUser(user string) (parsed imageUser, ok bool) {
	root := imageUser{uid: toolUID, gid: toolGID, startsAsRoot: true}
	u, g, hasGroup := strings.Cut(strings.TrimSpace(user), ":")
	if u == "" || u == "root" {
		return root, true
	}
	id, err := strconv.ParseUint(u, 10, 31)
	if err != nil {
		return imageUser{}, false
	}
	if id == 0 {
		return root, true
	}
	if !hasGroup {
		return imageUser{uid: int(id)}, true
	}
	group, err := strconv.ParseUint(g, 10, 31)
	return imageUser{uid: int(id), gid: int(group)}, err == nil
}

// TeardownWorker removes a work item's container and workspace volume and
// revokes its keys. Missing resources are not errors, so it is safe to repeat.
// Every step is attempted even if an earlier one fails.
func (d *Driver) TeardownWorker(ctx context.Context, workItemID, _ string) error {
	if err := checkWorkItemID(workItemID); err != nil {
		return err
	}
	return errors.Join(d.removeResources(ctx, workItemID), d.revokeKeys(ctx, workItemID))
}

// ReleaseWorker is TeardownWorker without removing the workspace volume. A
// worker's session volumes are removed all the same.
func (d *Driver) ReleaseWorker(ctx context.Context, workItemID, _ string) error {
	if err := checkWorkItemID(workItemID); err != nil {
		return err
	}
	container, _ := resourceNames(workItemID)
	return errors.Join(d.removeContainer(ctx, container), d.removeSessionVolumes(ctx, workItemID), d.revokeKeys(ctx, workItemID))
}

// removeResources removes a work item's container and its volumes, but never a
// sign-in volume. Session volumes go after the container, which holds them.
func (d *Driver) removeResources(ctx context.Context, workItemID string) error {
	container, workspace := resourceNames(workItemID)
	if err := d.removeContainer(ctx, container); err != nil {
		return errors.Join(err, d.removeVolume(ctx, workspace))
	}
	return errors.Join(d.removeVolume(ctx, workspace), d.removeSessionVolumes(ctx, workItemID))
}

// StopWorker stops a work item's container and leaves it, with its log, for
// TeardownWorker or ReleaseWorker.
func (d *Driver) StopWorker(ctx context.Context, workItemID, _ string, grace time.Duration) error {
	if err := checkWorkItemID(workItemID); err != nil {
		return err
	}
	container, _ := resourceNames(workItemID)
	if err := d.stopContainer(ctx, container, grace); err != nil {
		return fmt.Errorf("stop %s: %w", container, err)
	}
	return nil
}

// stopContainer returns once the container has stopped. The engine kills it
// after the grace period.
func (d *Driver) stopContainer(ctx context.Context, name string, grace time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, grace+engineRequestTimeout)
	defer cancel()
	// Not post, whose time limit can be shorter than the grace period.
	resp, err := d.engine.stream(ctx, http.MethodPost, "/containers/"+name+"/stop", url.Values{"t": {strconv.Itoa(int(grace.Seconds()))}}, "", nil)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

func (d *Driver) removeContainer(ctx context.Context, name string) error {
	err := d.stopContainer(ctx, name, domain.WorkerStopGrace)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		log.Debug("graceful worker stop failed; removing it by force", "container", name, "err", err)
	}
	return d.forceRemove(ctx, name)
}

// forceRemove kills and removes a container, if it exists.
func (d *Driver) forceRemove(ctx context.Context, name string) error {
	// v=1 also drops anonymous volumes declared by the image.
	err := d.engine.delete(ctx, "/containers/"+name, url.Values{"force": {"1"}, "v": {"1"}})
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return fmt.Errorf("remove container %s: %w", name, err)
	}
	return nil
}

func (d *Driver) removeVolume(ctx context.Context, name string) error {
	if err := d.deleteVolume(ctx, name); err != nil && !errors.Is(err, domain.ErrNotFound) {
		return fmt.Errorf("remove volume %s: %w", name, err)
	}
	return nil
}

// volumeLabels returns the labels of the volume with exactly this name. Podman
// also answers with a volume whose name only begins with it.
func (d *Driver) volumeLabels(ctx context.Context, name string) (map[string]string, error) {
	var found struct {
		Name   string            `json:"Name"`
		Labels map[string]string `json:"Labels"`
	}
	if err := d.engine.get(ctx, "/volumes/"+name, nil, &found); err != nil {
		return nil, err
	}
	if found.Name != name {
		return nil, fmt.Errorf("no volume %s, only %s: %w", name, found.Name, domain.ErrNotFound)
	}
	return found.Labels, nil
}

// deleteVolume removes the volume with exactly this name. Without the look-up,
// Podman would remove another volume whose name begins with it.
func (d *Driver) deleteVolume(ctx context.Context, name string) error {
	if _, err := d.volumeLabels(ctx, name); err != nil {
		return err
	}
	return d.engine.delete(ctx, "/volumes/"+name, nil)
}

func (d *Driver) inspect(ctx context.Context, container string) (containerInfo, error) {
	var info containerInfo
	err := d.engine.get(ctx, "/containers/"+container+"/json", nil, &info)
	return info, err
}
