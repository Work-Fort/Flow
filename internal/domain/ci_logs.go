// SPDX-License-Identifier: Apache-2.0
package domain

import "context"

// CICheck is one check of a commit as a CI log reader reports it. State is the
// check's result, such as "success" or "failure", or its status while it runs.
// JobID is empty when the check has no job log.
type CICheck struct {
	Name    string
	State   string
	JobID   string
	HTMLURL string
}

// Failed reports whether the check finished without passing in a way that a
// job log can explain.
func (c CICheck) Failed() bool {
	switch c.State {
	case "failure", "timed_out", "action_required", "startup_failure":
		return true
	}
	return false
}

// CILogReader is an optional capability of forges (Combine) that read the
// checks of a commit and the excerpt of a failed job's log. A missing upstream
// permission is ErrUpstreamPermission.
type CILogReader interface {
	ListCIChecks(ctx context.Context, repo, sha string) ([]CICheck, error)
	// CIJobExcerpt returns the lines of a job's log that show why it failed.
	CIJobExcerpt(ctx context.Context, repo, jobID string) ([]string, error)
}

// CILogs retrieves the named adapter if it implements CILogReader.
func (r *ForgeRegistry) CILogs(name string) (CILogReader, bool) {
	f, ok := r.Get(name)
	if !ok {
		return nil, false
	}
	c, ok := f.(CILogReader)
	return c, ok
}
