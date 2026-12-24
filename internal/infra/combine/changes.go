// SPDX-License-Identifier: Apache-2.0
package combine

import (
	"context"
	"net/http"
	"net/url"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"

	"github.com/Work-Fort/Flow/internal/domain"
)

// ListBranchChanges reads what head changes since it left base through
// Combine's GET /api/v1/repos/{repo}/compare.
func (a *Adapter) ListBranchChanges(ctx context.Context, repo, base, head string) (*domain.BranchChanges, error) {
	var resp combinev1.CompareRefsResponse
	q := url.Values{"base": {base}, "head": {head}}
	if err := a.doJSON(ctx, http.MethodGet, repoPath(repo)+"/compare?"+q.Encode(), nil, &resp); err != nil {
		return nil, err
	}
	diff := resp.GetDiff()
	out := &domain.BranchChanges{Commit: resp.GetHeadSha(), TotalFiles: int(diff.GetTotalFiles())}
	for _, f := range diff.GetFiles() {
		c := domain.ChangedFile{
			Path: f.GetPath(), OldPath: f.GetOldPath(), Status: f.GetStatus(), LinesMissing: f.GetIsTruncated(),
		}
		for _, h := range f.GetHunks() {
			for _, l := range h.GetLines() {
				if l.GetType() == "add" {
					c.AddedLines = append(c.AddedLines, l.GetContent())
				}
			}
		}
		out.Files = append(out.Files, c)
	}
	return out, nil
}

var _ domain.ChangeLister = (*Adapter)(nil)
