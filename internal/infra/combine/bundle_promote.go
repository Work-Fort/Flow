// SPDX-License-Identifier: Apache-2.0
package combine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Flow/internal/domain"
)

// PromoteRelease implements domain.ReleasePromoter for domain.GateKindBundleRelease. It
// sends the action ResolveGateSubject saved, unchanged. A rollback is the same
// call with an older build.
func (a *Adapter) PromoteRelease(ctx context.Context, g *domain.GateSubject) (int64, error) {
	if g.Kind != domain.GateKindBundleRelease {
		return 0, fmt.Errorf("%w: combine cannot release a %s", domain.ErrValidation, g.Kind)
	}
	prior, err := strconv.ParseInt(g.Action["expected_prior_revision"], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%w: the saved target has no valid expected_prior_revision", domain.ErrValidation)
	}
	target := &combinev1.WebBundleReleaseTarget{
		ProjectId: g.Action["project_id"], AppId: g.Action["app_id"], Channel: g.Action["channel"],
		SourceSha: g.Action["source_sha"], Digest: g.Action["digest"], ExpectedPriorRevision: &prior,
	}
	body, err := wire.Marshal(&combinev1.PromoteWebBundleRequest{Target: target})
	if err != nil {
		return 0, fmt.Errorf("encode the release target: %w", err)
	}
	what := fmt.Sprintf("combine: release %s/%s on %s", target.GetProjectId(), target.GetAppId(), target.GetChannel())
	status, answer, err := a.send(ctx, http.MethodPost, "/api/v1/bundles/promotions", json.RawMessage(body), nil)
	if err != nil {
		return 0, fmt.Errorf("%s: no answer, so it may be live; approve again to finish: %w", what, err)
	}
	if status != http.StatusOK {
		// Combine's shared error bodies are not all WebBundleErrors.
		var e struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Error   string `json:"error"`
		}
		_ = json.Unmarshal(answer, &e)
		kind := domain.ErrInvalidState
		switch {
		case status == http.StatusConflict && e.Code == "stale_revision":
			return 0, fmt.Errorf("%w: %s: %s", domain.ErrReleaseStale, what, e.Message)
		case status == http.StatusUnauthorized || status == http.StatusForbidden:
			kind = domain.ErrPermissionDenied
		case status >= http.StatusInternalServerError || status == http.StatusTooManyRequests:
			kind = domain.ErrRuntimeUnavailable
		}
		return 0, fmt.Errorf("%w: %s: HTTP %d %s %s%s", kind, what, status, e.Code, e.Message, e.Error)
	}
	var res combinev1.PromoteWebBundleResponse
	if err := wire.Unmarshal(answer, &res); err != nil {
		return 0, fmt.Errorf("%s: decode the answer: %w", what, err)
	}
	p := res.GetPromotion()
	if p.GetProjectId() != target.GetProjectId() || p.GetAppId() != target.GetAppId() || p.GetChannel() != target.GetChannel() ||
		p.GetSourceSha() != target.GetSourceSha() || p.GetDigest() != target.GetDigest() || p.GetRevision() != prior+1 {
		return 0, fmt.Errorf("%w: %s: the answer does not name the approved target", domain.ErrInvalidState, what)
	}
	return p.GetRevision(), nil
}

var _ domain.ReleasePromoter = (*Adapter)(nil)
