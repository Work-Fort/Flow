// SPDX-License-Identifier: Apache-2.0
package combine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/feedlog"
)

// The upstream event feed is read with its Proto types
// (workfort.combine.v1.UpstreamEventPage and UpstreamEvent). Combine writes
// plain JSON numbers today, run_id too, where Proto has a string
// (#workfort#1999): run_id is turned into a string before decoding, so both
// forms are read. ProtoJSON's int64 fields (seq, next_after, ...) are read
// as numbers and as strings.

// eventPayload is the event as Combine has always written it. It is the
// fallback when an event can't be read with its Proto type (logged), so one
// odd field never stalls the feed.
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
	TargetBranch      string `json:"target_branch"`
	HeadRepo          string `json:"head_repo"`
	Number            int64  `json:"number"`
	RunID             int64  `json:"run_id"`
	RunAttempt        int64  `json:"run_attempt"`
	Tag               string `json:"tag"`
	Source            string `json:"source"`
	UpstreamRepoID    string `json:"upstream_repo_id"`
	MergeSHA          string `json:"merge_sha"`
}

// ListUpstreamEvents reads one page of a repository's upstream event feed.
// Unknown fields are ignored. An event that doesn't match its Proto type is
// logged and read field by field, leaving mistyped fields empty; only seq
// and id are required.
func (a *Adapter) ListUpstreamEvents(ctx context.Context, repo string, after int64, limit int) (*domain.UpstreamEventPage, error) {
	q := url.Values{"after": {strconv.FormatInt(after, 10)}, "limit": {strconv.Itoa(limit)}}
	var resp map[string]json.RawMessage
	if err := a.doJSON(ctx, http.MethodGet, repoPath(repo)+"/upstream/events?"+q.Encode(), nil, &resp); err != nil {
		return nil, err
	}
	return decodeUpstreamEventPage(resp, after)
}

func decodeUpstreamEventPage(resp map[string]json.RawMessage, after int64) (*domain.UpstreamEventPage, error) {
	var events []json.RawMessage
	if raw, ok := resp["events"]; ok && !isNull(raw) {
		if err := json.Unmarshal(raw, &events); err != nil {
			feedlog.Unparsed(feedlog.CombineUpstreamEvent, "page", err)
			return nil, fmt.Errorf("decode combine upstream events: %w", err)
		}
	}
	rest := make(map[string]json.RawMessage, len(resp))
	for k, v := range resp {
		if k != "events" {
			rest[k] = v
		}
	}
	restJSON, err := json.Marshal(rest)
	if err != nil {
		return nil, err
	}
	var pg combinev1.UpstreamEventPage
	if err := wire.Unmarshal(restJSON, &pg); err != nil {
		feedlog.Unparsed(feedlog.CombineUpstreamEvent, "page", err)
		return nil, fmt.Errorf("decode combine upstream event page: %s", feedlog.Redact(err))
	}
	page := &domain.UpstreamEventPage{
		NextAfter: pg.GetNextAfter(), OldestSeq: pg.GetOldestSeq(), HasMore: pg.GetHasMore(), FeedID: pg.GetFeedId(),
	}
	// latest_seq is optional in Flow: absent means the forge doesn't say.
	if raw, ok := resp["latest_seq"]; ok && !isNull(raw) {
		latest := pg.GetLatestSeq()
		page.LatestSeq = &latest
	}
	for _, raw := range events {
		ev, err := decodeUpstreamEvent(raw)
		if err != nil {
			return nil, err
		}
		if ev.Seq <= 0 || ev.ID == "" {
			return nil, fmt.Errorf("combine upstream event after %d has no seq or id", after)
		}
		page.Events = append(page.Events, ev)
	}
	return page, nil
}

// decodeUpstreamEvent reads one event with its Proto type, falling back to
// eventPayload (with a log line) when it doesn't match.
func decodeUpstreamEvent(raw json.RawMessage) (domain.UpstreamEvent, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		feedlog.Unparsed(feedlog.CombineUpstreamEvent, "", err)
		return domain.UpstreamEvent{}, fmt.Errorf("decode combine upstream event: %w", err)
	}
	eventType := jsonString(fields["type"])
	// run_id: a number from Combine today, a string in Proto.
	if v, ok := fields["run_id"]; ok {
		if s := strings.TrimSpace(string(v)); s != "" && (s[0] == '-' || (s[0] >= '0' && s[0] <= '9')) {
			fields["run_id"] = json.RawMessage(strconv.Quote(s))
		}
	}
	normalized, err := json.Marshal(fields)
	if err != nil {
		return domain.UpstreamEvent{}, err
	}
	var m combinev1.UpstreamEvent
	if err := wire.Unmarshal(normalized, &m); err != nil {
		feedlog.Unparsed(feedlog.CombineUpstreamEvent, eventType, err, "seq", jsonString(fields["seq"]))
		return decodeLegacyUpstreamEvent(raw)
	}
	ev := domain.UpstreamEvent{
		Seq: m.GetSeq(), ID: m.GetId(), UpstreamRepo: m.GetUpstreamRepo(),
		Type: m.GetType(), Action: m.GetAction(), Result: m.GetResult(),
		OccurredAt: protoTime(m.GetOccurredAt()), RecordedAt: protoTime(m.GetRecordedAt()),
		Backfill: m.GetBackfill(), Actor: m.GetActor(), AuthorAssociation: m.GetAuthorAssociation(),
		URL: m.GetUrl(), Title: m.GetTitle(), CommitSHA: m.GetCommitSha(), Branch: m.GetBranch(), HeadRepo: m.GetHeadRepo(),
		TargetBranch: m.GetTargetBranch(),
		Number:       int64(m.GetNumber()), RunAttempt: int64(m.GetRunAttempt()), Tag: m.GetTag(),
		Source: m.GetSource(), UpstreamRepoID: m.GetUpstreamRepoId(), MergeSHA: m.GetMergeSha(),
	}
	if s := strings.TrimSpace(m.GetRunId()); s != "" {
		id, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			feedlog.Unparsed(feedlog.CombineUpstreamEvent, eventType, errors.New("run_id is not a number"), "seq", ev.Seq)
		}
		ev.RunID = id
	}
	return ev, nil
}

func decodeLegacyUpstreamEvent(raw json.RawMessage) (domain.UpstreamEvent, error) {
	var p eventPayload
	var typeErr *json.UnmarshalTypeError
	if err := json.Unmarshal(raw, &p); err != nil && !errors.As(err, &typeErr) {
		return domain.UpstreamEvent{}, fmt.Errorf("decode combine upstream event: %w", err)
	}
	return domain.UpstreamEvent{
		Seq: p.Seq, ID: p.ID, UpstreamRepo: p.UpstreamRepo,
		Type: p.Type, Action: p.Action, Result: p.Result,
		OccurredAt: parseTime(p.OccurredAt), RecordedAt: parseTime(p.RecordedAt),
		Backfill: p.Backfill, Actor: p.Actor, AuthorAssociation: p.AuthorAssociation,
		URL: p.URL, Title: p.Title, CommitSHA: p.CommitSHA, Branch: p.Branch, HeadRepo: p.HeadRepo,
		TargetBranch: p.TargetBranch,
		Number:       p.Number, RunID: p.RunID, RunAttempt: p.RunAttempt, Tag: p.Tag,
		Source: p.Source, UpstreamRepoID: p.UpstreamRepoID, MergeSHA: p.MergeSHA,
	}, nil
}

func isNull(raw json.RawMessage) bool {
	return len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// jsonString returns a JSON string's or number's text, "" otherwise.
func jsonString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		return n.String()
	}
	return ""
}

func protoTime(ts *timestamppb.Timestamp) time.Time {
	if ts == nil || !ts.IsValid() {
		return time.Time{}
	}
	return ts.AsTime().UTC()
}

func parseTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

var _ domain.UpstreamEventFeed = (*Adapter)(nil)
