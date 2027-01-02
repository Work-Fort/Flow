// SPDX-License-Identifier: Apache-2.0
package nexus

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	nexusv1 "github.com/Work-Fort/Proto/gen/go/workfort/nexus/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/charmbracelet/log"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/feedlog"
)

// Compile-time checks: Driver implements the optional worker extensions.
var (
	_ domain.WorkerInspector    = (*Driver)(nil)
	_ domain.WorkerEventWatcher = (*Driver)(nil)
	_ domain.WorkerHeartbeater  = (*Driver)(nil)
)

// Event stream reconnect defaults.
const (
	defaultEventRetryMin         = time.Second
	defaultEventRetryMax         = time.Minute
	defaultEventUnsupportedRetry = 10 * time.Minute
)

// flexTime decodes a timestamp that may be null, empty, RFC 3339 or Unix
// seconds, so newer and older Nexus nodes both decode.
type flexTime struct{ t *time.Time }

func (f *flexTime) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "null" || s == `""` || s == "" {
		return nil
	}
	if strings.HasPrefix(s, `"`) {
		var str string
		if err := json.Unmarshal(b, &str); err != nil {
			return nil
		}
		if t, err := time.Parse(time.RFC3339Nano, str); err == nil && !t.IsZero() {
			t = t.UTC()
			f.t = &t
		}
		return nil
	}
	if n, err := strconv.ParseFloat(s, 64); err == nil && n > 0 {
		t := time.Unix(int64(n), 0).UTC()
		f.t = &t
	}
	return nil
}

// vmTime reads a time of a VM; nil when it is empty or not RFC 3339.
func vmTime(s string) *time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil || t.IsZero() {
		return nil
	}
	t = t.UTC()
	return &t
}

func (d *Driver) recordWorker(workItemID, vmName, vmID string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if vmName != "" {
		d.workerItems[vmName] = workItemID
	}
	if vmID != "" {
		d.workerItems[vmID] = workItemID
	}
}

func (d *Driver) workerItem(vmName, vmID string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if id := d.workerItems[vmName]; id != "" {
		return id
	}
	return d.workerItems[vmID]
}

// findWorker looks the worker VM up on each candidate node, and prefers one that
// runs to the remains of an earlier one on another node. It returns
// ErrNotFound only when every node answered that the VM does not exist; an
// unreachable node makes the result unknown, which is reported as an error
// so callers never mistake an outage for a vanished worker.
func (d *Driver) findWorker(ctx context.Context, candidates []string, vmName string) (*nexusv1.Vm, string, error) {
	var lastErr error
	var stopped *nexusv1.Vm // the first one that does not run
	var stoppedOn string
	for _, node := range candidates {
		vm := new(nexusv1.Vm)
		err := d.getJSONOn(ctx, node, "/v1/vms/"+url.PathEscape(vmName), vm)
		if err == nil {
			if vm.GetState() == domain.WorkerStateRunning {
				return vm, node, nil
			}
			if stopped == nil {
				stopped, stoppedOn = vm, node
			}
			continue
		}
		if errors.Is(err, domain.ErrNotFound) {
			continue
		}
		lastErr = fmt.Errorf("%s: inspect worker vm %s: %w", node, vmName, err)
	}
	if stopped != nil {
		return stopped, stoppedOn, nil
	}
	if lastErr != nil {
		return nil, "", lastErr
	}
	return nil, "", fmt.Errorf("worker vm %s: %w", vmName, domain.ErrNotFound)
}

// InspectWorker reports the live state of worker-<work item>.
func (d *Driver) InspectWorker(ctx context.Context, workItemID, nodeURL string) (domain.WorkerStatus, error) {
	if strings.TrimSpace(workItemID) == "" {
		return domain.WorkerStatus{}, fmt.Errorf("inspect missing work item id: %w", domain.ErrValidation)
	}
	candidates, err := d.workerCandidates(nodeURL)
	if err != nil {
		return domain.WorkerStatus{}, err
	}
	vmName, workName, secName := workerNames(workItemID)
	vm, node, err := d.findWorker(ctx, candidates, vmName)
	if err != nil {
		return domain.WorkerStatus{}, err
	}
	d.recordVMNode(vm.GetId(), node)
	d.recordWorker(workItemID, vmName, vm.GetId())
	st := domain.WorkerStatus{
		WorkItemID:   workItemID,
		VMName:       vmName,
		VMID:         vm.GetId(),
		Node:         node,
		State:        strings.ToLower(strings.TrimSpace(vm.GetState())),
		WorkDrive:    workName,
		SecretsDrive: secName,
		StartedAt:    vmTime(vm.GetStartedAt()),
		StoppedAt:    vmTime(vm.GetStoppedAt()),
		ExitReason:   vm.GetExitReason(),
	}
	if vm.LastExitCode != nil {
		code := int(vm.GetLastExitCode())
		st.LastExitCode = &code
	}
	return st, nil
}

// streamingClient is the driver's client without its overall timeout, for
// responses that stay open (follow logs, event streams); ctx bounds them.
func (d *Driver) streamingClient() *http.Client {
	c := *d.http
	c.Timeout = 0
	return &c
}

// logsUnsupported reports whether a status means the node has no logs (or
// events, or heartbeat) endpoint: older Nexus nodes answer 404/405/501.
func logsUnsupported(code int) bool {
	return code == http.StatusNotFound || code == http.StatusMethodNotAllowed || code == http.StatusNotImplemented
}

// WorkerLogs streams the worker VM's console logs. Nodes without the logs
// endpoint yield ErrLogsUnavailable.
func (d *Driver) WorkerLogs(ctx context.Context, workItemID, pinnedNode string, opts domain.WorkerLogsOpts) (io.ReadCloser, error) {
	if strings.TrimSpace(workItemID) == "" {
		return nil, fmt.Errorf("logs missing work item id: %w", domain.ErrValidation)
	}
	candidates, err := d.workerCandidates(pinnedNode)
	if err != nil {
		return nil, err
	}
	vmName, _, _ := workerNames(workItemID)
	vm, node, err := d.findWorker(ctx, candidates, vmName)
	if err != nil {
		return nil, err
	}
	ref := vm.GetId()
	if ref == "" {
		ref = vmName
	}
	q := url.Values{}
	if opts.Tail > 0 {
		q.Set("tail", strconv.Itoa(opts.Tail))
	}
	q.Set("follow", strconv.FormatBool(opts.Follow))
	path := "/v1/vms/" + url.PathEscape(ref) + "/logs?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, nodeURL(node, path), nil)
	if err != nil {
		return nil, err
	}
	client := d.http
	if opts.Follow {
		client = d.streamingClient()
	}
	resp, err := d.doWith(client, req)
	if err != nil {
		return nil, fmt.Errorf("nexus get worker logs: %w", transportError{err: err})
	}
	if resp.StatusCode/100 == 2 {
		return resp.Body, nil
	}
	defer resp.Body.Close()
	if logsUnsupported(resp.StatusCode) {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("nexus node %s answered %d for worker logs: %w", node, resp.StatusCode, domain.ErrLogsUnavailable)
	}
	return nil, d.statusErr(resp)
}

// HeartbeatWorker resets the worker VM's idle timer on its node
// (POST /v1/vms/{id}/heartbeat). A 404 also covers a VM that was removed since
// it was inspected; the next liveness check finds that out.
func (d *Driver) HeartbeatWorker(ctx context.Context, st domain.WorkerStatus) error {
	candidates, err := d.workerCandidates(st.Node)
	if err != nil {
		return err
	}
	ref := st.VMID
	if ref == "" {
		ref = st.VMName
	}
	if ref == "" || st.Node == "" {
		return fmt.Errorf("heartbeat needs a vm and its node: %w", domain.ErrValidation)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, nodeURL(candidates[0], "/v1/vms/"+url.PathEscape(ref)+"/heartbeat"), nil)
	if err != nil {
		return err
	}
	resp, err := d.do(req)
	if err != nil {
		return fmt.Errorf("nexus worker heartbeat: %w", transportError{err: err})
	}
	defer resp.Body.Close()
	if logsUnsupported(resp.StatusCode) {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("nexus node %s answered %d for a worker heartbeat: %w", st.Node, resp.StatusCode, domain.ErrWorkerHeartbeatUnsupported)
	}
	if resp.StatusCode/100 != 2 {
		return d.statusErr(resp)
	}
	return nil
}

// WatchWorkerEvents follows the Nexus VM event stream (GET /v1/vms/events,
// server-sent events) on every candidate node and forwards exited/reaped
// events for worker VMs. Each node reconnects with backoff; a node without
// the endpoint is retried rarely. The channel closes when ctx ends.
func (d *Driver) WatchWorkerEvents(ctx context.Context, nodeURL string) (<-chan domain.WorkerEvent, error) {
	if nodeURL != "" || d.cfg.Gate == nil {
		if _, err := d.workerCandidates(nodeURL); err != nil {
			return nil, err
		}
	}
	ch := make(chan domain.WorkerEvent, 16)
	go func() {
		defer close(ch)
		var wg sync.WaitGroup
		defer wg.Wait()
		watched := map[string]context.CancelFunc{}
		for ctx.Err() == nil {
			changed := d.live.Load().changed
			nodes, _ := d.workerCandidates(nodeURL) // none for now is fine
			for node, stop := range watched {
				if !slices.Contains(nodes, node) {
					stop()
					delete(watched, node)
				}
			}
			for _, node := range nodes {
				if watched[node] != nil {
					continue
				}
				nctx, stop := context.WithCancel(ctx)
				watched[node] = stop
				wg.Go(func() {
					defer stop()
					d.watchNode(nctx, node, ch)
				})
			}
			select {
			case <-ctx.Done():
			case <-changed:
			}
		}
	}()
	return ch, nil
}

func (d *Driver) watchNode(ctx context.Context, node string, ch chan<- domain.WorkerEvent) {
	minWait := cmpDur(d.eventRetryMin, defaultEventRetryMin)
	maxWait := cmpDur(d.eventRetryMax, defaultEventRetryMax)
	unsupportedWait := cmpDur(d.eventUnsupportedRetry, defaultEventUnsupportedRetry)
	wait := minWait
	for ctx.Err() == nil {
		connected, err := d.streamEvents(ctx, node, ch)
		if ctx.Err() != nil {
			return
		}
		if connected {
			wait = minWait
		}
		next := wait
		if errors.Is(err, domain.ErrWorkerEventsUnsupported) {
			log.Debug("nexus node has no vm event stream; relying on liveness sweep", "node", node)
			next = unsupportedWait
		} else {
			log.Debug("nexus vm event stream ended; reconnecting", "node", node, "err", err, "wait", next)
			wait = min(wait*2, maxWait)
		}
		t := time.NewTimer(next)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

func cmpDur(v, def time.Duration) time.Duration {
	if v > 0 {
		return v
	}
	return def
}

// streamEvents reads one event stream connection until it ends. connected
// reports whether the stream was established.
func (d *Driver) streamEvents(ctx context.Context, node string, ch chan<- domain.WorkerEvent) (connected bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, nodeURL(node, "/v1/vms/events"), nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := d.doWith(d.streamingClient(), req)
	if err != nil {
		return false, transportError{err: err}
	}
	defer resp.Body.Close()
	if logsUnsupported(resp.StatusCode) {
		return false, domain.ErrWorkerEventsUnsupported
	}
	if resp.StatusCode/100 != 2 {
		return false, d.statusErr(resp)
	}
	err = parseSSE(resp.Body, func(eventType string, data []byte) bool {
		ev, ok := d.decodeWorkerEvent(node, eventType, data)
		if !ok {
			return true
		}
		select {
		case ch <- ev:
			return true
		case <-ctx.Done():
			return false
		}
	})
	if err == nil {
		err = io.EOF
	}
	return true, err
}

// parseSSE calls fn for each dispatched server-sent event until the stream
// ends or fn returns false.
func parseSSE(r io.Reader, fn func(eventType string, data []byte) bool) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	var eventType string
	var data []string
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			if len(data) > 0 && !fn(eventType, []byte(strings.Join(data, "\n"))) {
				return nil
			}
			eventType, data = "", nil
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			eventType = value
		case "data":
			data = append(data, value)
		}
	}
	return sc.Err()
}

// Keys of VmEvent.metadata that bind an event to one worker and carry the receipt
// for its unpushed work. Proto has no fields for them.
const (
	metaFortID         = "fort_id"
	metaWorkerRunID    = "worker_run_id"
	metaSpawnAttemptID = "spawn_attempt_id"
	metaCheckpoint     = "checkpoint_receipt"
)

// addEventMetadata adds what an event's metadata says about the worker. A value
// that is not text counts as empty, so a malformed receipt fails its check
// (domain.VerifyCheckpoint).
func addEventMetadata(ev *domain.WorkerEvent, meta *structpb.Struct) {
	text := func(s *structpb.Struct, key string) string {
		return strings.TrimSpace(s.GetFields()[key].GetStringValue())
	}
	ev.FortID, ev.RunID, ev.SpawnAttemptID = text(meta, metaFortID), text(meta, metaWorkerRunID), text(meta, metaSpawnAttemptID)
	receipt := meta.GetFields()[metaCheckpoint].GetStructValue()
	if receipt == nil {
		return
	}
	ev.Checkpoint = &domain.CheckpointReceipt{
		Status: text(receipt, "status"), WorkItemID: text(receipt, "work_item_id"), Branch: text(receipt, "branch"),
		CommitSHA: text(receipt, "commit_sha"), Reason: text(receipt, "reason"), SavedAt: text(receipt, "saved_at"),
	}
}

// decodeWorkerEvent maps one Nexus VM event to a WorkerEvent; only exited,
// reaped, preempted and interrupted events of worker VMs pass. Events are read
// with their Proto type (workfort.nexus.v1.VmEvent, sent by Nexus as ProtoJSON);
// the names older Nexus nodes used (name, last_exit_code, exit_reason, time,
// Unix-second timestamps) are still read. An event that can't be read is logged.
func (d *Driver) decodeWorkerEvent(node, eventType string, data []byte) (domain.WorkerEvent, bool) {
	var m nexusv1.VmEvent
	protoErr := wire.Unmarshal(data, &m)
	var raw struct {
		Type         string   `json:"type"`
		Event        string   `json:"event"`
		VMID         string   `json:"vm_id"`
		VMName       string   `json:"vm_name"`
		Name         string   `json:"name"`
		ExitCode     *int     `json:"exit_code"`
		LastExitCode *int     `json:"last_exit_code"`
		Reason       string   `json:"reason"`
		ExitReason   string   `json:"exit_reason"`
		Timestamp    flexTime `json:"timestamp"`
		Time         flexTime `json:"time"`
	}
	var typeErr *json.UnmarshalTypeError
	if err := json.Unmarshal(data, &raw); err != nil && !errors.As(err, &typeErr) {
		feedlog.Unparsed(feedlog.NexusVMEvents, eventType, err, "node", node)
		return domain.WorkerEvent{}, false
	}
	typ := normalizeEventType(eventType)
	if typ == "" || typ == "message" {
		typ = normalizeEventType(firstNonEmpty(m.GetType(), raw.Type))
	}
	if typ == "" {
		typ = normalizeEventType(raw.Event)
	}
	if protoErr != nil {
		feedlog.Unparsed(feedlog.NexusVMEvents, typ, protoErr, "node", node)
	}
	switch typ {
	case domain.WorkerEventExited, domain.WorkerEventReaped, domain.WorkerEventPreempted, domain.WorkerEventInterrupted:
	default:
		return domain.WorkerEvent{}, false
	}
	vmID := firstNonEmpty(m.GetVmId(), raw.VMID)
	name := firstNonEmpty(m.GetVmName(), raw.VMName, raw.Name)
	itemID := d.workerItem(name, vmID)
	if itemID == "" && !strings.HasPrefix(name, "worker-") {
		return domain.WorkerEvent{}, false // not a worker VM
	}
	ev := domain.WorkerEvent{
		Type: typ, VMName: name, VMID: vmID, WorkItemID: itemID, Node: node,
		Reason: firstNonEmpty(m.GetReason(), raw.Reason, raw.ExitReason), Timestamp: time.Now().UTC(),
	}
	switch {
	case m.ExitCode != nil:
		code := int(m.GetExitCode())
		ev.ExitCode = &code
	case raw.ExitCode != nil:
		ev.ExitCode = raw.ExitCode
	default:
		ev.ExitCode = raw.LastExitCode
	}
	switch {
	case m.GetTimestamp().IsValid() && m.GetTimestamp().AsTime().Unix() > 0:
		ev.Timestamp = m.GetTimestamp().AsTime().UTC()
	case raw.Timestamp.t != nil:
		ev.Timestamp = *raw.Timestamp.t
	case raw.Time.t != nil:
		ev.Timestamp = *raw.Time.t
	}
	addEventMetadata(&ev, m.GetMetadata())
	return ev, true
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func normalizeEventType(t string) string {
	t = strings.ToLower(strings.TrimSpace(t))
	for _, p := range []string{"vm.", "vm_", "vm-"} {
		t = strings.TrimPrefix(t, p)
	}
	return t
}
