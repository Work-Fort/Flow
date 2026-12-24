// SPDX-License-Identifier: Apache-2.0

// Package nexusjobs is a client of the Nexus job API (the scheduler's
// /v1/jobs and the owner's part of /v1/admin/webhooks): submit a job, read
// it, stream its artifacts and ask for a webhook replay.
package nexusjobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	nexusv1 "github.com/Work-Fort/Proto/gen/go/workfort/nexus/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/runtime/nexus"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

// Config addresses the Nexus job API.
type Config struct {
	// BaseURL is the scheduler's listener, e.g. https://nexus.example:7070.
	BaseURL string
	// NodeURLs are the other Nexus nodes. A webhook subscription lives on
	// one node, so a replay BaseURL refuses is asked of these too.
	NodeURLs []string
	// Token is a bearer API key; TokenFile, when set, is read on every
	// request instead, so a rotated key is picked up.
	Token     string
	TokenFile string
	// TLS enables mTLS and a custom CA bundle.
	TLS nexus.TLSConfig
}

// Client implements domain.NexusJobs.
type Client struct {
	cfg   Config
	base  string
	nodes []string // cfg.NodeURLs without base
	http  *http.Client
}

var (
	_ domain.NexusJobs    = (*Client)(nil)
	_ domain.NexusWebBase = (*Client)(nil)
)

// WebBaseURL returns the Nexus URL the client calls; relative job links in
// Nexus events resolve against it.
func (c *Client) WebBaseURL() string { return c.base }

// apiTimeout bounds one API call; artifact downloads are bounded by the
// caller's context instead.
const apiTimeout = 30 * time.Second

// New returns a client; no network I/O happens here.
func New(cfg Config) (*Client, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		return nil, errors.New("nexus jobs: base URL is empty")
	}
	if _, err := url.Parse(base); err != nil {
		return nil, fmt.Errorf("nexus jobs: base URL: %w", err)
	}
	c := &Client{cfg: cfg, base: base}
	for _, n := range cfg.NodeURLs {
		n = strings.TrimRight(strings.TrimSpace(n), "/")
		if n != "" && n != base && !slices.Contains(c.nodes, n) {
			c.nodes = append(c.nodes, n)
		}
	}
	if cfg.TLS.ClientCertFile != "" || cfg.TLS.ClientKeyFile != "" || cfg.TLS.CACertFile != "" {
		hc, err := nexus.NewTLSHTTPClient(cfg.TLS, 24*time.Hour)
		if err != nil {
			return nil, fmt.Errorf("nexus jobs: %w", err)
		}
		c.http = hc
	} else {
		c.http = &http.Client{}
	}
	return c, nil
}

func (c *Client) token() string {
	if f := strings.TrimSpace(c.cfg.TokenFile); f != "" {
		if b, err := os.ReadFile(f); err == nil {
			return strings.TrimSpace(string(b))
		}
	}
	return strings.TrimSpace(c.cfg.Token)
}

func (c *Client) request(ctx context.Context, method, path string, body []byte) (*http.Response, error) {
	return c.requestOn(ctx, c.base, method, path, body)
}

func (c *Client) requestOn(ctx context.Context, base, method, path string, body []byte) (*http.Response, error) {
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, r)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if tok := c.token(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	return c.http.Do(req)
}

// statusError maps a failed answer to a domain error; the body is shortened
// and never carries the request.
func statusError(resp *http.Response, what string) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	msg := strings.Join(strings.Fields(string(b)), " ")
	if len(msg) > 400 {
		msg = msg[:400] + "…"
	}
	err := fmt.Errorf("nexus %s: HTTP %d: %s", what, resp.StatusCode, msg)
	switch resp.StatusCode {
	case http.StatusNotFound:
		return fmt.Errorf("%w: %w", domain.ErrNotFound, err)
	case http.StatusConflict:
		return fmt.Errorf("%w: %w", domain.ErrAlreadyExists, err)
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return fmt.Errorf("%w: %w", domain.ErrValidation, err)
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("%w: %w", domain.ErrPermissionDenied, err)
	}
	return err
}

func (c *Client) doJSON(ctx context.Context, method, path string, body []byte, ok int, what string, out any) error {
	return c.doJSONOn(ctx, c.base, method, path, body, ok, what, out)
}

func (c *Client) doJSONOn(ctx context.Context, base, method, path string, body []byte, ok int, what string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	resp, err := c.requestOn(ctx, base, method, path, body)
	if err != nil {
		return fmt.Errorf("nexus %s: %w", what, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != ok && (resp.StatusCode < 200 || resp.StatusCode > 299) {
		return statusError(resp, what)
	}
	if out == nil {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("nexus %s: read answer: %w", what, err)
	}
	if err := svcclient.Decode(data, out); err != nil {
		return fmt.Errorf("nexus %s: decode answer: %w", what, err)
	}
	return nil
}

// job is the part of Nexus's job record (GET /v1/jobs/{id}) Flow reads.
type job struct {
	ID    string            `json:"id"`
	State string            `json:"state"`
	Error string            `json:"error"`
	Links map[string]string `json:"links"`
	// RemoteDevices are the job's remote device leases.
	RemoteDevices json.RawMessage `json:"remote_devices"`
	Spec          struct {
		Build json.RawMessage `json:"build"`
	} `json:"spec"`
	Run struct {
		ErrorDetail string `json:"error_detail"`
		Build       *struct {
			Artifacts        []domain.NexusArtifact `json:"artifacts"`
			Collected        bool                   `json:"collected"`
			ArtifactsRemoved bool                   `json:"artifacts_removed"`
			Commit           string                 `json:"commit"`
		} `json:"build"`
		// SinkReceipt is a nexusv1.OutputSinkReceipt.
		SinkReceipt json.RawMessage `json:"sink_receipt"`
	} `json:"run"`
}

func (j *job) status() *domain.NexusJobStatus {
	st := &domain.NexusJobStatus{
		ID: j.ID, State: j.State, Error: j.Error, ErrorDetail: j.Run.ErrorDetail,
		Build:         len(j.Spec.Build) > 0 && string(j.Spec.Build) != "null",
		Links:         j.Links,
		RemoteDevices: nexus.ParseRemoteDeviceLeases(j.RemoteDevices),
	}
	if b := j.Run.Build; b != nil {
		st.Build = true
		st.Artifacts = b.Artifacts
		st.ArtifactsCollected = b.Collected || len(b.Artifacts) > 0
		st.ArtifactsRemoved = b.ArtifactsRemoved
		st.Commit = b.Commit
	}
	if raw := j.Run.SinkReceipt; len(raw) > 0 && string(raw) != "null" {
		var r nexusv1.OutputSinkReceipt
		if err := wire.Unmarshal(raw, &r); err != nil {
			log.Warn("nexus job has a sink receipt that cannot be read", "job", j.ID, "err", err)
		} else {
			st.SinkReceipt = &domain.NexusSinkReceipt{Type: r.GetType(), Ref: r.GetRef(), Digest: r.GetDigest()}
		}
	}
	return st
}

// SubmitJob implements domain.NexusJobs.
func (c *Client) SubmitJob(ctx context.Context, spec json.RawMessage) (*domain.NexusJobStatus, error) {
	var j job
	if err := c.doJSON(ctx, http.MethodPost, "/v1/jobs", spec, http.StatusCreated, "submit job", &j); err != nil {
		return nil, err
	}
	return j.status(), nil
}

// GetJob implements domain.NexusJobs.
func (c *Client) GetJob(ctx context.Context, jobID string) (*domain.NexusJobStatus, error) {
	var j job
	if err := c.doJSON(ctx, http.MethodGet, "/v1/jobs/"+url.PathEscape(jobID), nil, http.StatusOK, "get job", &j); err != nil {
		return nil, err
	}
	return j.status(), nil
}

// OpenArtifact implements domain.NexusJobs.
func (c *Client) OpenArtifact(ctx context.Context, jobID, name string) (io.ReadCloser, error) {
	resp, err := c.request(ctx, http.MethodGet, "/v1/jobs/"+url.PathEscape(jobID)+"/artifacts/content?name="+url.QueryEscape(name), nil)
	if err != nil {
		return nil, fmt.Errorf("nexus get artifact: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		return nil, statusError(resp, "get artifact")
	}
	return resp.Body, nil
}

// maxStepLog bounds what is read of one step log.
const maxStepLog = 8 << 20

// StepLog implements domain.NexusJobs.
func (c *Client) StepLog(ctx context.Context, jobID, step string, tail int) (*domain.NexusStepLog, error) {
	ctx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	path := "/v1/jobs/" + url.PathEscape(jobID) + "/steps/" + url.PathEscape(step) + "/log"
	if tail > 0 {
		path += "?tail=" + strconv.Itoa(tail)
	}
	resp, err := c.request(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, fmt.Errorf("nexus get step log: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, statusError(resp, "get step log")
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxStepLog+1))
	if err != nil {
		return nil, fmt.Errorf("nexus get step log: %w", err)
	}
	cut := len(b) > maxStepLog
	if cut {
		b = b[:maxStepLog]
	}
	return &domain.NexusStepLog{
		Text:      strings.ToValidUTF8(string(b), "\uFFFD"),
		Truncated: cut || resp.Header.Get("X-Output-Truncated") == "true",
	}, nil
}

// ReplayWebhook implements domain.NexusJobs. It asks BaseURL first, then the
// other nodes until one has the subscription.
func (c *Client) ReplayWebhook(ctx context.Context, subscriptionID, after string) (int, error) {
	path := "/v1/admin/webhooks/" + url.PathEscape(subscriptionID) + "/replay"
	if after != "" {
		path += "?after=" + url.QueryEscape(after)
	}
	var errs []error
	for _, node := range append([]string{c.base}, c.nodes...) {
		var out nexusv1.ReplayWebhookResponse
		err := c.doJSONOn(ctx, node, http.MethodPost, path, nil, http.StatusAccepted, "replay webhook", &out)
		if err == nil {
			return int(out.GetQueued()), nil
		}
		errs = append(errs, fmt.Errorf("%s: %w", node, err))
		if ctx.Err() != nil {
			break
		}
	}
	return 0, errors.Join(errs...)
}
