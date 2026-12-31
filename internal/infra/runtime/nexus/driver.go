// SPDX-License-Identifier: Apache-2.0
package nexus

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/log"

	nexusv1 "github.com/Work-Fort/Proto/gen/go/workfort/nexus/v1"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/nexustrust"
)

// VolumeKind is the value of VolumeRef.Kind for refs emitted by this
// driver. RuntimeHandleKind is the equivalent for runtime handles.
const (
	VolumeKind        = "nexus-drive"
	RuntimeHandleKind = "nexus-vm"
)

// ErrUnsupportedKind is returned when a method receives a VolumeRef
// or RuntimeHandle whose Kind was not produced by this driver.
var ErrUnsupportedKind = errors.New("nexus driver: unsupported ref kind")

// Config carries driver construction parameters.
type Config struct {
	// BaseURL is a single Nexus daemon's REST root, e.g. "http://nexus:8377".
	// Retained for compatibility; merged with BaseURLs in priority order.
	BaseURL string
	// BaseURLs lists one or more unified Nexus :8377 daemon endpoints for
	// placement failover and affinity routing.
	BaseURLs []string
	// ServiceToken is the Nexus nxk_ or Bearer credential attached when
	// TokenFile is unset. Empty disables Bearer auth (e.g. mTLS-only or dev).
	ServiceToken string
	// TokenFile optionally points to a file holding an nxk_ token; read
	// dynamically so rotated keys apply without restart.
	TokenFile string
	// ClientCertFile, ClientKeyFile, and CACertFile configure optional TLS 1.3
	// mutual TLS with dynamic client-cert and multi-root CA reloading when
	// HTTPClient is nil.
	ClientCertFile string
	ClientKeyFile  string
	CACertFile     string
	// HTTPClient is optional; nil builds a 30s-timeout client (TLS 1.3 mTLS
	// enabled automatically when any TLS file field is set).
	HTTPClient *http.Client
	// VMImage is the OCI image used when StartAgentRuntime creates a fresh VM.
	VMImage string
	// Gate, if set, is asked before every request. Configure then sets the nodes
	// and the image, neither of which has a default.
	Gate *nexustrust.Gate
}

// liveConfig is what Configure changes.
type liveConfig struct {
	nodes   []string
	image   string
	changed chan struct{} // closed by the next Configure
}

// Configure replaces the nodes and the image of new VMs.
func (d *Driver) Configure(nodes []string, image string) {
	next := &liveConfig{nodes: normalizeURLs(nodes), image: strings.TrimSpace(image), changed: make(chan struct{})}
	if old := d.live.Swap(next); old != nil {
		close(old.changed)
	}
}

func (d *Driver) nodeList() []string { return d.live.Load().nodes }
func (d *Driver) vmImage() string    { return d.live.Load().image }

// errNoImage refuses to start a VM without an image.
var errNoImage = fmt.Errorf("%w: no VM image is set (nexus_vm_image)", domain.ErrRuntimeUnavailable)

// Driver implements domain.RuntimeDriver against one or more Nexus daemons.
type Driver struct {
	cfg  Config
	live atomic.Pointer[liveConfig]
	http *http.Client

	mu         sync.Mutex
	masters    map[string]domain.VolumeRef // projectID -> master ref
	driveNodes map[string]string           // driveID -> node base URL
	vmNodes    map[string]string           // vmID -> node base URL
	// workerItems maps worker VM names and IDs to their work item IDs, so
	// runtime events can be attributed (names are not reversible).
	workerItems map[string]string
	// maybeRunning maps work item IDs to the node where a worker may run although
	// its start failed: the node stopped answering before the VM was removed.
	maybeRunning map[string]string

	// Event stream reconnect waits; zero values use the defaults.
	eventRetryMin, eventRetryMax, eventUnsupportedRetry time.Duration
}

// MTLSEnabled reports whether cfg carries a client certificate, i.e. the
// driver authenticates to Nexus with mutual TLS (Step B) rather than a
// static nxk_ Bearer key.
func (c Config) MTLSEnabled() bool {
	return strings.TrimSpace(c.ClientCertFile) != ""
}

// NewStrict constructs a Driver like New but fails closed: when any TLS file
// is configured and the mTLS client cannot be built (missing/invalid cert,
// key or CA bundle), it returns the error instead of silently downgrading to
// the default transport. Daemon wiring uses this path.
func NewStrict(cfg Config) (*Driver, error) {
	if cfg.HTTPClient == nil && (cfg.ClientCertFile != "" || cfg.ClientKeyFile != "" || cfg.CACertFile != "") {
		cli, err := NewTLSHTTPClient(TLSConfig{
			ClientCertFile: cfg.ClientCertFile,
			ClientKeyFile:  cfg.ClientKeyFile,
			CACertFile:     cfg.CACertFile,
		}, 30*time.Second)
		if err != nil {
			return nil, fmt.Errorf("nexus mtls client: %w", err)
		}
		cfg.HTTPClient = cli
	}
	return New(cfg), nil
}

// ResolveBearer picks the Bearer credential the driver should present to
// Nexus. An explicitly resolved nxk_ token always wins. Otherwise Flow's own
// outbound service token is reused only when mTLS is NOT configured: under
// Step B mTLS the client certificate is the credential and Flow's service
// token must never be forwarded to Nexus.
func ResolveBearer(resolvedToken, serviceToken string, mtls bool) string {
	if t := strings.TrimSpace(resolvedToken); t != "" {
		return t
	}
	if mtls {
		return ""
	}
	return strings.TrimSpace(serviceToken)
}

// New constructs a Driver. Network I/O is deferred until a method is called.
func New(cfg Config) *Driver {
	if cfg.HTTPClient == nil {
		if cfg.ClientCertFile != "" || cfg.ClientKeyFile != "" || cfg.CACertFile != "" {
			cli, err := NewTLSHTTPClient(TLSConfig{
				ClientCertFile: cfg.ClientCertFile,
				ClientKeyFile:  cfg.ClientKeyFile,
				CACertFile:     cfg.CACertFile,
			}, 30*time.Second)
			if err != nil {
				log.Warn("nexus driver tls init failed; falling back to default transport", "err", err)
				cfg.HTTPClient = &http.Client{Timeout: 30 * time.Second}
			} else {
				cfg.HTTPClient = cli
			}
		} else {
			cfg.HTTPClient = &http.Client{Timeout: 30 * time.Second}
		}
	}
	hc := *cfg.HTTPClient
	hc.CheckRedirect = nexustrust.SameOrigin
	if cfg.Gate != nil {
		hc.Transport = cfg.Gate.Transport(domain.NexusPurposeWorkers, hc.Transport)
	}
	cfg.HTTPClient = &hc
	if cfg.VMImage == "" && cfg.Gate == nil {
		cfg.VMImage = "docker.io/library/alpine:latest"
	}

	rawURLs := make([]string, 0, 1+len(cfg.BaseURLs))
	if cfg.BaseURL != "" {
		rawURLs = append(rawURLs, cfg.BaseURL)
	}
	rawURLs = append(rawURLs, cfg.BaseURLs...)

	d := &Driver{
		cfg:        cfg,
		http:       cfg.HTTPClient,
		masters:    make(map[string]domain.VolumeRef),
		driveNodes: make(map[string]string),
		vmNodes:    make(map[string]string),

		workerItems: make(map[string]string),
	}
	d.Configure(rawURLs, cfg.VMImage)
	return d
}

// nexusName converts an arbitrary string into a valid Nexus drive/VM name:
// only ASCII lowercase a-z, 0-9 and dashes; must start and end with a-z0-9;
// max 24 characters.
func nexusName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) <= 24 {
		return out
	}
	h := sha256.Sum256([]byte(s))
	suffix := fmt.Sprintf("%x", h[:4])
	prefix := strings.Trim(out[:15], "-")
	return prefix + "-" + suffix
}

func (d *Driver) recordDriveNode(id, node string) {
	if id == "" || node == "" {
		return
	}
	d.mu.Lock()
	d.driveNodes[id] = node
	d.mu.Unlock()
}

func (d *Driver) resolveDriveNode(ref domain.VolumeRef) string {
	if n := strings.TrimRight(strings.TrimSpace(ref.Node), "/"); n != "" {
		return n
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.driveNodes[ref.ID]
}

func (d *Driver) recordVMNode(id, node string) {
	if id == "" || node == "" {
		return
	}
	d.mu.Lock()
	d.vmNodes[id] = node
	d.mu.Unlock()
}

func (d *Driver) resolveVMNode(h domain.RuntimeHandle) string {
	if n := strings.TrimRight(strings.TrimSpace(h.Node), "/"); n != "" {
		return n
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.vmNodes[h.ID]
}

func (d *Driver) forgetVM(id string) {
	d.mu.Lock()
	delete(d.vmNodes, id)
	d.mu.Unlock()
}

func (d *Driver) forgetDrive(id string) {
	d.mu.Lock()
	delete(d.driveNodes, id)
	d.mu.Unlock()
}

// StartAgentRuntime creates a fresh Nexus VM, attaches the creds (read-only) and work
// drives on the owning node (or selects a healthy node with VM support enabled
// when unpinned), and starts the VM.
func (d *Driver) StartAgentRuntime(ctx context.Context, agentID string, creds, work domain.VolumeRef) (domain.RuntimeHandle, error) {
	if creds.Kind != VolumeKind {
		return domain.RuntimeHandle{}, fmt.Errorf("creds.Kind=%q: %w", creds.Kind, ErrUnsupportedKind)
	}
	if work.Kind != VolumeKind {
		return domain.RuntimeHandle{}, fmt.Errorf("work.Kind=%q: %w", work.Kind, ErrUnsupportedKind)
	}

	cNode := d.resolveDriveNode(creds)
	wNode := d.resolveDriveNode(work)
	if cNode != "" && wNode != "" && cNode != wNode {
		return domain.RuntimeHandle{}, fmt.Errorf("creds drive on %s and work drive on %s: %w", cNode, wNode, domain.ErrValidation)
	}
	pinnedNode := wNode
	if pinnedNode == "" {
		pinnedNode = cNode
	}

	var candidates []string
	if pinnedNode != "" {
		candidates = []string{pinnedNode}
	} else {
		if candidates = d.nodeList(); len(candidates) == 0 {
			return domain.RuntimeHandle{}, fmt.Errorf("no nexus nodes configured: %w", domain.ErrRuntimeUnavailable)
		}
	}

	image := d.vmImage()
	if image == "" {
		return domain.RuntimeHandle{}, errNoImage
	}
	createBody := struct {
		Name  string `json:"name"`
		Image string `json:"image"`
	}{
		Name:  nexusName("agent-" + agentID),
		Image: image,
	}

	var (
		selectedNode string
		vmID         string
		lastErr      error
	)
	for _, node := range candidates {
		var vm nexusv1.Vm
		if err := d.postJSONOn(ctx, node, "/v1/vms", createBody, &vm); err != nil {
			if isPlacementSkip(err) {
				lastErr = err
				log.Debug("nexus runtime placement skipped node", "node", node, "err", err)
				continue
			}
			return domain.RuntimeHandle{}, fmt.Errorf("create vm: %w", err)
		}
		selectedNode = node
		vmID = vm.GetId()
		break
	}
	if selectedNode == "" {
		return domain.RuntimeHandle{}, fmt.Errorf("no nexus node available for vm placement (%v): %w", lastErr, domain.ErrRuntimeUnavailable)
	}

	cleanupOnErr := func(origErr error) error {
		if delErr := d.deleteOn(context.Background(), selectedNode, "/v1/vms/"+vmID); delErr != nil &&
			!errors.Is(delErr, domain.ErrNotFound) {
			return fmt.Errorf("%w (cleanup of %s also failed: %v)", origErr, vmID, delErr)
		}
		return origErr
	}

	type attachBody struct {
		VMID     string `json:"vm_id"`
		ReadOnly bool   `json:"read_only,omitempty"`
	}
	// The creds drive is attached read-only (defense in depth, matching
	// SpawnWorker's secrets drive); the work drive stays read-write.
	if err := d.postJSONOn(ctx, selectedNode, "/v1/drives/"+creds.ID+"/attach", attachBody{VMID: vmID, ReadOnly: true}, nil); err != nil {
		return domain.RuntimeHandle{}, cleanupOnErr(fmt.Errorf("attach creds: %w", err))
	}
	if err := d.postJSONOn(ctx, selectedNode, "/v1/drives/"+work.ID+"/attach", attachBody{VMID: vmID}, nil); err != nil {
		return domain.RuntimeHandle{}, cleanupOnErr(fmt.Errorf("attach work: %w", err))
	}
	if err := d.postJSONOn(ctx, selectedNode, "/v1/vms/"+vmID+"/start", nil, nil); err != nil {
		return domain.RuntimeHandle{}, cleanupOnErr(fmt.Errorf("start vm: %w", err))
	}

	d.recordDriveNode(creds.ID, selectedNode)
	d.recordDriveNode(work.ID, selectedNode)
	d.recordVMNode(vmID, selectedNode)
	return domain.RuntimeHandle{Kind: RuntimeHandleKind, ID: vmID, Node: selectedNode}, nil
}

// StopAgentRuntime stops and deletes the VM on its owning Nexus node.
func (d *Driver) StopAgentRuntime(ctx context.Context, h domain.RuntimeHandle) error {
	if h.Kind == "" && h.ID == "" {
		return nil
	}
	if h.Kind != RuntimeHandleKind {
		return fmt.Errorf("h.Kind=%q: %w", h.Kind, ErrUnsupportedKind)
	}

	node := d.resolveVMNode(h)
	candidates := d.nodeList()
	if node != "" {
		candidates = []string{node}
	}
	if len(candidates) == 0 {
		return fmt.Errorf("no nexus nodes configured: %w", domain.ErrRuntimeUnavailable)
	}

	var lastErr error
	for _, n := range candidates {
		err := d.stopAndDeleteOn(ctx, n, h.ID, nil)
		if err == nil {
			d.forgetVM(h.ID)
			return nil
		}
		if len(candidates) > 1 && isPlacementSkip(err) {
			lastErr = err
			continue
		}
		if errors.Is(err, domain.ErrNotFound) {
			d.forgetVM(h.ID)
			return nil
		}
		return err
	}
	d.forgetVM(h.ID)
	if lastErr != nil && !errors.Is(lastErr, domain.ErrNotFound) {
		return lastErr
	}
	return nil
}

// stopOptions is the body of a stop request. Without one, Nexus uses the VM's
// own grace period or its default.
type stopOptions struct {
	GraceSec int `json:"grace_sec"`
}

// stopOn returns once the VM has stopped, also if it was not running. Nexus
// kills it after the grace period.
func (d *Driver) stopOn(ctx context.Context, node, vmID string, opts *stopOptions) error {
	client := d.http
	var body any
	if opts != nil {
		body = opts
		if grace := time.Duration(opts.GraceSec) * time.Second; grace > domain.WorkerStopGrace {
			// Nexus answers when the VM has stopped, which can take longer than
			// the usual client waits.
			client = d.streamingClient()
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, grace+30*time.Second)
			defer cancel()
		}
	}
	err := d.postJSONWith(ctx, client, node, "/v1/vms/"+vmID+"/stop", body, nil)
	if errors.Is(err, domain.ErrInvalidState) {
		return nil // not running
	}
	return err
}

// stopAndDeleteOn stops then deletes a VM. A failed stop does not prevent the
// delete, which stops a running VM itself; the stop error is only reported
// when the delete fails too. After a stop without an answer, the VM may still be
// stopping, for which Nexus can refuse the delete: that counts as the outage.
func (d *Driver) stopAndDeleteOn(ctx context.Context, node, vmID string, opts *stopOptions) error {
	stopErr := d.stopOn(ctx, node, vmID, opts)
	if errors.Is(stopErr, domain.ErrNotFound) {
		stopErr = nil
	}
	delErr := d.deleteOn(ctx, node, "/v1/vms/"+vmID)
	if delErr != nil && stopErr != nil {
		// %v: callers classify on one of the errors alone.
		if isOutage(stopErr) && !isPlacementSkip(delErr) {
			return fmt.Errorf("%w (delete also failed: %v)", stopErr, delErr)
		}
		return fmt.Errorf("%w (stop also failed: %v)", delErr, stopErr)
	}
	return delErr
}

// IsRuntimeAlive reports true when the VM's state is "running".
func (d *Driver) IsRuntimeAlive(ctx context.Context, h domain.RuntimeHandle) (bool, error) {
	if h.Kind != RuntimeHandleKind {
		return false, fmt.Errorf("h.Kind=%q: %w", h.Kind, ErrUnsupportedKind)
	}

	subCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	node := d.resolveVMNode(h)
	candidates := d.nodeList()
	if node != "" {
		candidates = []string{node}
	}
	if len(candidates) == 0 {
		return false, fmt.Errorf("no nexus nodes configured: %w", domain.ErrRuntimeUnavailable)
	}

	var lastErr error
	for _, n := range candidates {
		var vm nexusv1.Vm
		err := d.getJSONOn(subCtx, n, "/v1/vms/"+h.ID, &vm)
		if err == nil {
			d.recordVMNode(h.ID, n)
			return vm.GetState() == "running", nil
		}
		if errors.Is(err, domain.ErrNotFound) {
			lastErr = err
			continue
		}
		if len(candidates) > 1 && isPlacementSkip(err) {
			lastErr = err
			continue
		}
		return false, err
	}
	if lastErr == nil || errors.Is(lastErr, domain.ErrNotFound) {
		return false, nil
	}
	return false, lastErr
}

// CloneWorkItemVolume clones master on the Nexus node owning master.
func (d *Driver) CloneWorkItemVolume(ctx context.Context, master domain.VolumeRef, workItemID string) (domain.VolumeRef, error) {
	if master.Kind != VolumeKind {
		return domain.VolumeRef{}, fmt.Errorf("master.Kind=%q: %w", master.Kind, ErrUnsupportedKind)
	}

	body := struct {
		SourceVolumeRef string `json:"source_volume_ref"`
		Name            string `json:"name"`
	}{
		SourceVolumeRef: master.ID,
		Name:            nexusName("work-item-" + workItemID),
	}

	node := d.resolveDriveNode(master)
	candidates := d.nodeList()
	if node != "" {
		candidates = []string{node}
	}
	if len(candidates) == 0 {
		return domain.VolumeRef{}, fmt.Errorf("no nexus nodes configured: %w", domain.ErrRuntimeUnavailable)
	}

	var lastErr error
	for _, n := range candidates {
		var resp nexusv1.Drive
		err := d.postJSONOn(ctx, n, "/v1/drives/clone", body, &resp)
		if err == nil {
			d.recordDriveNode(master.ID, n)
			d.recordDriveNode(resp.GetId(), n)
			return domain.VolumeRef{Kind: VolumeKind, ID: resp.GetId(), Node: n}, nil
		}
		if len(candidates) > 1 && isPlacementSkip(err) {
			lastErr = err
			continue
		}
		return domain.VolumeRef{}, err
	}
	return domain.VolumeRef{}, lastErr
}

// DeleteVolume destroys a volume on its owning Nexus node.
func (d *Driver) DeleteVolume(ctx context.Context, v domain.VolumeRef) error {
	if v.Kind == "" && v.ID == "" {
		return nil
	}
	if v.Kind != VolumeKind {
		return fmt.Errorf("v.Kind=%q: %w", v.Kind, ErrUnsupportedKind)
	}

	node := d.resolveDriveNode(v)
	candidates := d.nodeList()
	if node != "" {
		candidates = []string{node}
	}
	if len(candidates) == 0 {
		return fmt.Errorf("no nexus nodes configured: %w", domain.ErrRuntimeUnavailable)
	}

	var lastErr error
	for _, n := range candidates {
		err := d.deleteOn(ctx, n, "/v1/drives/"+v.ID)
		if err == nil {
			d.forgetDrive(v.ID)
			return nil
		}
		if errors.Is(err, domain.ErrNotFound) {
			lastErr = err
			continue
		}
		if len(candidates) > 1 && isPlacementSkip(err) {
			lastErr = err
			continue
		}
		return err
	}
	d.forgetDrive(v.ID)
	if lastErr == nil || errors.Is(lastErr, domain.ErrNotFound) {
		return nil
	}
	return lastErr
}

// RefreshProjectMaster creates the project master drive on the first healthy
// Nexus node supporting drives and pins the project master ref to that node.
func (d *Driver) RefreshProjectMaster(ctx context.Context, projectID, _ string) error {
	d.mu.Lock()
	if _, ok := d.masters[projectID]; ok {
		d.mu.Unlock()
		return nil
	}
	d.mu.Unlock()

	nodes := d.nodeList()
	if len(nodes) == 0 {
		return fmt.Errorf("no nexus nodes configured: %w", domain.ErrRuntimeUnavailable)
	}

	body := struct {
		Name      string `json:"name"`
		Size      string `json:"size"`
		MountPath string `json:"mount_path"`
	}{
		Name:      nexusName("project-master-" + projectID),
		Size:      "1Gi",
		MountPath: "/work",
	}

	var (
		selectedNode string
		driveID      string
		lastErr      error
	)
	for _, node := range nodes {
		var resp nexusv1.Drive
		if err := d.postJSONOn(ctx, node, "/v1/drives", body, &resp); err != nil {
			if isPlacementSkip(err) {
				lastErr = err
				log.Debug("nexus master placement skipped node", "node", node, "err", err)
				continue
			}
			return fmt.Errorf("create master drive for %s: %w", projectID, err)
		}
		selectedNode = node
		driveID = resp.GetId()
		break
	}
	if selectedNode == "" {
		return fmt.Errorf("create master drive for %s (%v): %w", projectID, lastErr, domain.ErrRuntimeUnavailable)
	}

	ref := domain.VolumeRef{Kind: VolumeKind, ID: driveID, Node: selectedNode}
	d.mu.Lock()
	d.masters[projectID] = ref
	d.driveNodes[driveID] = selectedNode
	d.mu.Unlock()
	return nil
}

// GetProjectMasterRef returns the VolumeRef for projectID's current master.
func (d *Driver) GetProjectMasterRef(projectID string) domain.VolumeRef {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.masters[projectID]
}
