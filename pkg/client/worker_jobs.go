// SPDX-License-Identifier: Apache-2.0
package client

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// RunWorkerJobRequest asks Flow to run commands as a Nexus job for the
// caller's own work item.
type RunWorkerJobRequest struct {
	Commands       []string          `json:"commands"`
	Commit         string            `json:"commit"`
	Branch         string            `json:"branch,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	Profile        string            `json:"profile,omitempty"`
	Large          bool              `json:"large,omitempty"`
	SpawnAttemptID string            `json:"spawn_attempt_id,omitempty"`
}

// WorkerJobArtifact is a file a job left.
type WorkerJobArtifact struct {
	Name   string `json:"name"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// WorkerJob is a Nexus job that an item's worker ran through Flow.
type WorkerJob struct {
	JobID      string              `json:"job_id"`
	WorkItemID string              `json:"work_item_id"`
	State      string              `json:"state"`
	Ended      bool                `json:"ended"`
	Succeeded  bool                `json:"succeeded"`
	Error      string              `json:"error,omitempty"`
	Commit     string              `json:"commit"`
	WebURL     string              `json:"web_url,omitempty"`
	Artifacts  []WorkerJobArtifact `json:"artifacts"`
	CreatedAt  time.Time           `json:"created_at"`
	UpdatedAt  time.Time           `json:"updated_at"`
}

func workerJobPath(itemID, jobID, suffix string) string {
	return itemPath(itemID, "/jobs/"+url.PathEscape(jobID)+suffix)
}

// RunWorkerJob submits a job and returns without waiting for it.
func (c *APIClient) RunWorkerJob(ctx context.Context, itemID string, req RunWorkerJobRequest) (*WorkerJob, error) {
	var j WorkerJob
	if _, err := c.DoJSON(ctx, http.MethodPost, itemPath(itemID, "/jobs"), req, &j); err != nil {
		return nil, err
	}
	return &j, nil
}

// ListWorkerJobs returns the jobs the item's workers ran, oldest first.
func (c *APIClient) ListWorkerJobs(ctx context.Context, itemID string) ([]WorkerJob, error) {
	var jobs []WorkerJob
	_, err := c.DoJSON(ctx, http.MethodGet, itemPath(itemID, "/jobs"), nil, &jobs)
	return jobs, err
}

// GetWorkerJob returns a job, once it has ended or after wait (whole seconds,
// at most 50).
func (c *APIClient) GetWorkerJob(ctx context.Context, itemID, jobID string, wait time.Duration) (*WorkerJob, error) {
	path := workerJobPath(itemID, jobID, "")
	if s := int(wait / time.Second); s > 0 {
		path += "?wait_seconds=" + strconv.Itoa(s)
	}
	var j WorkerJob
	if _, err := c.DoJSON(ctx, http.MethodGet, path, nil, &j); err != nil {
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

// OpenWorkerJobArtifact opens an artifact of a job. The caller closes the
// reader and checks the artifact's size and checksum.
func (c *APIClient) OpenWorkerJobArtifact(ctx context.Context, itemID, jobID, name string) (io.ReadCloser, error) {
	q := url.Values{"name": {name}}
	resp, err := c.Stream(ctx, workerJobPath(itemID, jobID, "/artifact?"+q.Encode()), "*/*")
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("download artifact %s: unexpected status %d", name, resp.StatusCode)
	}
	return resp.Body, nil
}
