// SPDX-License-Identifier: Apache-2.0
package docker

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Compile-time check: Flow's liveness sweep and log views need the inspector.
var _ domain.WorkerInspector = (*Driver)(nil)

// InspectWorker reports the live state of a work item's container.
func (d *Driver) InspectWorker(ctx context.Context, workItemID, _ string) (domain.WorkerStatus, error) {
	if err := checkWorkItemID(workItemID); err != nil {
		return domain.WorkerStatus{}, err
	}
	container, workspace := resourceNames(workItemID)
	info, err := d.inspect(ctx, container)
	if err != nil {
		return domain.WorkerStatus{}, fmt.Errorf("inspect %s: %w", container, err)
	}
	st := domain.WorkerStatus{
		WorkItemID: workItemID,
		VMName:     container,
		VMID:       info.ID,
		Node:       nodeName,
		State:      info.State.Status,
		WorkDrive:  workspace,
		StartedAt:  timePtr(info.State.StartedAt),
	}
	if domain.WorkerStateDead(st.State) {
		st.StoppedAt = timePtr(info.State.FinishedAt)
		st.LastExitCode = &info.State.ExitCode
		st.ExitReason = info.State.Error
		if info.State.OOMKilled {
			st.ExitReason = "out of memory"
		}
	}
	return st, nil
}

// timePtr maps the engine's zero timestamp ("never") to nil.
func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// WorkerLogs streams a worker container's combined stdout and stderr.
func (d *Driver) WorkerLogs(ctx context.Context, workItemID, _ string, opts domain.WorkerLogsOpts) (io.ReadCloser, error) {
	if err := checkWorkItemID(workItemID); err != nil {
		return nil, err
	}
	container, _ := resourceNames(workItemID)
	q := url.Values{"stdout": {"1"}, "stderr": {"1"}}
	if opts.Tail > 0 {
		q.Set("tail", strconv.Itoa(opts.Tail))
	}
	if opts.Follow {
		q.Set("follow", "1")
	}
	resp, err := d.engine.stream(ctx, http.MethodGet, "/containers/"+container+"/logs", q, "", nil)
	if err != nil {
		return nil, fmt.Errorf("logs of %s: %w", container, err)
	}
	return &logReader{body: resp.Body}, nil
}

// logReader strips the engine's stream framing: workers have no TTY, so every
// chunk is preceded by an 8-byte header whose last 4 bytes are its length.
type logReader struct {
	body      io.ReadCloser
	remaining uint32
}

func (r *logReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for r.remaining == 0 {
		var header [8]byte
		if _, err := io.ReadFull(r.body, header[:]); err != nil {
			return 0, err
		}
		r.remaining = binary.BigEndian.Uint32(header[4:])
	}
	if uint64(len(p)) > uint64(r.remaining) {
		p = p[:r.remaining]
	}
	n, err := r.body.Read(p)
	r.remaining -= uint32(n)
	return n, err
}

func (r *logReader) Close() error { return r.body.Close() }
