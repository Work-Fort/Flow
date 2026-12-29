// SPDX-License-Identifier: Apache-2.0
package nexusjobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	nexusv1 "github.com/Work-Fort/Proto/gen/go/workfort/nexus/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/charmbracelet/log"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

var _ domain.DelegatedNexusJobs = (*Client)(nil)

// maxDelegatedJob bounds a job answer.
const maxDelegatedJob = 8 << 20

// errNotShown is every refusal of Nexus. The viewer can't tell the reasons
// apart: that would say something about a job they may not read.
var errNotShown = fmt.Errorf("%w: Nexus doesn't show you this. You need access to the job itself; or it has no such output, was requeued since, or this Nexus can't check access yet", domain.ErrPermissionDenied)

func delegatedContext(r domain.DelegatedJobRead, op nexusv1.DelegatedJobReadOperation) (*nexusv1.DelegatedJobReadContext, error) {
	if r.Viewer.Issuer == "" || r.Viewer.Subject == "" || r.JobID == "" || r.HiveProjectID == "" || r.WorkItemID == "" || r.InstanceID == "" || r.Attempt < 1 {
		return nil, fmt.Errorf("%w: the job has no recorded project or attempt, so nobody's access to it can be checked", domain.ErrPermissionDenied)
	}
	kind := commonv1.ActingPrincipalKind_ACTING_PRINCIPAL_KIND_HUMAN
	if r.Viewer.Agent {
		kind = commonv1.ActingPrincipalKind_ACTING_PRINCIPAL_KIND_AGENT
	}
	return &nexusv1.DelegatedJobReadContext{
		ActingKind: kind, ActorIssuer: r.Viewer.Issuer, ActorSubject: r.Viewer.Subject, Operation: op,
		HiveProjectId: r.HiveProjectID, WorkItemId: r.WorkItemID, InstanceId: r.InstanceID,
		JobId: r.JobID, Attempt: int32(r.Attempt), //nolint:gosec // a count of requeues
	}, nil
}

// delegated makes one delegated call and returns at most limit bytes of its
// answer, and whether there was more. Any answer but 200 is final: nothing is
// tried again or read another way. Neither the answer nor an error of it is
// logged, as it may have a signed URL.
func (c *Client) delegated(ctx context.Context, jobID, op string, in proto.Message, limit int64) (body []byte, h http.Header, more bool, err error) {
	raw, err := wire.Marshal(in)
	if err != nil {
		return nil, nil, false, err
	}
	ctx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	// A followed redirect could turn the POST into a GET.
	noRedirect := *c
	hc := *c.http
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	noRedirect.http = &hc
	unavailable := func(err error) error {
		return fmt.Errorf("%w: nexus delegated job %s: %w", domain.ErrRuntimeUnavailable, op, err)
	}
	resp, err := noRedirect.request(ctx, http.MethodPost, "/v1/delegated/jobs/"+url.PathEscape(jobID)+"/"+op, raw)
	if err != nil {
		return nil, nil, false, unavailable(err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusOK:
	case resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests:
		return nil, nil, false, unavailable(fmt.Errorf("HTTP %d", resp.StatusCode))
	default:
		log.Info("nexus refused a delegated job read", "job", jobID, "operation", op, "status", resp.StatusCode)
		return nil, nil, false, errNotShown
	}
	body, err = io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, nil, false, unavailable(err)
	}
	if int64(len(body)) > limit {
		return body[:limit], resp.Header, true, nil
	}
	return body, resp.Header, false, nil
}

var errBadAnswer = fmt.Errorf("%w: Nexus gave an answer that doesn't match the request", domain.ErrRuntimeUnavailable)

// ReadJobFor implements domain.DelegatedNexusJobs.
func (c *Client) ReadJobFor(ctx context.Context, r domain.DelegatedJobRead) (json.RawMessage, error) {
	dc, err := delegatedContext(r, nexusv1.DelegatedJobReadOperation_DELEGATED_JOB_READ_OPERATION_READ_JOB)
	if err != nil {
		return nil, err
	}
	body, _, more, err := c.delegated(ctx, r.JobID, "read", &nexusv1.DelegatedJobReadRequest{Context: dc}, maxDelegatedJob)
	if err != nil {
		return nil, err
	}
	var j nexusv1.Job
	if more || svcclient.Decode(body, &j) != nil ||
		j.GetId() != r.JobID || j.GetHiveProjectId() != r.HiveProjectID || int(j.GetAttempt()) != r.Attempt {
		return nil, errBadAnswer
	}
	return body, nil // as Nexus redacted it, not decoded and written again
}

// StepLogFor implements domain.DelegatedNexusJobs.
func (c *Client) StepLogFor(ctx context.Context, r domain.DelegatedJobRead, step string, tail int) (*domain.NexusStepLog, error) {
	dc, err := delegatedContext(r, nexusv1.DelegatedJobReadOperation_DELEGATED_JOB_READ_OPERATION_READ_LOG)
	if err != nil {
		return nil, err
	}
	body, h, more, err := c.delegated(ctx, r.JobID, "log", &nexusv1.DelegatedJobLogRequest{Context: dc, Step: step, Tail: int32(tail)}, maxStepLog) //nolint:gosec // the callers bound tail
	if err != nil {
		return nil, err
	}
	return &domain.NexusStepLog{
		Text:      strings.ToValidUTF8(string(body), "\uFFFD"),
		Truncated: more || h.Get("X-Output-Truncated") == "true",
	}, nil
}

var sha256RE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ArtifactLinkFor implements domain.DelegatedNexusJobs.
func (c *Client) ArtifactLinkFor(ctx context.Context, r domain.DelegatedJobRead, name string) (*domain.NexusArtifactLink, error) {
	dc, err := delegatedContext(r, nexusv1.DelegatedJobReadOperation_DELEGATED_JOB_READ_OPERATION_GET_ARTIFACT_LINK)
	if err != nil {
		return nil, err
	}
	body, _, more, err := c.delegated(ctx, r.JobID, "artifact", &nexusv1.DelegatedJobArtifactLinkRequest{Context: dc, Name: name}, 64<<10)
	if err != nil {
		return nil, err
	}
	var l nexusv1.DelegatedJobArtifactLinkResponse
	if more || svcclient.Decode(body, &l) != nil {
		return nil, errBadAnswer
	}
	if err := checkLink(&l, name); err != nil {
		return nil, fmt.Errorf("%w: %w", errBadAnswer, err)
	}
	return &domain.NexusArtifactLink{Name: l.GetName(), SHA256: l.GetSha256(), Bytes: l.GetBytes(), URL: l.GetUrl(), ExpiresAt: l.GetExpiresAt().AsTime()}, nil
}

// checkLink refuses a link that lacks something. Its errors never have the URL.
func checkLink(l *nexusv1.DelegatedJobArtifactLinkResponse, name string) error {
	u, err := url.Parse(l.GetUrl())
	switch {
	case l.GetName() != name:
		return errors.New("the link is to another artifact")
	case !sha256RE.MatchString(l.GetSha256()) || l.GetBytes() < 0:
		return errors.New("the link has no valid digest or size")
	case err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http":
		return errors.New("the link has no valid URL")
	case l.GetExpiresAt() == nil || !l.GetExpiresAt().AsTime().After(time.Now()):
		return errors.New("the link has expired or doesn't say when it will")
	}
	return nil
}
