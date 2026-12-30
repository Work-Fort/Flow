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
	"strings"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/log"

	nexusv1 "github.com/Work-Fort/Proto/gen/go/workfort/nexus/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/runtime/nexus"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
	"github.com/Work-Fort/Flow/internal/nexustrust"
)

// Config says how Client authenticates; Configure says where.
type Config struct {
	// Token is a bearer API key; TokenFile, when set, is read on every
	// request instead, so a rotated key is picked up. Without a key in it,
	// nothing is sent.
	Token     string
	TokenFile string
	// TLS enables mTLS and a custom CA bundle.
	TLS nexus.TLSConfig
	// Gate, if set, is asked before every request.
	Gate *nexustrust.Gate
}

// Client implements domain.NexusJobs. Without Configure it knows no Nexus.
type Client struct {
	cfg Config
	// base is the Nexus of a client from ForURL; empty is the default one.
	base string
	live *atomic.Pointer[domain.NexusSettings]
	http *http.Client
	// replays has the approvals for webhook replays.
	replays *http.Client
}

var (
	_ domain.NexusJobs       = (*Client)(nil)
	_ domain.NexusJobsRouter = (*Client)(nil)
	_ domain.NexusWebBase    = (*Client)(nil)
)

// WebBaseURL returns the Nexus URL the client calls; relative job links in
// Nexus events resolve against it.
func (c *Client) WebBaseURL() string {
	if c.base != "" {
		return c.base
	}
	return c.live.Load().DefaultJobsURL
}

// apiTimeout bounds one API call; artifact downloads are bounded by the
// caller's context instead.
const apiTimeout = 30 * time.Second

// New returns a client; no network I/O happens here.
func New(cfg Config) (*Client, error) {
	c := &Client{cfg: cfg, live: &atomic.Pointer[domain.NexusSettings]{}}
	c.live.Store(&domain.NexusSettings{})
	hc := &http.Client{}
	if cfg.TLS.ClientCertFile != "" || cfg.TLS.ClientKeyFile != "" || cfg.TLS.CACertFile != "" {
		var err error
		if hc, err = nexus.NewTLSHTTPClient(cfg.TLS, 24*time.Hour); err != nil {
			return nil, fmt.Errorf("nexus jobs: %w", err)
		}
	}
	hc.CheckRedirect = nexustrust.SameOrigin
	jobs, replays := *hc, *hc
	if cfg.Gate != nil {
		jobs.Transport = cfg.Gate.Transport(domain.NexusPurposeJobs, hc.Transport)
		replays.Transport = cfg.Gate.Transport(domain.NexusPurposeReplay, hc.Transport)
	}
	c.http, c.replays = &jobs, &replays
	return c, nil
}

// Configure sets the job destinations, and the nodes, which are only asked for
// replays, for c and every client from its ForURL. The settings must be canonical.
func (c *Client) Configure(s domain.NexusSettings) { c.live.Store(&s) }

// uniqueURLs normalizes urls and leaves out empty and repeated ones.
func uniqueURLs(urls []string) []string {
	var out []string
	for _, u := range urls {
		if u = domain.NormalizeNexusURL(u); u != "" && !slices.Contains(out, u) {
			out = append(out, u)
		}
	}
	return out
}

// errNoDefault refuses a job that names no Nexus when there is no default one.
var errNoDefault = fmt.Errorf("%w: the job names no nexus_url, and no default Nexus for jobs is set (default_nexus_jobs_url)", domain.ErrValidation)

// ForURLFor implements domain.NexusJobsRouter.
func (c *Client) ForURLFor(baseURL, projectID, instanceID string) (domain.NexusJobs, error) {
	routed, err := c.forURL(baseURL)
	if err != nil {
		return nil, err
	}
	if !c.live.Load().TakesJobs(routed.base, projectID, instanceID) {
		return nil, fmt.Errorf("%w: nexus_url %q does not take jobs of this instance or its project: the runtime settings (scoped_nexus_jobs_urls) do not name them for it", domain.ErrPermissionDenied, routed.base)
	}
	if g := c.cfg.Gate; g != nil && !g.Allowed(routed.base, domain.NexusPurposeJobs) {
		return nil, fmt.Errorf("%w: %w", domain.ErrRuntimeUnavailable, domain.ErrNexusBlocked)
	}
	return routed, nil
}

// ForURL implements domain.NexusJobsRouter: only the job destinations are
// allowed, compared as whole URLs.
func (c *Client) ForURL(baseURL string) (domain.NexusJobs, error) {
	routed, err := c.forURL(baseURL)
	if err != nil {
		return nil, err
	}
	return routed, nil
}

func (c *Client) forURL(baseURL string) (*Client, error) {
	live := c.live.Load()
	u := domain.NormalizeNexusURL(baseURL)
	if u == "" {
		if u = live.DefaultJobsURL; u == "" {
			return nil, errNoDefault
		}
	}
	if !slices.Contains(live.JobURLs(), u) {
		return nil, fmt.Errorf("%w: nexus_url %q is not one of the Nexus servers for jobs in the runtime settings", domain.ErrValidation, u)
	}
	routed := *c
	routed.base = u
	return &routed, nil
}

func (c *Client) token() (string, error) {
	f := strings.TrimSpace(c.cfg.TokenFile)
	if f == "" {
		return strings.TrimSpace(c.cfg.Token), nil
	}
	if b, err := os.ReadFile(f); err == nil {
		if tok := strings.TrimSpace(string(b)); tok != "" {
			return tok, nil
		}
	}
	return "", fmt.Errorf("%w: the file of the Nexus key for jobs can't be read or is empty", domain.ErrRuntimeUnavailable)
}

func (c *Client) request(ctx context.Context, method, path string, body []byte) (*http.Response, error) {
	base := c.WebBaseURL()
	if base == "" {
		return nil, errNoDefault
	}
	return c.requestOn(ctx, c.http, base, method, path, body)
}

func (c *Client) requestOn(ctx context.Context, hc *http.Client, base, method, path string, body []byte) (*http.Response, error) {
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
	tok, err := c.token()
	if err != nil {
		return nil, err
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	return hc.Do(req)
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
	base := c.WebBaseURL()
	if base == "" {
		return errNoDefault
	}
	return c.doJSONOn(ctx, c.http, base, method, path, body, ok, what, out)
}

func (c *Client) doJSONOn(ctx context.Context, hc *http.Client, base, method, path string, body []byte, ok int, what string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	resp, err := c.requestOn(ctx, hc, base, method, path, body)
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

// jobStatus reads the parts of a job answer that Flow uses.
func jobStatus(j *nexusv1.Job) (*domain.NexusJobStatus, error) {
	run := j.GetRun().GetFields()
	st := &domain.NexusJobStatus{
		ID: j.GetId(), State: j.GetState(), Error: j.GetError(), ErrorDetail: run["error_detail"].GetStringValue(),
		Build: j.GetSpec().GetBuild() != nil, HiveProjectID: j.GetHiveProjectId(), Attempt: int(j.GetAttempt()),
	}
	if b := run["build"].GetStructValue(); b != nil {
		f := b.GetFields()
		st.Build = true
		for _, v := range f["artifacts"].GetListValue().GetValues() {
			var a nexusv1.ArtifactRef
			if err := decodeValue(v, &a); err != nil {
				return nil, fmt.Errorf("nexus job %s: read artifact: %w", j.GetId(), err)
			}
			st.Artifacts = append(st.Artifacts, domain.NexusArtifact{Name: a.GetName(), Bytes: a.GetBytes(), SHA256: a.GetSha256()})
		}
		st.ArtifactsCollected = f["collected"].GetBoolValue() || len(st.Artifacts) > 0
		st.ArtifactsRemoved = f["artifacts_removed"].GetBoolValue()
		st.Commit = f["commit"].GetStringValue()
	}
	if v := run["sink_receipt"]; v.GetStructValue() != nil {
		var r nexusv1.OutputSinkReceipt
		if err := decodeValue(v, &r); err != nil {
			log.Warn("nexus job has a sink receipt that cannot be read", "job", j.GetId(), "err", err)
		} else {
			st.SinkReceipt = &domain.NexusSinkReceipt{Type: r.GetType(), Ref: r.GetRef(), Digest: r.GetDigest()}
		}
	}
	return st, nil
}

// decodeValue reads a part of Job.run that has a Proto type of its own.
func decodeValue(v *structpb.Value, out proto.Message) error {
	b, err := v.MarshalJSON()
	if err != nil {
		return err
	}
	return wire.Unmarshal(b, out)
}

// SubmitJob implements domain.NexusJobs.
func (c *Client) SubmitJob(ctx context.Context, spec json.RawMessage) (*domain.NexusJobStatus, error) {
	var j nexusv1.Job
	if err := c.doJSON(ctx, http.MethodPost, "/v1/jobs", spec, http.StatusCreated, "submit job", &j); err != nil {
		return nil, err
	}
	return jobStatus(&j)
}

// GetJob implements domain.NexusJobs.
func (c *Client) GetJob(ctx context.Context, jobID string) (*domain.NexusJobStatus, error) {
	var j nexusv1.Job
	if err := c.doJSON(ctx, http.MethodGet, "/v1/jobs/"+url.PathEscape(jobID), nil, http.StatusOK, "get job", &j); err != nil {
		return nil, err
	}
	return jobStatus(&j)
}

// CancelJob implements domain.NexusJobs.
func (c *Client) CancelJob(ctx context.Context, jobID string) (*domain.NexusJobStatus, error) {
	var j nexusv1.Job
	if err := c.doJSON(ctx, http.MethodPost, "/v1/jobs/"+url.PathEscape(jobID)+"/cancel", nil, http.StatusOK, "cancel job", &j); err != nil {
		return nil, err
	}
	return jobStatus(&j)
}

// JobRemoteDevices implements domain.NexusJobs. Nexus leases a job's devices
// when it takes the job, on the node it was submitted to.
func (c *Client) JobRemoteDevices(ctx context.Context, jobID string) ([]domain.RemoteDeviceLease, error) {
	var list nexusv1.RemoteDeviceList
	if err := c.doJSON(ctx, http.MethodGet, nexus.RemoteDevicesPath, nil, http.StatusOK, "list remote devices", &list); err != nil {
		return nil, err
	}
	return nexus.DeviceLeases(&list, func(l *nexusv1.RemoteDeviceLease) bool { return l.GetJobId() == jobID }), nil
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

// replayNodes returns the servers to ask for a replay, the default Nexus first,
// and those that may have the subscription but aren't approved for replays.
func (c *Client) replayNodes() (ask, unavailable []string) {
	live := c.live.Load()
	for _, u := range uniqueURLs(slices.Concat([]string{c.base}, live.JobURLs(), live.URLs)) {
		if g := c.cfg.Gate; g != nil && !g.Allowed(u, domain.NexusPurposeReplay) {
			unavailable = append(unavailable, u)
			continue
		}
		ask = append(ask, u)
	}
	return ask, unavailable
}

// ReplayWebhook implements domain.NexusJobs. It asks its own URL first, then the
// other servers until one has the subscription. The ones without an approval for
// replays are never asked; if no other has it, the error names them.
func (c *Client) ReplayWebhook(ctx context.Context, subscriptionID, after string) (int, error) {
	path := "/v1/admin/webhooks/" + url.PathEscape(subscriptionID) + "/replay"
	if after != "" {
		path += "?after=" + url.QueryEscape(after)
	}
	ask, unavailable := c.replayNodes()
	var errs []error
	for _, node := range ask {
		var out nexusv1.ReplayWebhookResponse
		err := c.doJSONOn(ctx, c.replays, node, http.MethodPost, path, nil, http.StatusAccepted, "replay webhook", &out)
		if err == nil {
			return int(out.GetQueued()), nil
		}
		errs = append(errs, fmt.Errorf("%s: %w", node, err))
		if ctx.Err() != nil {
			break
		}
	}
	for _, node := range unavailable {
		errs = append(errs, fmt.Errorf("%s: replays are unavailable: %w: %w", node, domain.ErrRuntimeUnavailable, domain.ErrNexusBlocked))
	}
	if len(errs) == 0 {
		return 0, fmt.Errorf("%w: no Nexus is configured", domain.ErrRuntimeUnavailable)
	}
	return 0, errors.Join(errs...)
}
