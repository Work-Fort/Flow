// SPDX-License-Identifier: Apache-2.0
package combine

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
)

// jobID accepts a job ID sent as a JSON number or string.
type jobID string

func (j *jobID) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if bytes.Equal(b, []byte("null")) {
		*j = ""
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		*j = jobID(strings.TrimSpace(s))
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(b, &n); err != nil {
		return err
	}
	*j = jobID(n.String())
	return nil
}

type ciChecksPayload struct {
	Checks []struct {
		Name    string `json:"name"`
		State   string `json:"state"`
		JobID   jobID  `json:"job_id"`
		HTMLURL string `json:"html_url"`
	} `json:"checks"`
}

// ListCIChecks reads the checks of a commit through Combine's
// GET /api/v1/repos/{repo}/ci/checks.
func (a *Adapter) ListCIChecks(ctx context.Context, repo, sha string) ([]domain.CICheck, error) {
	var resp ciChecksPayload
	q := url.Values{"sha": {sha}}
	if err := a.doJSON(ctx, http.MethodGet, repoPath(repo)+"/ci/checks?"+q.Encode(), nil, &resp); err != nil {
		return nil, err
	}
	out := make([]domain.CICheck, 0, len(resp.Checks))
	for _, c := range resp.Checks {
		id := string(c.JobID)
		if id == "0" {
			id = ""
		}
		out = append(out, domain.CICheck{Name: c.Name, State: c.State, JobID: id, HTMLURL: c.HTMLURL})
	}
	return out, nil
}

// CIJobExcerpt reads the excerpt of a job's log through Combine's
// GET /api/v1/repos/{repo}/ci/jobs/{job_id}/log. The full log is not used.
func (a *Adapter) CIJobExcerpt(ctx context.Context, repo, jobID string) ([]string, error) {
	var resp struct {
		Excerpt []string `json:"excerpt"`
	}
	if err := a.doJSON(ctx, http.MethodGet, repoPath(repo)+"/ci/jobs/"+url.PathEscape(jobID)+"/log", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Excerpt, nil
}

var _ domain.CILogReader = (*Adapter)(nil)
