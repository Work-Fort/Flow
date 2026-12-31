// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"encoding/json"
	"fmt"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
)

// Combine sends its own webhook JSON, with the event in X-Combine-Event
// (#workfort#1999). Its Proto contract (Standard Webhooks bodies with
// workfort.combine.v1 data) is read too, so Flow already understands it when
// Combine announces the switch; both are read into the structs below.

// combineStandardEvents maps the Standard Webhooks types Flow reads to
// Combine's event names.
var combineStandardEvents = map[string]string{
	"repo.pushed":         "push",
	"pull_request.merged": "pull_request_merged",
	"pull_request.opened": "pull_request_opened",
	"pull_request.closed": "pull_request_closed",
	"issue.opened":        "issue_opened",
	"issue.closed":        "issue_closed",
}

// combineStandardWebhookType returns the type of a Standard Webhooks body,
// or "" when body is Combine's own JSON.
func combineStandardWebhookType(body []byte) string {
	var peek struct {
		Event json.RawMessage `json:"event"`
		Type  string          `json:"type"`
		Data  json.RawMessage `json:"data"`
	}
	if json.Unmarshal(body, &peek) != nil || len(peek.Event) > 0 || len(peek.Data) == 0 {
		return ""
	}
	return peek.Type
}

func decodeCombinePush(body []byte, standard bool) (combinePushPayload, error) {
	var p combinePushPayload
	if !standard {
		err := json.Unmarshal(body, &p)
		return p, err
	}
	var m combinev1.RepoPushed
	if _, _, err := wire.UnmarshalStandardWebhook(body, &m); err != nil {
		return p, err
	}
	p.Repository.Name = m.GetRepository().GetName()
	p.Sender.Username = m.GetSender().GetUsername()
	p.Ref, p.Before, p.After = m.GetRef(), m.GetBeforeSha(), m.GetAfterSha()
	for _, mc := range m.GetCommits() {
		c := combinePushCommit{ID: mc.GetSha()}
		c.Author.Name = mc.GetAuthor().GetName()
		p.Commits = append(p.Commits, c)
	}
	return p, nil
}

func decodeCombinePR(body []byte, standard bool) (combineMergePayload, error) {
	var p combineMergePayload
	if !standard {
		err := json.Unmarshal(body, &p)
		return p, err
	}
	var m combinev1.PullRequestEvent
	if _, _, err := wire.UnmarshalStandardWebhook(body, &m); err != nil {
		return p, err
	}
	pr := m.GetPullRequest()
	if pr == nil {
		return p, fmt.Errorf("no pull_request")
	}
	p.Repository.Name = m.GetRepository().GetName()
	p.PullRequest.Number = int64(pr.GetNumber())
	p.PullRequest.Title, p.PullRequest.Body = pr.GetTitle(), pr.GetBody()
	p.PullRequest.SourceBranch, p.PullRequest.TargetBranch = pr.GetSourceBranch(), pr.GetTargetBranch()
	p.PullRequest.Status = pr.GetStatus()
	p.Sender.Username = m.GetSender().GetUsername()
	return p, nil
}

func decodeCombineIssue(body []byte, standard bool) (combineIssuePayload, error) {
	var p combineIssuePayload
	if !standard {
		err := json.Unmarshal(body, &p)
		return p, err
	}
	var m combinev1.IssueEvent
	if _, _, err := wire.UnmarshalStandardWebhook(body, &m); err != nil {
		return p, err
	}
	is := m.GetIssue()
	if is == nil {
		return p, fmt.Errorf("no issue")
	}
	p.Repository.Name = m.GetRepository().GetName()
	p.Issue.Number = int64(is.GetNumber())
	p.Issue.Title, p.Issue.Body, p.Issue.Status = is.GetTitle(), is.GetBody(), is.GetStatus()
	return p, nil
}
