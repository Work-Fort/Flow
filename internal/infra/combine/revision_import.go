// SPDX-License-Identifier: Apache-2.0
package combine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RevisionImport implements domain.PeerRevisions through
// GET /api/v1/repos/{repo}/revision-imports/{import_id}. Only Combine's own
// IMPORT_NOT_FOUND says that there is no such import: any other 404 can also mean
// that Flow may not see the repository, or that Combine lacks the route.
func (a *Adapter) RevisionImport(ctx context.Context, repo, importID string) (*domain.RevisionImport, error) {
	status, body, err := a.send(ctx, http.MethodGet, repoPath(repo)+"/revision-imports/"+url.PathEscape(importID), nil, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", domain.ErrCombineUnavailable, err)
	}
	if status != http.StatusOK {
		var refusal combinev1.RevisionTransferError
		if err := wire.Unmarshal(body, &refusal); err == nil && status == http.StatusNotFound &&
			refusal.GetCode() == combinev1.RevisionTransferErrorCode_REVISION_TRANSFER_ERROR_CODE_IMPORT_NOT_FOUND {
			return nil, domain.ErrRevisionImportNotFound
		}
		return nil, fmt.Errorf("%w: reading the import: HTTP %d %s", domain.ErrCombineUnavailable, status, refusal.GetCode())
	}
	var r combinev1.RevisionImportReceipt
	if err := wire.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("%w: decode the import: %w", domain.ErrCombineUnavailable, err)
	}
	return &domain.RevisionImport{
		PeerRevision: domain.PeerRevision{
			ImportID: r.GetImportId(), OfferID: r.GetOfferId(),
			SourceFortID: r.GetSourceFortId(), SourceRepoID: r.GetSourceRepoId(),
			TargetFortID: r.GetTargetFortId(), TargetRepoID: r.GetTargetRepoId(),
			PeerPrincipal: r.GetPeerPrincipal(), BaseSHA: r.GetBaseSha(), HeadSHA: r.GetHeadSha(), HeadTreeSHA: r.GetHeadTreeSha(),
			BundleSHA256: r.GetBundleSha256(), QuarantineRef: r.GetQuarantineRef(),
		},
		Status: domain.RevisionImportStatus(r.GetStatus()), PromotedBranch: r.GetPromotedBranch(),
	}, nil
}

// ReviewBranchTip implements domain.PeerRevisions.
func (a *Adapter) ReviewBranchTip(ctx context.Context, repo, branch string) (string, error) {
	tip, err := a.BranchTip(ctx, repo, branch)
	if errors.Is(err, domain.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("%w: %w", domain.ErrCombineUnavailable, err)
	}
	return tip, nil
}

// RepoID implements domain.PeerRevisions.
func (a *Adapter) RepoID(ctx context.Context, repo string) (string, error) {
	r, err := a.WorkflowActions().Repo(ctx, repo)
	if err != nil {
		return "", fmt.Errorf("%w: %w", domain.ErrCombineUnavailable, err)
	}
	return r.ID, nil
}

var _ domain.PeerRevisions = (*Adapter)(nil)
