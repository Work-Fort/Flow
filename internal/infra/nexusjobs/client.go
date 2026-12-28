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
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/runtime/nexus"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

// Config addresses the Nexus job API.
type Config struct {
	// BaseURL is the scheduler's listener, e.g. https://nexus.example:7070.
	// It is the default Nexus of a job.
	BaseURL string
	// Brokers are the other Nexus daemons that jobs may be sent to (see
	// ForURLFor), with the same credentials. Replays are asked of them too.
	Brokers []Broker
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

// Broker is a Nexus that only takes the jobs of some projects and instances.
type Broker struct {
	URL string
	// Scopes are the IDs of these projects (prj_...) and instances (ins_...).
	Scopes []string
}

// Client implements domain.NexusJobs.
type Client struct {
	cfg     Config
	base    string
	jobURLs []string            // where ForURL may go: the default Nexus, then the brokers
	scopes  map[string][]string // the scopes of each broker by its URL
	nodes   []string            // where a subscription may live: jobURLs and cfg.NodeURLs
	http    *http.Client
}

var (
	_ domain.NexusJobs       = (*Client)(nil)
	_ domain.NexusJobsRouter = (*Client)(nil)
	_ domain.NexusWebBase    = (*Client)(nil)
)

// WebBaseURL returns the Nexus URL the client calls; relative job links in
// Nexus events resolve against it.
func (c *Client) WebBaseURL() string { return c.base }

// apiTimeout bounds one API call; artifact downloads are bounded by the
// caller's context instead.
const apiTimeout = 30 * time.Second

// New returns a client; no network I/O happens here.
func New(cfg Config) (*Client, error) {
	base := domain.NormalizeNexusURL(cfg.BaseURL)
	if base == "" {
		return nil, errors.New("nexus jobs: base URL is empty")
	}
	c := &Client{cfg: cfg, base: base, jobURLs: []string{base}, scopes: map[string][]string{}}
	for _, b := range cfg.Brokers {
		u := domain.NormalizeNexusURL(b.URL)
		switch {
		case u == base:
			return nil, fmt.Errorf("nexus jobs: %q is the default Nexus, which takes the jobs of every project; it can't be listed again or have a scope", u)
		case len(b.Scopes) == 0:
			return nil, fmt.Errorf("nexus jobs: %q has no scope: name the projects or instances whose jobs it takes", u)
		}
		for _, id := range b.Scopes {
			if !isScope(id) {
				return nil, fmt.Errorf("nexus jobs: scope %q of %q is not a project ID (prj_...) or an instance ID (ins_...)", id, u)
			}
		}
		if _, ok := c.scopes[u]; !ok {
			c.jobURLs = append(c.jobURLs, u)
		}
		c.scopes[u] = append(c.scopes[u], b.Scopes...)
	}
	for _, u := range c.jobURLs {
		p, err := url.Parse(u)
		if err != nil {
			return nil, fmt.Errorf("nexus jobs: base URL: %w", err)
		}
		if (p.Scheme != "https" && p.Scheme != "http") || p.Host == "" {
			return nil, fmt.Errorf("nexus jobs: base URL %q is not an http(s) URL", p.Redacted())
		}
	}
	c.nodes = uniqueURLs(slices.Concat(c.jobURLs, cfg.NodeURLs))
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

// isScope reports whether id is a prefixed project or instance ID.
func isScope(id string) bool {
	for _, prefix := range []string{domain.ProjectIDPrefix, domain.InstanceIDPrefix} {
		if rest, ok := strings.CutPrefix(id, prefix); ok && rest != "" {
			return true
		}
	}
	return false
}

// ForURLFor implements domain.NexusJobsRouter.
func (c *Client) ForURLFor(baseURL, projectID, instanceID string) (domain.NexusJobs, error) {
	routed, err := c.ForURL(baseURL)
	if err != nil {
		return nil, err
	}
	u := domain.NormalizeNexusURL(baseURL)
	if u == "" || u == c.jobURLs[0] {
		return routed, nil
	}
	for _, id := range []string{projectID, instanceID} {
		if id != "" && slices.Contains(c.scopes[u], id) {
			return routed, nil
		}
	}
	return nil, fmt.Errorf("%w: nexus_url %q does not take jobs of this instance or its project: the daemon's --nexus-jobs-url does not name them for it", domain.ErrPermissionDenied, u)
}

// ForURL implements domain.NexusJobsRouter: only BaseURL and the brokers are
// allowed, compared as whole URLs.
func (c *Client) ForURL(baseURL string) (domain.NexusJobs, error) {
	u := domain.NormalizeNexusURL(baseURL)
	if u == "" {
		u = c.jobURLs[0]
	}
	if !slices.Contains(c.jobURLs, u) {
		return nil, fmt.Errorf("%w: nexus_url %q is not one of the daemon's --nexus-jobs-url", domain.ErrValidation, u)
	}
	routed := *c
	routed.base = u
	return &routed, nil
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

// jobStatus reads the parts of a job answer that Flow uses.
func jobStatus(j *nexusv1.Job) (*domain.NexusJobStatus, error) {
	run := j.GetRun().GetFields()
	st := &domain.NexusJobStatus{
		ID: j.GetId(), State: j.GetState(), Error: j.GetError(), ErrorDetail: run["error_detail"].GetStringValue(),
		Build: j.GetSpec().GetBuild() != nil,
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

// ReplayWebhook implements domain.NexusJobs. It asks its own URL first,
// then the other nodes until one has the subscription.
func (c *Client) ReplayWebhook(ctx context.Context, subscriptionID, after string) (int, error) {
	path := "/v1/admin/webhooks/" + url.PathEscape(subscriptionID) + "/replay"
	if after != "" {
		path += "?after=" + url.QueryEscape(after)
	}
	var errs []error
	for _, node := range uniqueURLs(append([]string{c.base}, c.nodes...)) {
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
