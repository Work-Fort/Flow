// SPDX-License-Identifier: Apache-2.0
package combine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Flow/internal/domain"
)

const (
	// BundleReleaseKind is the kind of approval subject that puts one build of
	// a web bundle live on a channel (domain.GateSubjectConfig.Kind).
	BundleReleaseKind = "web-bundle-release"
	// bundleSinkType is the Nexus output sink that uploads to Combine. Its
	// target is "<project_id>/<app_id>".
	bundleSinkType = "web-bundle"

	bundleBuildsPageSize = 500
	// maxBundleBuildPages bounds a search. Combine keeps few unpromoted
	// builds per app, so a build is normally on the first page.
	maxBundleBuildPages = 20
)

var (
	bundleID      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	bundleChannel = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)
	bundleSHA     = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
	bundleDigest  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ResolveGateSubject implements domain.GateSubjectResolver for
// BundleReleaseKind. Params:
//   - project_id, app_id, channel: where the build goes live;
//   - source_sha (optional): the commit the item's build must be of;
//   - source_sha and digest: a build Combine already stores, without a build
//     of this item (a rollback).
//
// Combine's own receipt decides, not the copy the job returned: without one
// for exactly this job, app, commit and digest the subject is refused.
func (a *Adapter) ResolveGateSubject(ctx context.Context, req domain.GateSubjectRequest) (*domain.GateSubject, error) {
	project, app, channel := req.Params["project_id"], req.Params["app_id"], req.Params["channel"]
	source, digest := req.Params["source_sha"], req.Params["digest"]
	refuse := func(format string, args ...any) error {
		return fmt.Errorf("%w: "+format, append([]any{domain.ErrGateSubjectRefused}, args...)...)
	}
	switch {
	case !bundleID.MatchString(project):
		return nil, refuse("project_id %q is empty or not a valid ID", project)
	case !bundleID.MatchString(app):
		return nil, refuse("app_id %q is empty or not a valid ID", app)
	case !bundleChannel.MatchString(channel):
		return nil, refuse("channel %q is empty or not a lowercase name", channel)
	case source != "" && !bundleSHA.MatchString(source):
		return nil, refuse("source_sha %q is not a full lowercase commit SHA", source)
	case digest != "" && !bundleDigest.MatchString(digest):
		return nil, refuse("digest %q is not a lowercase SHA-256", digest)
	case digest != "" && source == "":
		return nil, refuse("a stored build needs source_sha as well as digest")
	}

	jobID := ""
	if digest == "" {
		b, err := req.Build(ctx)
		if err != nil {
			return nil, err
		}
		target := project + "/" + app
		switch {
		case b.SinkType != bundleSinkType:
			return nil, refuse("job %s uploaded to a %q sink, not %q", b.JobID, b.SinkType, bundleSinkType)
		case b.Target != target:
			return nil, refuse("job %s built %s, but the item releases %s", b.JobID, b.Target, target)
		case source != "" && b.Commit != source:
			return nil, refuse("job %s built commit %s, but the item releases %s", b.JobID, b.Commit, source)
		// The ref is never taken apart. It must be the one Nexus gives this
		// build: two apps can have the same bytes, and so the same digest.
		case b.Receipt.Ref != target+"@"+b.Commit:
			return nil, refuse("the receipt of job %s is for %q, not for %s at commit %s", b.JobID, b.Receipt.Ref, target, b.Commit)
		}
		source, digest, jobID = b.Commit, b.Receipt.Digest, b.JobID
	}

	stored, err := a.hasBundleBuild(ctx, project, app, source, digest, jobID)
	if err != nil {
		return nil, err
	}
	if !stored {
		if jobID != "" {
			return nil, refuse("Combine has no build of %s/%s from job %s with commit %s and digest %s; it was never stored or has been cleaned up", project, app, jobID, source, digest)
		}
		return nil, refuse("Combine has no build of %s/%s with commit %s and digest %s; it was never stored or has been cleaned up", project, app, source, digest)
	}
	revision, err := a.bundleRevision(ctx, project, app, channel)
	if err != nil {
		return nil, err
	}

	prior := strconv.FormatInt(revision, 10)
	return &domain.GateSubject{
		Ref: source,
		Details: []domain.GateSubjectDetail{
			{Key: "destination", Label: "Destination", Value: project + " / " + app},
			{Key: "channel", Label: "Channel", Value: channel},
			{Key: "artifact_digest", Label: "Bundle digest", Value: digest},
			{Key: "expected_prior_revision", Label: "Replaces revision", Value: prior},
		},
		Action: map[string]string{
			"project_id": project, "app_id": app, "channel": channel,
			"source_sha": source, "digest": digest, "expected_prior_revision": prior,
		},
	}, nil
}

// hasBundleBuild reports whether Combine has a receipt for this build of the
// app, made by jobID unless that is empty.
func (a *Adapter) hasBundleBuild(ctx context.Context, project, app, source, digest, jobID string) (bool, error) {
	token := ""
	for range maxBundleBuildPages {
		q := url.Values{"page_size": {strconv.Itoa(bundleBuildsPageSize)}}
		if token != "" {
			q.Set("page_token", token)
		}
		var page combinev1.ListWebBundleBuildsResponse
		path := "/api/v1/bundles/builds/" + url.PathEscape(project) + "/" + url.PathEscape(app) + "?" + q.Encode()
		if _, err := a.getBundle(ctx, path, "list the builds of "+project+"/"+app, &page, ""); err != nil {
			return false, err
		}
		for _, b := range page.GetBuilds() {
			r := b.GetReceipt()
			if r.GetProjectId() == project && r.GetAppId() == app && r.GetSourceSha() == source && r.GetDigest() == digest &&
				(jobID == "" || r.GetJobId() == jobID) {
				return true, nil
			}
		}
		if token = page.GetNextPageToken(); token == "" {
			return false, nil
		}
	}
	return false, nil
}

// bundleRevision returns the revision that is live on the channel, or 0 only
// when Combine says that nothing was ever promoted on it.
func (a *Adapter) bundleRevision(ctx context.Context, project, app, channel string) (int64, error) {
	var p combinev1.WebBundlePromotion
	path := "/api/v1/bundles/promotions/" + url.PathEscape(project) + "/" + url.PathEscape(app) + "/" + url.PathEscape(channel)
	what := "read what is live on " + project + "/" + app + " " + channel
	never, err := a.getBundle(ctx, path, what, &p, "not_promoted")
	if err != nil || never {
		return 0, err
	}
	if p.GetProjectId() != project || p.GetAppId() != app || p.GetChannel() != channel || p.GetRevision() < 1 {
		return 0, fmt.Errorf("combine: %s: the answer is not a promotion of this channel", what)
	}
	return p.GetRevision(), nil
}

// getBundle reads out from Combine. A 404 with the code noneCode is not an
// error but reported as none; every other 404 is, because it can also mean
// that Flow may not see the project, or that Combine lacks the route.
func (a *Adapter) getBundle(ctx context.Context, path, what string, out proto.Message, noneCode string) (none bool, err error) {
	status, body, err := a.send(ctx, http.MethodGet, path, nil, nil)
	if err != nil {
		return false, fmt.Errorf("combine: %s: %w", what, err)
	}
	if status == http.StatusOK {
		if err := wire.Unmarshal(body, out); err != nil {
			return false, fmt.Errorf("combine: %s: decode the answer: %w", what, err)
		}
		return false, nil
	}
	// Combine's shared error bodies are not all WebBundleErrors.
	var e struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &e)
	if status == http.StatusNotFound && noneCode != "" && e.Code == noneCode {
		return true, nil
	}
	detail := fmt.Sprintf("HTTP %d %s %s", status, e.Code, e.Message)
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return false, fmt.Errorf("%w: combine: %s: Flow has no access: %s", domain.ErrPermissionDenied, what, detail)
	case status == http.StatusNotFound:
		return false, fmt.Errorf("%w: combine: %s: not found, or Flow may not see it: %s", domain.ErrGateSubjectRefused, what, detail)
	case status >= http.StatusInternalServerError || status == http.StatusTooManyRequests:
		return false, fmt.Errorf("%w: combine: %s: %s", domain.ErrRuntimeUnavailable, what, detail)
	}
	return false, fmt.Errorf("%w: combine: %s: %s", domain.ErrGateSubjectRefused, what, detail)
}

var _ domain.GateSubjectResolver = (*Adapter)(nil)
