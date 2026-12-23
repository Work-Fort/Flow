// SPDX-License-Identifier: Apache-2.0
package combine

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"

	"github.com/Work-Fort/Flow/internal/domain"
)

// ListCIChecks reads the checks of a commit through Combine's
// GET /api/v1/repos/{repo}/ci/checks.
func (a *Adapter) ListCIChecks(ctx context.Context, repo, sha string) ([]domain.CICheck, error) {
	var resp combinev1.ListCiChecksResponse
	q := url.Values{"sha": {sha}}
	if err := a.doJSON(ctx, http.MethodGet, repoPath(repo)+"/ci/checks?"+q.Encode(), nil, &resp); err != nil {
		return nil, err
	}
	out := make([]domain.CICheck, 0, len(resp.GetChecks()))
	for _, c := range resp.GetChecks() {
		id := ""
		if c.GetJobId() != 0 {
			id = strconv.FormatInt(c.GetJobId(), 10)
		}
		out = append(out, domain.CICheck{Name: c.GetName(), State: c.GetState(), JobID: id, HTMLURL: c.GetHtmlUrl()})
	}
	return out, nil
}

// CIJobExcerpt reads the excerpt of a job's log through Combine's
// GET /api/v1/repos/{repo}/ci/jobs/{job_id}/log. The full log is not used.
func (a *Adapter) CIJobExcerpt(ctx context.Context, repo, jobID string) ([]string, error) {
	var resp combinev1.CiJobLog
	if err := a.doJSON(ctx, http.MethodGet, repoPath(repo)+"/ci/jobs/"+url.PathEscape(jobID)+"/log", nil, &resp); err != nil {
		return nil, err
	}
	return resp.GetExcerpt(), nil
}

var _ domain.CILogReader = (*Adapter)(nil)
