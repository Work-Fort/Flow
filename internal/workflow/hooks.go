// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/template"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/workflow/bundle"
)

type hookConfig struct {
	Channel  string `json:"channel"`
	Template string `json:"template"`
	Adapter  string `json:"adapter"`
	Repo     string `json:"repo"`
	Base     string `json:"base"`
	Comment  string `json:"comment"`
	// MergeMethod selects merge|squash|rebase for merge_pr (empty = repo default).
	MergeMethod string `json:"merge_method"`
	// MentionField, for chat post_message, names the item field holding the
	// handle(s) to @mention (a string or a list), so the notice wakes them.
	// "requester" falls back to the requested_by field, and wakes agents
	// only: a person is pinged for being the requester only if their
	// preferences ask for it. "assigned_agent_id" falls back to the item's
	// assignee.
	MentionField string `json:"mention_field"`
}

type forgeInstanceConfig struct {
	Repo               string `json:"repo"`
	DefaultBase        string `json:"default_base"`
	Channel            string `json:"channel"`
	AutoCloseOnPRMerge bool   `json:"auto_close_on_pr_merge"`
	CloseTransitionKey string `json:"close_transition_key"`
	MergeMethod        string `json:"merge_method"`
	// Events opts the instance into GitHub notices from Combine's upstream
	// event feed (github config only; default off).
	Events bool `json:"events"`
	// NonBlockingChecks names the checks (jobs) that never block a merge,
	// whatever their state (github config only; default none).
	NonBlockingChecks []string `json:"non_blocking_checks"`
}

// MergeCapability is the Flow policy capability required (in addition to
// work_item:write) to fire a transition carrying a merge_pr hook, so only
// authorized leads can land Flow-opened PRs.
const MergeCapability = "forge:merge"

// transitionHasAction reports whether tmpl attaches a hook with action to transitionID.
func transitionHasAction(tmpl *domain.WorkflowTemplate, transitionID, action string) bool {
	if tmpl == nil {
		return false
	}
	for _, h := range tmpl.IntegrationHooks {
		if h.TransitionID == transitionID && h.Action == action {
			return true
		}
	}
	return false
}

// isBlockingForgeHook reports whether h must succeed before its transition
// commits. publish_branch, open_pr and merge_pr move the item into a step whose
// meaning depends on the external side effect (a published branch, an open or
// merged PR); committing the step without it strands the item in a dead end
// with no retry path; so does promote_release, which puts the approved release
// live. require_commits has no side effect: it refuses to move an
// item whose branch holds no work, or none since it was sent back. These run
// pre-commit via runPreCommitHooks.
func isBlockingForgeHook(h domain.IntegrationHook) bool {
	switch h.AdapterType {
	case "combine", "github", "git-forge":
	default:
		return false
	}
	switch h.Action {
	case actionRequireCommits, "publish_branch", "open_pr", "merge_pr", domain.HookActionPromoteRelease:
		return true
	}
	return false
}

// hookOverrides are the checks a transition request skips.
type hookOverrides struct {
	// skipWorkCheck leaves out require_commits hooks (see
	// authorizeWorkCheckOverride).
	skipWorkCheck bool
	// checks lets merge_pr merge although checks have not passed.
	checks *checksOverride
	// actor is who the transition is made for. Forges that take it (Combine)
	// only audit it.
	actor string
	// principal is the authenticated caller, recorded as who merged by merge_pr.
	principal Approver
	// caller is who takes the transition now, nil for an internal caller.
	caller *ActionActor
	// firstCommit: see ApproveRequest.FirstCommit.
	firstCommit string
	// peer is the only revision that may be published, for an item that is bound to
	// one of a peer. runPreCommitHooks sets it.
	peer *peerPin
	// release is what the approval that takes the transition is for. Only
	// ApproveItem sets it, so promote_release fails on any other move.
	release *approvedRelease
}

// runPreCommitHooks runs the blocking forge hooks attached to transitionID, in
// template order, BEFORE the caller persists the step change. The first
// failure aborts: it records last_hook_error on the item (still at its
// from-step), emits a forge_hook_failed audit event and returns an error
// wrapping domain.ErrHookFailed so the caller leaves the item where it is and
// the transition can simply be retried (open_pr is idempotent per item).
// On success any stale last_hook_error is cleared. A require_commits refusal
// returns its domain.ErrHandInRefused error as is.
func (s *Service) runPreCommitHooks(ctx context.Context, tmpl *domain.WorkflowTemplate, inst *domain.WorkflowInstance, item *domain.WorkItem, transitionID string, ov hookOverrides) error {
	if tmpl == nil || item == nil {
		return nil
	}
	if tr := findTransition(tmpl, transitionID); tr != nil {
		if err := domain.RequireFilled(tr.RequiredRoleID); err != nil {
			return err
		}
	}
	if transitionPublishes(tmpl, transitionID) {
		if err := s.pinPeerPublish(ctx, tmpl, inst, item, transitionID, &ov); err != nil {
			return err
		}
	}
	if publishes(tmpl, transitionID) {
		if err := s.requireApprovals(ctx, item.ID); err != nil {
			return err
		}
	}
	ran := false
	for _, h := range tmpl.IntegrationHooks {
		if h.TransitionID != transitionID || !isBlockingForgeHook(h) {
			continue
		}
		if hookPublishes(h) && ran { // the hook before it took its time
			if err := s.pinPeerPublish(ctx, tmpl, inst, item, transitionID, &ov); err != nil {
				return err
			}
		}
		ran = true
		if ov.skipWorkCheck && h.Action == actionRequireCommits {
			var cfg hookConfig
			if len(h.Config) > 0 {
				_ = json.Unmarshal(h.Config, &cfg)
			}
			s.flagReviewChanges(ctx, inst, cfg, item)
			continue
		}
		var err error
		if h.Action == domain.HookActionPromoteRelease {
			err = s.promoteRelease(ctx, tmpl, inst, h, item, ov)
		} else {
			err = s.fireForgeHook(ctx, inst, h, item, ov)
		}
		if err != nil {
			log.Warn("blocking forge hook failed; transition not committed",
				"work_item", item.ID, "transition", transitionID, "adapter", h.AdapterType, "action", h.Action, "err", err)
			s.recordHookError(ctx, item, err)
			failed := domain.AuditEvent{Type: domain.AuditEventForgeHookFailed, WorkflowID: item.InstanceID}
			payload := map[string]any{
				"work_item_id":  item.ID,
				"transition_id": transitionID,
				"step_id":       item.CurrentStepID,
				"adapter":       h.AdapterType,
				"action":        h.Action,
				"error":         err.Error(),
			}
			if h.Action == domain.HookActionPromoteRelease {
				failed.AgentID = ov.actor
				ov.release.addTo(payload)
			}
			failed.Payload = mustMarshalJSON(payload)
			s.recordAudit(ctx, inst, failed)
			if errors.Is(err, domain.ErrHandInRefused) {
				return err
			}
			return fmt.Errorf("%w: %s %s: %w", domain.ErrHookFailed, h.AdapterType, h.Action, err)
		}
	}
	if ran {
		s.clearHookError(ctx, item)
	}
	return nil
}

// fireTransitionHooks reconciles the ephemeral worker runtime (see workers.go),
// announces hand-ins (see handin_notice.go) and fires the non-blocking
// integration hooks for the already committed transition rec (chat
// notifications, comment_issue, close_issue). Blocking forge hooks are skipped
// here; they already ran in runPreCommitHooks. Errors are recorded/logged but
// never fail the committed transition; if one forge hook fails, later forge
// hooks on the same transition are skipped.
func (s *Service) fireTransitionHooks(ctx context.Context, tmpl *domain.WorkflowTemplate, inst *domain.WorkflowInstance, item *domain.WorkItem, rec *domain.TransitionHistory) {
	if tmpl == nil || item == nil {
		return
	}
	transitionID := rec.TransitionID
	if transitionHasAction(tmpl, transitionID, actionRequireCommits) {
		s.forgetSentBackCommit(ctx, item.ID)
		s.announceHandIn(ctx, inst, item, rec)
	}
	s.wakeLead(ctx, tmpl, inst, item, rec.ToStepID, rec.TriggeredBy)
	s.reconcileWorker(tmpl, inst, item, transitionID)
	defer s.emitWakeEvents(ctx, tmpl, inst, item, rec)
	defer s.emitTransitionRuleEvents(ctx, tmpl, inst, item, rec)
	forgeBlocked := false
	for _, h := range tmpl.IntegrationHooks {
		if h.TransitionID != transitionID || isBlockingForgeHook(h) {
			continue
		}
		switch h.AdapterType {
		case "chat":
			if h.Action == "post_message" {
				s.fireChatPostMessage(ctx, inst, h, item, rec.Reason)
			}
		case "nexus":
			if h.Action == "submit_job" {
				// Not every way here ran the check before the move.
				if _, err := s.checkPeerPublish(ctx, tmpl, inst, item); err != nil {
					s.refusePeerPublish(ctx, inst, item, transitionID, rec.TriggeredBy, err)
					continue
				}
				s.submitNexusJob(ctx, inst, h, item, rec)
			}
		case "combine", "github", "git-forge":
			if forgeBlocked {
				continue
			}
			if err := s.fireForgeHook(ctx, inst, h, item, hookOverrides{}); err != nil {
				forgeBlocked = true
				log.Warn("forge hook failed", "work_item", item.ID, "adapter", h.AdapterType, "action", h.Action, "err", err)
				s.recordHookError(ctx, item, err)
			}
		}
	}
}

func (s *Service) fireChatPostMessage(ctx context.Context, inst *domain.WorkflowInstance, h domain.IntegrationHook, item *domain.WorkItem, reason string) {
	if s.chat == nil {
		return
	}
	var cfg hookConfig
	if err := json.Unmarshal(h.Config, &cfg); err != nil {
		return
	}
	if domain.IsSlotRef(cfg.Channel) {
		log.Info("chat hook skipped: its channel is not chosen yet", "work_item", item.ID, "hook", h.ID, "slot", domain.SlotKey(cfg.Channel))
		return
	}
	channel := firstNonEmpty(strings.TrimSpace(cfg.Channel), stringField(item.Fields, "notify_channel"),
		stringField(item.Fields, "reply_channel"), instanceConfig(inst, "chat").Channel)
	if channel == "" || cfg.Template == "" {
		return
	}
	content := s.renderHookText(ctx, h, cfg.Template, item, reason)
	mentions := hookMentions(cfg.MentionField, item)
	if len(mentions) > 0 && strings.TrimSpace(cfg.MentionField) == "requester" {
		dir := s.listPrincipals(ctx)
		mentions = slices.DeleteFunc(mentions, func(h string) bool { return directoryPerson(dir, h) != nil })
	}
	if strings.TrimSpace(cfg.MentionField) == "assigned_agent_id" {
		// An assignee is stored as a principal, which is no handle.
		dir := s.listPrincipals(ctx)
		for i, m := range mentions {
			if j := slices.IndexFunc(dir, func(p domain.Principal) bool { return p.Principal == m }); j >= 0 {
				mentions[i] = personHandle(&dir[j])
			}
		}
	}
	mentions = s.noticeTags(ctx, domain.NoticeStatus, item, mentions)
	if len(mentions) > 0 {
		if _, err := s.sendNotice(ctx, inst, domain.ChatNotice{Channel: channel, Content: content, Mentions: mentions},
			map[string]any{"work_item_id": item.ID, "hook_id": h.ID}); err != nil {
			log.Warn("chat hook notice failed", "work_item", item.ID, "hook", h.ID, "err", err)
		}
		return
	}
	s.chat.PostMessage(ctx, channel, content, nil) //nolint:errcheck
}

// hookMentions returns the handles in item's field named field (see
// hookConfig.MentionField).
func hookMentions(field string, item *domain.WorkItem) []string {
	field = strings.TrimSpace(field)
	if field == "" {
		return nil
	}
	fields := decodeFieldsMap(item.Fields)
	mentions := toHandles(fields[field])
	if len(mentions) == 0 && field == "requester" {
		mentions = toHandles(fields["requested_by"])
	}
	if len(mentions) == 0 && field == "assigned_agent_id" {
		mentions = toHandles(item.AssignedAgentID)
	}
	return mentions
}

func (s *Service) fireForgeHook(ctx context.Context, inst *domain.WorkflowInstance, h domain.IntegrationHook, item *domain.WorkItem, ov hookOverrides) error {
	var cfg hookConfig
	if len(h.Config) > 0 {
		_ = json.Unmarshal(h.Config, &cfg)
	}
	if h.Action == actionRequireCommits {
		if err := s.requireCommits(ctx, inst, cfg, item); err != nil {
			return err
		}
		s.flagReviewChanges(ctx, inst, cfg, item)
		return nil
	}
	if s.forges == nil {
		return nil
	}
	adapterName := h.AdapterType
	if adapterName == "git-forge" && strings.TrimSpace(cfg.Adapter) != "" {
		adapterName = strings.TrimSpace(cfg.Adapter)
	}

	if h.Action == "publish_branch" || h.Action == "open_pr" {
		if ov.peer != nil && ov.firstCommit != "" {
			return errPeerFirstCommit()
		}
		if managed, err := s.hasPublicationPolicy(ctx, inst.ID); err != nil {
			return fmt.Errorf("read the publication policy: %w", err)
		} else if managed {
			return s.publishReviewed(ctx, inst, cfg, h, item, ov)
		} else if ov.firstCommit != "" {
			return fmt.Errorf("%w: first_commit needs a publication policy", domain.ErrInvalidState)
		}
	}

	switch h.Action {
	case "publish_branch":
		if adapterName == "git-forge" {
			adapterName = "combine"
		}
		pub, ok := s.forges.Publisher(adapterName)
		if !ok {
			return fmt.Errorf("branch publisher %q not configured", adapterName)
		}
		ic := instanceConfig(inst, adapterName)
		repo := firstNonEmpty(cfg.Repo, stringField(item.Fields, "combine_repo"), ic.Repo)
		branch := firstNonEmpty(stringField(item.Fields, "combine_branch"), stringField(item.Fields, "branch"))
		upstreamBranch := firstNonEmpty(stringField(item.Fields, "upstream_branch"), branch)
		if repo == "" || branch == "" {
			return fmt.Errorf("publish_branch missing repo (%q) or branch (%q)", repo, branch)
		}
		if err := ov.peer.checkBranch(repo, branch); err != nil {
			return err
		}
		if err := ov.peer.checkUpstream(upstreamBranch); err != nil {
			return err
		}
		if err := s.checkBranchPush(ctx, inst, item, upstreamBranch, ov.caller); err != nil {
			return err
		}
		// After a rework with the pull request open, the published branch may
		// replace only the head Flow knows (also after a rebase), or must
		// contain what was pushed meanwhile.
		lease, err := s.checkReworkRepublish(ctx, inst, item, repo, branch)
		if err != nil {
			return err
		}
		in := domain.PublishBranchInput{
			Repo:           repo,
			Branch:         branch,
			UpstreamBranch: upstreamBranch,
			ForceWithLease: lease,
		}
		res, err := pub.PublishBranch(ctx, in)
		if lease != "" && errors.Is(err, domain.ErrInvalidState) {
			res, err = s.republishWithoutLease(ctx, pub, inst, item, in, err)
		}
		if err != nil {
			if lease != "" {
				return fmt.Errorf("publish branch %s/%s again, replacing only %s (Flow does not force over commits it does not know; if the upstream push was refused, fetch what is on the upstream branch into the Combine branch first): %w", repo, branch, lease, err)
			}
			return fmt.Errorf("publish branch %s/%s: %w", repo, branch, err)
		}
		if err := ov.peer.checkHead(res.Commit); err != nil {
			return err
		}
		fields := decodeFieldsMap(item.Fields)
		fields["combine_repo"] = repo
		fields["combine_branch"] = res.Branch
		fields["upstream_branch"] = res.UpstreamBranch
		fields["published_commit"] = res.Commit
		if err := s.saveItemFields(ctx, item, fields); err != nil {
			return err
		}
		// Passing the publish gate approves exactly the published commit.
		approved := normalizeSHA(res.Commit)
		if _, err := s.store.PatchWorkItem(ctx, item.ID, &domain.WorkItemPatch{ApprovedCommit: &approved}); err != nil {
			return fmt.Errorf("record approved commit: %w", err)
		}
		item.ApprovedCommit = approved
		_ = s.store.UpsertExternalLink(ctx, &domain.ExternalLink{
			WorkItemID:  item.ID,
			ServiceType: "branch",
			Adapter:     adapterName,
			ExternalID:  repo + ":" + res.Branch,
			URL:         res.UpstreamURL,
		})
		s.recordAudit(ctx, inst, domain.AuditEvent{
			Type:       domain.AuditEventForgeBranchPublished,
			WorkflowID: item.InstanceID,
			Payload: mustMarshalJSON(map[string]any{
				"work_item_id":    item.ID,
				"repo":            repo,
				"branch":          res.Branch,
				"upstream_branch": res.UpstreamBranch,
				"commit":          res.Commit,
			}),
		})
		return nil

	case "open_pr":
		if adapterName == "git-forge" {
			adapterName = "github"
		}
		forge, ok := s.forges.Get(adapterName)
		if !ok {
			return fmt.Errorf("forge adapter %q not configured", adapterName)
		}
		// Idempotent: do not open a duplicate PR if this work item already links one on this adapter.
		existingLinks, err := s.store.ListExternalLinks(ctx, item.ID)
		if err == nil {
			for _, l := range existingLinks {
				if l.Adapter == adapterName && l.ServiceType == "pull_request" {
					return s.finishRepublish(ctx, item)
				}
			}
		}
		ic := instanceConfig(inst, adapterName)
		repo := firstNonEmpty(cfg.Repo, stringField(item.Fields, "github_repo"), ic.Repo)
		head := firstNonEmpty(stringField(item.Fields, "upstream_branch"), stringField(item.Fields, "combine_branch"), stringField(item.Fields, "branch"))
		base := firstNonEmpty(cfg.Base, stringField(item.Fields, "base_branch"), ic.DefaultBase, "main")
		if repo == "" || head == "" {
			return fmt.Errorf("open_pr missing repo (%q) or head branch (%q)", repo, head)
		}
		title, body := publicPRText(item)
		pr, err := forge.CreatePullRequest(ctx, domain.CreatePullRequestInput{
			Repo:         repo,
			Title:        title,
			Body:         body,
			SourceBranch: head,
			TargetBranch: base,
		})
		if err != nil {
			return fmt.Errorf("open pull request %s (%s->%s): %w", repo, head, base, err)
		}
		if pr.HeadSHA != "" {
			if err := ov.peer.checkHead(pr.HeadSHA); err != nil {
				return err
			}
		}
		fields := decodeFieldsMap(item.Fields)
		fields["github_repo"] = repo
		fields["github_pr_number"] = pr.Number
		fields["github_pr_url"] = pr.URL
		fields["github_pr_state"] = pr.State
		fields["github_pr_merged"] = pr.Merged
		if pr.HeadSHA != "" {
			fields["github_pr_head_sha"] = pr.HeadSHA
		}
		if err := s.saveItemFields(ctx, item, fields); err != nil {
			return err
		}
		_ = s.store.UpsertExternalLink(ctx, &domain.ExternalLink{
			WorkItemID:  item.ID,
			ServiceType: "pull_request",
			Adapter:     adapterName,
			ExternalID:  fmt.Sprintf("%s#%d", repo, pr.Number),
			URL:         pr.URL,
		})
		s.recordAudit(ctx, inst, domain.AuditEvent{
			Type:       domain.AuditEventForgePROpened,
			WorkflowID: item.InstanceID,
			Payload: mustMarshalJSON(map[string]any{
				"work_item_id": item.ID,
				"adapter":      adapterName,
				"repo":         repo,
				"pr_number":    pr.Number,
				"url":          pr.URL,
			}),
		})
		return nil

	case "merge_pr":
		if adapterName == "git-forge" {
			adapterName = "github"
		}
		return s.mergePullRequest(ctx, inst, cfg, adapterName, item, ov)

	case "comment_issue":
		if adapterName == "git-forge" {
			adapterName = "github"
		}
		forge, ok := s.forges.Get(adapterName)
		if !ok {
			return nil
		}
		repo, num, ok := resolveLinkedNumber(ctx, s.store, inst, item, adapterName, "issue")
		if !ok {
			return nil
		}
		msg := firstNonEmpty(cfg.Comment, cfg.Template)
		if msg == "" {
			msg = fmt.Sprintf("Flow update for %s", item.Title)
		} else {
			msg = s.renderHookText(ctx, h, msg, item, "")
		}
		return forge.AddComment(ctx, repo, num, msg)

	case "close_issue":
		if adapterName == "git-forge" {
			adapterName = "github"
		}
		forge, ok := s.forges.Get(adapterName)
		if !ok {
			return nil
		}
		// Close every linked issue even if one of them fails.
		var errs []error
		for _, ref := range linkedIssues(ctx, s.store, inst, item, adapterName) {
			closed := "closed"
			if _, err := forge.UpdateIssue(ctx, domain.UpdateIssueInput{
				Repo: ref.Repo, Number: ref.Number, State: &closed,
			}); err != nil {
				errs = append(errs, fmt.Errorf("close issue %s#%d: %w", ref.Repo, ref.Number, err))
				if adapterName == "github" {
					s.postIssueCloseFailed(ctx, inst, item, ref, err)
				}
			}
		}
		return errors.Join(errs...)
	}
	return nil
}

// saveItemFields stores the keys of fields that differ from item.Fields as a
// fields patch (keys missing from fields are deleted), never by writing the
// whole item, so that a concurrent write to the item's step or other fields
// is not lost. item's fields are refreshed from the store; its step is left
// as the caller loaded it, so a later step move still compares against it.
func (s *Service) saveItemFields(ctx context.Context, item *domain.WorkItem, fields map[string]any) error {
	patch, err := fieldsDiff(item.Fields, fields)
	if err != nil {
		return err
	}
	if len(patch) == 0 {
		return nil
	}
	saved, err := s.store.PatchWorkItem(ctx, item.ID, &domain.WorkItemPatch{FieldsPatch: patch})
	if err != nil {
		return err
	}
	item.Fields = saved.Fields
	item.UpdatedAt = saved.UpdatedAt
	return nil
}

// fieldsDiff returns the fields patch that turns the fields object before
// into after: changed and new keys with their values, removed keys as null.
func fieldsDiff(before json.RawMessage, after map[string]any) (map[string]json.RawMessage, error) {
	old := map[string]json.RawMessage{}
	if len(bytes.TrimSpace(before)) > 0 && !domain.IsJSONNull(before) {
		if err := json.Unmarshal(before, &old); err != nil {
			return nil, fmt.Errorf("decode work_item fields: %w", err)
		}
	}
	patch := map[string]json.RawMessage{}
	for k, v := range after {
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, fmt.Errorf("marshal work_item field %q: %w", k, err)
		}
		if prev, ok := old[k]; ok && jsonEqual(prev, raw) {
			continue
		}
		if domain.IsJSONNull(raw) {
			// A patch null deletes the key: a null value is stored as an
			// absent key.
			if _, ok := old[k]; !ok {
				continue
			}
		}
		patch[k] = raw
	}
	for k := range old {
		if _, ok := after[k]; !ok {
			patch[k] = json.RawMessage("null")
		}
	}
	return patch, nil
}

func jsonEqual(a, b json.RawMessage) bool {
	if bytes.Equal(a, b) {
		return true
	}
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	xb, _ := json.Marshal(x)
	yb, _ := json.Marshal(y)
	return bytes.Equal(xb, yb)
}

func (s *Service) recordHookError(ctx context.Context, item *domain.WorkItem, err error) {
	fields := decodeFieldsMap(item.Fields)
	fields["last_hook_error"] = err.Error()
	_ = s.saveItemFields(ctx, item, fields)
}

func (s *Service) clearHookError(ctx context.Context, item *domain.WorkItem) {
	fields := decodeFieldsMap(item.Fields)
	if _, ok := fields["last_hook_error"]; !ok {
		return
	}
	delete(fields, "last_hook_error")
	_ = s.saveItemFields(ctx, item, fields)
}

func instanceConfig(inst *domain.WorkflowInstance, adapterType string) forgeInstanceConfig {
	if inst == nil {
		return forgeInstanceConfig{}
	}
	for _, ic := range inst.IntegrationConfigs {
		if strings.EqualFold(ic.AdapterType, adapterType) && len(ic.Config) > 0 {
			var cfg forgeInstanceConfig
			if err := json.Unmarshal(ic.Config, &cfg); err == nil {
				return cfg
			}
		}
	}
	return forgeInstanceConfig{}
}

func resolveLinkedNumber(ctx context.Context, store domain.Store, inst *domain.WorkflowInstance, item *domain.WorkItem, adapter, serviceType string) (string, int64, bool) {
	links, err := store.ListExternalLinks(ctx, item.ID)
	if err == nil {
		for _, l := range links {
			if l.Adapter == adapter && l.ServiceType == serviceType {
				if r, n, ok := ParseRepoRef(l.ExternalID); ok {
					return r, n, true
				}
			}
		}
	}
	ic := instanceConfig(inst, adapter)
	var repoKey, numKey string
	switch {
	case adapter == "github" && serviceType == "issue":
		repoKey, numKey = "github_repo", "github_issue_number"
	case adapter == "github" && serviceType == "pull_request":
		repoKey, numKey = "github_repo", "github_pr_number"
	case adapter == "combine" && serviceType == "issue":
		repoKey, numKey = "combine_repo", "combine_issue_number"
	case adapter == "combine" && serviceType == "pull_request":
		repoKey, numKey = "combine_repo", "combine_pr_number"
	}
	repo := firstNonEmpty(stringField(item.Fields, repoKey), ic.Repo)
	num := int64Field(item.Fields, numKey)
	if repo != "" && num > 0 {
		return repo, num, true
	}
	return "", 0, false
}

type issueRef struct {
	Repo   string
	Number int64
}

// linkedIssues returns every issue on adapter linked to item: its external
// links, its <adapter>_issue_number field and, for GitHub, its github_issues
// field, a list of numbers or "owner/name#42" references.
func linkedIssues(ctx context.Context, store domain.Store, inst *domain.WorkflowInstance, item *domain.WorkItem, adapter string) []issueRef {
	var out []issueRef
	add := func(repo string, num int64) {
		if repo == "" || num <= 0 || slices.ContainsFunc(out, func(r issueRef) bool {
			return r.Number == num && strings.EqualFold(r.Repo, repo)
		}) {
			return
		}
		out = append(out, issueRef{Repo: repo, Number: num})
	}
	if links, err := store.ListExternalLinks(ctx, item.ID); err == nil {
		for _, l := range links {
			if l.Adapter == adapter && l.ServiceType == "issue" {
				if r, n, ok := ParseRepoRef(l.ExternalID); ok {
					add(r, n)
				}
			}
		}
	}
	repo := firstNonEmpty(stringField(item.Fields, adapter+"_repo"), instanceConfig(inst, adapter).Repo)
	add(repo, int64Field(item.Fields, adapter+"_issue_number"))
	if adapter != "github" {
		return out
	}
	v := decodeFieldsMap(item.Fields)["github_issues"]
	list, ok := v.([]any)
	if !ok {
		list = []any{v}
	}
	for _, e := range list {
		switch x := e.(type) {
		case float64:
			add(repo, int64(x))
		case string:
			if r, n, ok := ParseRepoRef(x); ok {
				add(r, n)
			} else if n, err := strconv.ParseInt(strings.TrimPrefix(strings.TrimSpace(x), "#"), 10, 64); err == nil {
				add(repo, n)
			}
		}
	}
	return out
}

// ParseRepoRef splits "owner/name#42" into ("owner/name", 42, true).
func ParseRepoRef(ref string) (string, int64, bool) {
	idx := strings.LastIndex(ref, "#")
	if idx <= 0 || idx >= len(ref)-1 {
		return "", 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(ref[idx+1:]), 10, 64)
	if err != nil || n <= 0 {
		return "", 0, false
	}
	return strings.TrimSpace(ref[:idx]), n, true
}

func decodeFieldsMap(raw json.RawMessage) map[string]any {
	out := map[string]any{}
	if len(bytes.TrimSpace(raw)) == 0 {
		return out
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err == nil && parsed != nil {
		maps.Copy(out, parsed)
	}
	return out
}

func stringField(raw json.RawMessage, key string) string {
	m := decodeFieldsMap(raw)
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	s, ok := v.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(s)
}

func boolField(raw json.RawMessage, key string) bool {
	m := decodeFieldsMap(raw)
	v, ok := m[key]
	if !ok || v == nil {
		return false
	}
	b, ok := v.(bool)
	return ok && b
}

func int64Field(raw json.RawMessage, key string) int64 {
	m := decodeFieldsMap(raw)
	v, ok := m[key]
	if !ok || v == nil {
		return 0
	}
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	case json.Number:
		parsed, _ := n.Int64()
		return parsed
	case string:
		parsed, _ := strconv.ParseInt(strings.TrimSpace(n), 10, 64)
		return parsed
	default:
		return 0
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func mustMarshalJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage("{}")
	}
	return b
}

// renderHookText renders the text of h. The text of an imported template came from
// someone else, so it never reaches text/template: only Flow's own grammar, over the
// item alone.
func (s *Service) renderHookText(ctx context.Context, h domain.IntegrationHook, text string, item *domain.WorkItem, reason string) string {
	if !h.Imported {
		return renderTemplate(text, item, reason)
	}
	return domain.RenderRuleTemplate(text, map[string]any{"item": s.itemScope(ctx, item)})
}

// CheckImportedHooks refuses, for a template that came from a catalog, a hook text that
// isn't in the grammar in which renderHookText renders it.
func CheckImportedHooks(t *domain.WorkflowTemplate) error {
	if !t.Imported {
		return nil
	}
	for i, h := range t.IntegrationHooks {
		var cfg hookConfig
		if len(h.Config) > 0 {
			_ = json.Unmarshal(h.Config, &cfg)
		}
		for _, text := range []string{cfg.Template, cfg.Comment} {
			parsed, err := domain.ParseRuleTemplate(text)
			if err == nil {
				err = bundle.ItemTemplate(parsed)
			}
			if err != nil {
				return fmt.Errorf("%w: integration_hooks[%d] (%s %s): the text of an imported template only takes placeholders such as {{item.title}}: %v",
					domain.ErrValidation, i, h.AdapterType, h.Action, err)
			}
		}
	}
	return nil
}

// renderTemplate replaces {{item.title}} and {{item.priority}} placeholders
// in the template string using Go's text/template package.
// templateAction matches a {{...}} action of a hook template.
var templateAction = regexp.MustCompile(`\{\{(.*?)\}\}`)

// templateFieldRef matches item.fields.<key> inside an action.
var templateFieldRef = regexp.MustCompile(`\bitem\.fields\.([A-Za-z0-9_\-]+)`)

// renderTemplate renders a hook template. Within {{...}} actions it
// understands item.id, item.title, item.priority and item.fields.<key> (empty
// when the field is missing; non-string values render as JSON), alongside
// text/template syntax such as {{if item.fields.response}}...{{end}}.
func renderTemplate(tmplStr string, item *domain.WorkItem, reason string) string {
	src := templateAction.ReplaceAllStringFunc(tmplStr, func(action string) string {
		inner := action[2 : len(action)-2]
		inner = templateFieldRef.ReplaceAllString(inner, `(index .Fields "$1")`)
		inner = strings.NewReplacer("item.id", ".Item.ID", "item.title", ".Item.Title", "item.priority", ".Item.Priority", "transition.reason", ".Reason").Replace(inner)
		return "{{" + inner + "}}"
	})

	t, err := template.New("hook").Option("missingkey=zero").Parse(src)
	if err != nil {
		return tmplStr
	}

	data := struct {
		Item struct {
			ID       string
			Title    string
			Priority string
		}
		Fields map[string]string
		Reason string
	}{Fields: map[string]string{}, Reason: defuseMentions(strings.TrimSpace(reason), nil)}
	data.Item.ID = item.ID
	data.Item.Title = item.Title
	data.Item.Priority = string(item.Priority)
	for k, v := range decodeFieldsMap(item.Fields) {
		switch x := v.(type) {
		case nil:
		case string:
			data.Fields[k] = x
		default:
			if b, err := json.Marshal(x); err == nil {
				data.Fields[k] = string(b)
			}
		}
	}

	var buf bytes.Buffer
	if err := t.Execute(&buf, data); err != nil {
		return tmplStr
	}
	return buf.String()
}
