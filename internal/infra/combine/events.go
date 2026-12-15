// SPDX-License-Identifier: Apache-2.0
package combine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

type eventPagePayload struct {
	Events    []json.RawMessage `json:"events"`
	NextAfter int64             `json:"next_after"`
	OldestSeq int64             `json:"oldest_seq"`
	LatestSeq *int64            `json:"latest_seq"`
	FeedID    string            `json:"feed_id"`
	HasMore   bool              `json:"has_more"`
}

type eventPayload struct {
	Seq               int64  `json:"seq"`
	ID                string `json:"id"`
	UpstreamRepo      string `json:"upstream_repo"`
	Type              string `json:"type"`
	Action            string `json:"action"`
	Result            string `json:"result"`
	OccurredAt        string `json:"occurred_at"`
	RecordedAt        string `json:"recorded_at"`
	Backfill          bool   `json:"backfill"`
	Actor             string `json:"actor"`
	AuthorAssociation string `json:"author_association"`
	URL               string `json:"url"`
	Title             string `json:"title"`
	CommitSHA         string `json:"commit_sha"`
	Branch            string `json:"branch"`
	HeadRepo          string `json:"head_repo"`
	Number            int64  `json:"number"`
	RunID             int64  `json:"run_id"`
	RunAttempt        int64  `json:"run_attempt"`
	Tag               string `json:"tag"`
}

// ListUpstreamEvents reads one page of a repository's upstream event feed.
// Unknown fields are ignored and missing or mistyped ones are left empty, so
// the feed can evolve; only seq and id are required.
func (a *Adapter) ListUpstreamEvents(ctx context.Context, repo string, after int64, limit int) (*domain.UpstreamEventPage, error) {
	q := url.Values{"after": {strconv.FormatInt(after, 10)}, "limit": {strconv.Itoa(limit)}}
	var resp eventPagePayload
	if err := a.doJSON(ctx, http.MethodGet, repoPath(repo)+"/upstream/events?"+q.Encode(), nil, &resp); err != nil {
		return nil, err
	}
	page := &domain.UpstreamEventPage{
		NextAfter: resp.NextAfter, OldestSeq: resp.OldestSeq, LatestSeq: resp.LatestSeq, HasMore: resp.HasMore, FeedID: resp.FeedID,
	}
	for _, raw := range resp.Events {
		var p eventPayload
		var typeErr *json.UnmarshalTypeError
		if err := json.Unmarshal(raw, &p); err != nil && !errors.As(err, &typeErr) {
			return nil, fmt.Errorf("decode combine upstream event: %w", err)
		}
		if p.Seq <= 0 || p.ID == "" {
			return nil, fmt.Errorf("combine upstream event after %d has no seq or id", after)
		}
		page.Events = append(page.Events, domain.UpstreamEvent{
			Seq: p.Seq, ID: p.ID, UpstreamRepo: p.UpstreamRepo,
			Type: p.Type, Action: p.Action, Result: p.Result,
			OccurredAt: parseTime(p.OccurredAt), RecordedAt: parseTime(p.RecordedAt),
			Backfill: p.Backfill, Actor: p.Actor, AuthorAssociation: p.AuthorAssociation,
			URL: p.URL, Title: p.Title, CommitSHA: p.CommitSHA, Branch: p.Branch, HeadRepo: p.HeadRepo,
			Number: p.Number, RunID: p.RunID, RunAttempt: p.RunAttempt, Tag: p.Tag,
		})
	}
	return page, nil
}

func parseTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

var _ domain.UpstreamEventFeed = (*Adapter)(nil)
