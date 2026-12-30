// SPDX-License-Identifier: Apache-2.0
package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	nexusv1 "github.com/Work-Fort/Proto/gen/go/workfort/nexus/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"
)

func workerJobPath(itemID, jobID, suffix string) string {
	return itemPath(itemID, "/jobs/"+url.PathEscape(jobID)+suffix)
}

// protoCall sends in, unless it is nil, and reads the answer into out, both as
// ProtoJSON.
func (c *APIClient) protoCall(ctx context.Context, method, path string, in, out proto.Message) error {
	var body any
	if in != nil {
		raw, err := wire.Marshal(in)
		if err != nil {
			return fmt.Errorf("marshal request: %w", err)
		}
		body = json.RawMessage(raw)
	}
	raw, err := c.DoJSON(ctx, method, path, body, nil)
	if err != nil {
		return err
	}
	if err := wire.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("the answer is not a %s: %w", out.ProtoReflect().Descriptor().Name(), err)
	}
	return nil
}

// RunWorkerJob submits a job for the caller's own work item and returns without
// waiting for it. With an idempotency key, the call can be repeated safely.
func (c *APIClient) RunWorkerJob(ctx context.Context, itemID string, req *flowv1.RunWorkerJobRequest) (*flowv1.WorkerJob, error) {
	var j flowv1.WorkerJob
	if err := c.protoCall(ctx, http.MethodPost, itemPath(itemID, "/jobs"), req, &j); err != nil {
		return nil, err
	}
	return &j, nil
}

// ListWorkerJobs returns the jobs the item's workers ran, oldest first.
func (c *APIClient) ListWorkerJobs(ctx context.Context, itemID string) (*flowv1.ListWorkerJobsResponse, error) {
	var res flowv1.ListWorkerJobsResponse
	if err := c.protoCall(ctx, http.MethodGet, itemPath(itemID, "/jobs"), nil, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// GetWorkerJob returns a job, once it has ended or after wait (whole seconds,
// at most 50).
func (c *APIClient) GetWorkerJob(ctx context.Context, itemID, jobID string, wait time.Duration) (*flowv1.WorkerJob, error) {
	path := workerJobPath(itemID, jobID, "")
	if s := int(wait / time.Second); s > 0 {
		path += "?wait_seconds=" + strconv.Itoa(s)
	}
	var j flowv1.WorkerJob
	if err := c.protoCall(ctx, http.MethodGet, path, nil, &j); err != nil {
		return nil, err
	}
	return &j, nil
}

// CancelWorkerJob cancels a job that the calling worker's attempt started. A
// running job may be returned while it still runs. The call can be repeated.
func (c *APIClient) CancelWorkerJob(ctx context.Context, itemID, jobID, spawnAttemptID string) (*flowv1.WorkerJob, error) {
	q := url.Values{"spawn_attempt_id": {spawnAttemptID}}
	var j flowv1.WorkerJob
	if err := c.protoCall(ctx, http.MethodPost, workerJobPath(itemID, jobID, "/cancel?"+q.Encode()), nil, &j); err != nil {
		return nil, err
	}
	return &j, nil
}

// WorkerJobLog opens the last tail lines (0: all) of a job step's log; step ""
// is the running or latest step. The caller closes the reader.
func (c *APIClient) WorkerJobLog(ctx context.Context, itemID, jobID, step string, tail int) (io.ReadCloser, error) {
	q := url.Values{"tail": {strconv.Itoa(tail)}}
	if step != "" {
		q.Set("step", step)
	}
	resp, err := c.Stream(ctx, workerJobPath(itemID, jobID, "/log?"+q.Encode()), "text/plain")
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// JobDetails returns a Nexus job of the item as Nexus shows it to the caller, who
// needs access to the job itself.
func (c *APIClient) JobDetails(ctx context.Context, itemID, jobID string) (*nexusv1.Job, json.RawMessage, error) {
	raw, err := c.DoJSON(ctx, http.MethodGet, workerJobPath(itemID, jobID, "/details"), nil, nil)
	if err != nil {
		return nil, nil, err
	}
	var j nexusv1.Job
	if err := wire.Unmarshal(raw, &j); err != nil {
		return nil, nil, fmt.Errorf("the answer is not a Job: %w", err)
	}
	return &j, raw, nil
}

// JobArtifactLink returns a new short-lived link to an artifact of a job. Its URL
// works like a password until it expires: don't log or store it.
func (c *APIClient) JobArtifactLink(ctx context.Context, itemID, jobID, name string) (*nexusv1.DelegatedJobArtifactLinkResponse, error) {
	q := url.Values{"name": {name}}
	var l nexusv1.DelegatedJobArtifactLinkResponse
	if err := c.protoCall(ctx, http.MethodGet, workerJobPath(itemID, jobID, "/artifact?"+q.Encode()), nil, &l); err != nil {
		return nil, err
	}
	return &l, nil
}

// OpenArtifactLink downloads from the storage that l points to, without any
// credential of Flow. The caller closes the reader and checks the file's size and
// checksum. Errors never have the URL.
func OpenArtifactLink(ctx context.Context, l *nexusv1.DelegatedJobArtifactLinkResponse) (io.ReadCloser, error) {
	fail := func(err error) error {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("download artifact %s: %w", l.GetName(), err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, l.GetUrl(), nil)
	if err != nil {
		return nil, fail(err)
	}
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		return nil, fail(err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fail(fmt.Errorf("unexpected status %d", resp.StatusCode))
	}
	return resp.Body, nil
}
