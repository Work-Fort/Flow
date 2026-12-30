// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/liveness"
)

// DefaultGitHubEventsInterval is how often opted-in instances read their
// repository's upstream event feed.
const DefaultGitHubEventsInterval = 30 * time.Second

const (
	githubEventsActor = "system:github-events"

	githubEventsPageSize = 100
	// githubEventsMaxPages bounds one instance's share of a poll; the next
	// poll continues from the cursor.
	githubEventsMaxPages = 20
	// githubEventsPollTimeout bounds one instance's poll, so an unresponsive
	// service cannot starve the other instances.
	githubEventsPollTimeout = 2 * time.Minute
)

// RunGitHubEvents reads the upstream event feeds of every opted-in instance
// until ctx ends. An instance opts in with "events": true in its github config.
func (s *Service) RunGitHubEvents(ctx context.Context, interval time.Duration) {
	// Each instance read is a tick, so one read is the longest silence.
	s.loops.Add(liveness.GitHubEvents, interval, 2*githubEventsPollTimeout)
	if interval <= 0 {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	failing := map[string]string{} // instance ID -> last logged error
	for {
		for id, err := range s.PollGitHubEvents(ctx) {
			switch {
			case ctx.Err() != nil:
				return
			case err == nil:
				if failing[id] != "" {
					log.Info("github events recovered", "instance", id)
					delete(failing, id)
				}
			case failing[id] != err.Error():
				failing[id] = err.Error()
				log.Warn("github events: poll stopped; will retry from the same event", "instance", id, "err", err)
			}
		}
		s.loops.Beat(liveness.GitHubEvents)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// PollGitHubEvents reads each opted-in instance's feed once and returns the
// outcome per instance ID. One failing instance does not affect the others.
func (s *Service) PollGitHubEvents(ctx context.Context) map[string]error {
	out := map[string]error{}
	list, err := s.store.ListInstances(ctx, "")
	if err != nil {
		out[""] = fmt.Errorf("list instances: %w", err)
		return out
	}
	out[""] = nil
	for _, l := range list {
		if l.Status != domain.InstanceStatusActive {
			continue
		}
		inst, err := s.store.GetInstance(ctx, l.ID) // the list omits integration configs
		if err != nil {
			out[l.ID] = err
			continue
		}
		if !instanceConfig(inst, "github").Events {
			continue
		}
		pctx, cancel := context.WithTimeout(ctx, githubEventsPollTimeout)
		out[inst.ID] = s.readGitHubEvents(pctx, inst)
		cancel()
		s.loops.Beat(liveness.GitHubEvents)
	}
	return out
}

// readGitHubEvents handles the unread events of one instance in order. The
// cursor moves past an event only after it was handled, so a failure or a
// restart repeats at most that event, and handling an event twice is harmless.
func (s *Service) readGitHubEvents(ctx context.Context, inst *domain.WorkflowInstance) error {
	if s.chat == nil {
		// Reading without chat would silently drop the notices.
		return errors.New("no chat provider is configured")
	}
	feed, ok := s.forges.EventFeed("combine")
	if !ok {
		return errors.New("no Combine adapter is configured (set --combine-url)")
	}
	repo := strings.TrimSpace(instanceConfig(inst, "combine").Repo)
	if repo == "" {
		return errors.New("the instance has no combine repo")
	}

	cur, err := s.store.GetGitHubEventCursor(ctx, inst.ID, repo)
	if errors.Is(err, domain.ErrNotFound) {
		cur = &domain.GitHubEventCursor{InstanceID: inst.ID, Repo: repo}
	} else if err != nil {
		return err
	}

	for range githubEventsMaxPages {
		page, err := feed.ListUpstreamEvents(ctx, repo, cur.After, githubEventsPageSize)
		if err != nil {
			return fmt.Errorf("read feed: %w", err)
		}
		newFeed := page.FeedID != "" && page.FeedID != cur.FeedID
		if (newFeed && cur.FeedID != "") || (page.LatestSeq != nil && *page.LatestSeq < cur.After) {
			log.Warn("github event feed was reset; reading it again from the start", "instance", inst.ID, "repo", repo, "cursor", cur.After)
			s.auditFeed(ctx, inst, domain.AuditEventGitHubFeedReset, map[string]any{"repo": repo, "after": cur.After, "old_feed_id": cur.FeedID, "feed_id": page.FeedID})
			cur.After, cur.FeedID = 0, page.FeedID
			if err := s.store.PutGitHubEventCursor(ctx, cur); err != nil {
				return err
			}
			continue
		}
		if newFeed {
			cur.FeedID = page.FeedID // first contact; saved with the next write
		}
		if cur.After > 0 && page.OldestSeq > cur.After+1 {
			log.Error("github events expired before Flow read them", "instance", inst.ID, "repo", repo, "from", cur.After+1, "to", page.OldestSeq-1)
			s.auditFeed(ctx, inst, domain.AuditEventGitHubEventsLost, map[string]any{"repo": repo, "from_seq": cur.After + 1, "to_seq": page.OldestSeq - 1})
			cur.After = page.OldestSeq - 1
			if err := s.store.PutGitHubEventCursor(ctx, cur); err != nil {
				return err
			}
		}

		start := cur.After
		for i := range page.Events {
			ev := &page.Events[i]
			if ev.Seq <= cur.After {
				continue
			}
			recorded := domain.NormalizeTimestamp(ev.RecordedAt)
			silent := ev.Backfill || !cur.Primed || (!ev.RecordedAt.IsZero() && !recorded.After(cur.BaselineAt)) || staleRun(ev, cur.BaselineAt)
			if err := s.handleGitHubEvent(ctx, inst, repo, ev, silent); err != nil {
				return fmt.Errorf("event %d (%s): %w", ev.Seq, cleanText(ev.ID, 100), err)
			}
			cur.After = ev.Seq
			if !cur.Primed && !ev.RecordedAt.IsZero() && recorded.After(cur.BaselineAt) {
				cur.BaselineAt = recorded
			}
			if err := s.store.PutGitHubEventCursor(ctx, cur); err != nil {
				return err
			}
		}

		caughtUp := !page.HasMore
		if newFeed || page.NextAfter > cur.After || (caughtUp && !cur.Primed) {
			cur.After = max(cur.After, page.NextAfter)
			cur.Primed = cur.Primed || caughtUp
			if err := s.store.PutGitHubEventCursor(ctx, cur); err != nil {
				return err
			}
		}
		if caughtUp {
			return nil
		}
		if cur.After <= start {
			return fmt.Errorf("feed reports more events after %d but returned none", cur.After)
		}
	}
	return nil
}

// staleRun reports whether ev is about a CI or release run that ended before
// the instance's baseline, or more than failedRunWindow before Combine recorded
// it. Combine can record such old runs late without marking them as backfill.
//
// Other events are never stale: issues and pull requests change work items, and
// that must happen however late they arrive.
func staleRun(ev *domain.UpstreamEvent, baseline time.Time) bool {
	switch ev.Type {
	case "ci", "workflow_run", "release":
	default:
		return false
	}
	if ev.OccurredAt.IsZero() {
		return false
	}
	recorded := ev.RecordedAt
	if recorded.IsZero() {
		recorded = time.Now()
	}
	return ev.OccurredAt.Before(baseline) || recorded.Sub(ev.OccurredAt) > failedRunWindow
}

func (s *Service) auditFeed(ctx context.Context, inst *domain.WorkflowInstance, typ domain.AuditEventType, payload map[string]any) {
	s.recordAudit(ctx, inst, domain.AuditEvent{Type: typ, AgentID: githubEventsActor, WorkflowID: inst.ID, Payload: mustMarshalJSON(payload)})
}

// githubEventRecord is the audit payload of one handled event. Later events
// use these records to name the workflows that failed, and to report a failed
// release only once.
type githubEventRecord struct {
	Repo              string    `json:"repo"`
	Seq               int64     `json:"seq"`
	EventID           string    `json:"event_id"`
	UpstreamRepo      string    `json:"upstream_repo"`
	Type              string    `json:"event_type"`
	Action            string    `json:"action"`
	Result            string    `json:"result,omitempty"`
	OccurredAt        time.Time `json:"occurred_at,omitzero"`
	Actor             string    `json:"actor,omitempty"`
	AuthorAssociation string    `json:"author_association,omitempty"`
	URL               string    `json:"url,omitempty"`
	Title             string    `json:"title,omitempty"`
	CommitSHA         string    `json:"commit_sha,omitempty"`
	Branch            string    `json:"branch,omitempty"`
	TargetBranch      string    `json:"target_branch,omitempty"`
	HeadRepo          string    `json:"head_repo,omitempty"`
	Number            int64     `json:"number,omitempty"`
	RunID             int64     `json:"run_id,omitempty"`
	RunAttempt        int64     `json:"run_attempt,omitempty"`
	Tag               string    `json:"tag,omitempty"`
	Silent            bool      `json:"silent,omitempty"`
	// CIOutcome is the result of the commit's checks that this event's notice
	// reported; see checkReport.outcome.
	CIOutcome   string               `json:"ci_outcome,omitempty"`
	WorkItemIDs []string             `json:"work_item_ids,omitempty"`
	Deliveries  []githubEventDeliver `json:"deliveries,omitempty"`
}

// githubEventDeliver is the outcome of one notice. Error is set when the chat
// service rejected it for good.
type githubEventDeliver struct {
	Channel            string   `json:"channel"`
	Mentions           []string `json:"mentions"`
	UnresolvedMentions []string `json:"unresolved_mentions,omitempty"`
	Error              string   `json:"error,omitempty"`
}

func newGitHubEventRecord(repo string, ev *domain.UpstreamEvent, silent bool) githubEventRecord {
	return githubEventRecord{
		Repo: repo, Seq: ev.Seq, EventID: ev.ID, UpstreamRepo: ev.UpstreamRepo,
		Type: ev.Type, Action: ev.Action, Result: ev.Result, OccurredAt: ev.OccurredAt,
		Actor: cleanText(ev.Actor, 100), AuthorAssociation: ev.AuthorAssociation, URL: ev.URL, Title: cleanText(ev.Title, 200),
		CommitSHA: ev.CommitSHA, Branch: ev.Branch, TargetBranch: ev.TargetBranch, HeadRepo: ev.HeadRepo, Number: ev.Number,
		RunID: ev.RunID, RunAttempt: ev.RunAttempt, Tag: ev.Tag, Silent: silent,
	}
}

// handleGitHubEvent applies one event and records it. A returned error means
// the event must be retried. Silent events are only recorded.
func (s *Service) handleGitHubEvent(ctx context.Context, inst *domain.WorkflowInstance, repo string, ev *domain.UpstreamEvent, silent bool) error {
	// Also for silent events: it only records what is true, and twice is harmless.
	if err := s.followPublication(ctx, ev); err != nil {
		return err
	}
	rec := newGitHubEventRecord(repo, ev, silent)
	// Silent events (backfill, history read before priming) never reach
	// routing or rules, so old releases never fire rules (such as the
	// release_hook preset).
	var runRules func()
	if !silent {
		n, err := s.routeGitHubEvent(ctx, inst, ev)
		if err != nil {
			return err
		}
		if n != nil {
			rec.CIOutcome = n.ciOutcome
			for _, it := range n.items {
				rec.WorkItemIDs = append(rec.WorkItemIDs, it.ID)
			}
			if rec.Deliveries, err = s.deliverGitHubNotice(ctx, inst, ev, n); err != nil {
				return err
			}
		}
		// The rules see the event's work item as source. A release's item is
		// found by its commit; it only names the item in the record, and
		// leaves the release notice's routing alone.
		item, err := s.upstreamRuleItem(ctx, inst, ev, n)
		if err != nil {
			return err
		}
		if item != nil && !slices.Contains(rec.WorkItemIDs, item.ID) {
			rec.WorkItemIDs = append(rec.WorkItemIDs, item.ID)
		}
		// Claiming the runs before the event is recorded makes a failed
		// claim retry the event; a replay finds the claims and runs nothing.
		if runRules, err = s.fireRules(ctx, inst, upstreamRuleEvent(inst, ev, item), ""); err != nil {
			return err
		}
	}
	s.recordAudit(ctx, inst, domain.AuditEvent{
		Type: domain.AuditEventGitHubEventHandled, AgentID: githubEventsActor, WorkflowID: inst.ID, Payload: mustMarshalJSON(rec),
	})
	if runRules != nil {
		runRules()
	}
	return nil
}

// deliverGitHubNotice posts n once per channel. Rejected notices are recorded
// and skipped, because retrying them would block the feed forever; any other
// failure is returned so the event is retried.
func (s *Service) deliverGitHubNotice(ctx context.Context, inst *domain.WorkflowInstance, ev *domain.UpstreamEvent, n *githubNotice) ([]githubEventDeliver, error) {
	targets := s.noticeTargets(ctx, inst, n)
	if len(targets) == 0 {
		log.Warn("github notice not posted: no channel resolves for the instance", "instance", inst.ID, "event", ev.ID)
	}
	var out []githubEventDeliver
	for _, t := range targets {
		if slices.Contains(n.noticed, t.Channel) {
			continue
		}
		if n.wake && len(t.Mentions) == 0 {
			log.Warn("github notice pings nobody: notify_mentions is empty", "instance", inst.ID, "channel", t.Channel, "event", ev.ID)
		}
		res, err := s.sendNotice(ctx, inst, domain.ChatNotice{
			Channel: t.Channel, Content: n.text, Mentions: t.Mentions,
			IdempotencyKey: noticeKey(n.key, t.Channel),
		}, map[string]any{"event_id": ev.ID})
		d := t
		switch {
		case err == nil:
			d.UnresolvedMentions = res.UnresolvedMentions
		case errors.Is(err, domain.ErrValidation), errors.Is(err, domain.ErrNotFound), errors.Is(err, domain.ErrInvalidState):
			log.Error("github notice rejected; skipping it", "instance", inst.ID, "channel", t.Channel, "event", ev.ID, "err", err)
			d.Error = truncate(err.Error(), 400)
		default:
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

// noticeTargets resolves the channels and mentions of n, merging work items
// that share a channel into one notice.
func (s *Service) noticeTargets(ctx context.Context, inst *domain.WorkflowInstance, n *githubNotice) []githubEventDeliver {
	cfg, _ := runtimeConfig(inst)
	items := n.items
	if len(items) == 0 || n.instanceWide {
		items = append([]*domain.WorkItem{{}}, items...)
	}
	var out []githubEventDeliver
	for _, it := range items {
		channel := s.workerNotifyChannel(ctx, inst, cfg, it)
		if channel == "" {
			continue
		}
		i := 0
		for i < len(out) && out[i].Channel != channel {
			i++
		}
		if i == len(out) {
			out = append(out, githubEventDeliver{Channel: channel, Mentions: []string{}})
		}
		var configured []string
		if n.wake {
			configured = notifyMentions(inst, it)
		}
		all := make([]any, 0)
		for _, h := range append(out[i].Mentions, s.noticeTags(ctx, domain.NoticeStatus, it, configured)...) {
			all = append(all, h)
		}
		out[i].Mentions = toHandles(all)
	}
	return out
}

// upstreamRuleItem is the work item an upstream event is about, for the
// rules' source: one of the items the event was routed to (preferring the
// instance's own), or for a release the item whose commit it is. nil when
// none matches, such as a tag pushed by hand.
func (s *Service) upstreamRuleItem(ctx context.Context, inst *domain.WorkflowInstance, ev *domain.UpstreamEvent, n *githubNotice) (*domain.WorkItem, error) {
	if n != nil && len(n.items) > 0 {
		var own []*domain.WorkItem
		for _, it := range n.items {
			if it != nil && it.InstanceID == inst.ID {
				own = append(own, it)
			}
		}
		if len(own) == 0 {
			own = n.items
		}
		return newestItem(own), nil
	}
	sha := normalizeSHA(ev.CommitSHA)
	if ev.Type != "release" || sha == "" {
		return nil, nil
	}
	all, err := s.store.ListWorkItems(ctx, inst.ID, "", "", "")
	if err != nil {
		return nil, fmt.Errorf("list work items: %w", err)
	}
	// Merge commit first (a merged pull request), then a trunk push's
	// commit, then a pull request's head (a fast-forward merge).
	for _, field := range []string{"github_pr_merge_sha", "published_commit", "github_pr_head_sha"} {
		var tier []*domain.WorkItem
		for _, it := range all {
			if normalizeSHA(stringField(it.Fields, field)) == sha {
				tier = append(tier, it)
			}
		}
		if len(tier) > 0 {
			return newestItem(tier), nil
		}
	}
	return nil, nil
}

// newestItem is the most recently updated of items, the greatest ID among
// equals; nil for none.
func newestItem(items []*domain.WorkItem) *domain.WorkItem {
	var best *domain.WorkItem
	for _, it := range items {
		if it == nil {
			continue
		}
		if best == nil || it.UpdatedAt.After(best.UpdatedAt) || (it.UpdatedAt.Equal(best.UpdatedAt) && it.ID > best.ID) {
			best = it
		}
	}
	return best
}
