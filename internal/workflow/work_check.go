// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// actionRequireCommits is the integration hook action that opts a transition
// into the hand-in check: the item's Combine branch must have commits beyond
// its base branch, and a tip other than the one last sent back for rework.
const actionRequireCommits = "require_commits"

// requireCommits refuses with domain.ErrHandInRefused when item has no pushed
// work. Any other error means the check itself could not be made, which also
// blocks the transition.
func (s *Service) requireCommits(ctx context.Context, inst *domain.WorkflowInstance, cfg hookConfig, item *domain.WorkItem) error {
	refuse := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s. The item has not moved", domain.ErrHandInRefused, fmt.Sprintf(format, args...))
	}
	setField := func(field string) string {
		return fmt.Sprintf(`flow items update %s --fields-patch '{"%s":"<%s>"}'`, item.ID, field, strings.ReplaceAll(field, "_", "-"))
	}

	branch := trimBranch(stringField(item.Fields, "combine_branch"))
	if branch == "" {
		return refuse("combine_branch is not set. Commit your work, push the branch to Combine, run `%s`, then try again", setField("combine_branch"))
	}
	repo := handInRepo(inst, cfg, item)
	if repo == "" {
		return refuse("no Combine repository is known for this item. Run `%s`, then try again", setField("combine_repo"))
	}
	base := handInBase(inst, cfg, item)

	cmp, ok := s.forges.Comparer("combine")
	if !ok {
		return errors.New("cannot check the branch for commits because Flow has no Combine connection configured. The item has not moved; ask an operator to configure Combine")
	}
	res, err := cmp.CompareBranch(ctx, repo, branch, base)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return refuse("repository %q does not exist in Combine. Run `%s`, then try again", repo, setField("combine_repo"))
	case err != nil:
		return fmt.Errorf("could not check branch %q of %q in Combine. The item has not moved; try again in a minute: %w", branch, repo, err)
	case !res.BranchExists:
		return refuse("branch %q does not exist in Combine repository %q. Commit your work, run `git push origin HEAD:refs/heads/%s` (or correct combine_branch), then try again", branch, repo, branch)
	case !res.BaseExists:
		return refuse("base branch %q does not exist in Combine repository %q. Run `%s`, then try again", base, repo, setField("base_branch"))
	case !res.HasNewCommits:
		return refuse("branch %q has no commits beyond %q in Combine repository %q. Commit your work, run `git push origin HEAD:refs/heads/%s`, then try again", branch, base, repo, branch)
	}

	sent, err := s.store.GetSentBackCommit(ctx, item.ID)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return nil
	case err != nil:
		return fmt.Errorf("could not check branch %q for commits since the item was sent back. The item has not moved; try again in a minute: %w", branch, err)
	}
	// The commit alone decides: the same commit under another branch name is
	// not new work either.
	if normalizeSHA(res.Tip) == normalizeSHA(sent.Commit) {
		from := ""
		if sent.Branch != branch || sent.Repo != repo {
			from = fmt.Sprintf(" as branch %q of %q", sent.Branch, sent.Repo)
		}
		return refuse("branch %q in Combine repository %q is still at commit %s, which was sent back for rework%s. Commit your rework, run `git push origin HEAD:refs/heads/%s` (add --force-with-lease after a rebase), then try again. If no new commit is needed, ask your Lead", branch, repo, sent.Commit, from, branch)
	}
	return nil
}

func handInRepo(inst *domain.WorkflowInstance, cfg hookConfig, item *domain.WorkItem) string {
	return firstNonEmpty(cfg.Repo, stringField(item.Fields, "combine_repo"), instanceConfig(inst, "combine").Repo)
}

func handInBase(inst *domain.WorkflowInstance, cfg hookConfig, item *domain.WorkItem) string {
	return trimBranch(firstNonEmpty(cfg.Base, stringField(item.Fields, "base_branch"), instanceConfig(inst, "github").DefaultBase, "main"))
}

// sentBackTipTimeout bounds reading the branch tip of an item that is sent
// back, so that a slow Combine does not hold up the rejection.
const sentBackTipTimeout = 10 * time.Second

// moveItem commits item's step change. If that sends the item back for rework,
// it first records the tip of its branch, before a worker can push or hand in
// again. Not being able to record it never stops the move.
func (s *Service) moveItem(ctx context.Context, tmpl *domain.WorkflowTemplate, inst *domain.WorkflowInstance, item *domain.WorkItem, toStepID string) error {
	if !tmpl.HasStep(toStepID) {
		return fmt.Errorf("%w: template %q has no step %s", domain.ErrForeignStep, tmpl.Name, toStepID)
	}
	if err := CheckTimedWake(tmpl, item, toStepID); err != nil {
		return err
	}
	subject, err := s.resolveGateSubject(ctx, tmpl, item, toStepID)
	if err != nil {
		return err
	}
	if cfg, ok := s.sendsBack(ctx, tmpl, item, toStepID); ok {
		if err := s.recordSentBackCommit(ctx, inst, cfg, item); err != nil {
			log.Warn("could not record the commit that was sent back; the next hand-in is not checked for new commits since then", "work_item", item.ID, "err", err)
			// A commit left from an earlier round must not count for this one.
			s.forgetSentBackCommit(ctx, item.ID)
		}
	}
	fromStepID := item.CurrentStepID
	// Compare-and-swap on the step: of two concurrent moves from the same
	// step only one applies, the other gets domain.ErrStaleWrite. Only the
	// step is written, so fields written meanwhile (say, by open_pr) stay.
	// What a gate approves is saved in the same transaction.
	patch := &domain.WorkItemPatch{CurrentStepID: &toStepID, ExpectedStepID: &fromStepID, GateSubject: subject}
	if startsActive(tmpl, item, toStepID) && inst.MaxWIP > 0 && !gateDecisionFrom(ctx).overMaxWIP {
		patch.MaxWIP = &domain.MaxWIPCheck{InstanceID: inst.ID, InactiveStepIDs: inactiveSteps(tmpl)}
	}
	decision := gateDecisionFrom(ctx)
	if decision.subjectID != "" {
		patch.ExpectedSubjectID = &decision.subjectID
	}
	moved, err := s.store.PatchWorkItem(ctx, item.ID, patch)
	if err != nil {
		return err
	}
	*item = *moved
	s.peerItemMoved(ctx, tmpl, item)
	s.hints.send(ItemHint{InstanceID: item.InstanceID, WorkItemID: item.ID, Event: domain.TriggerItemEnteredStep})
	if subject != nil {
		s.recordAudit(ctx, inst, domain.AuditEvent{
			Type: domain.AuditEventGateSubjectFrozen, AgentID: decision.actor, WorkflowID: item.InstanceID,
			Payload: mustMarshalJSON(map[string]any{"work_item_id": item.ID, "subject": subject}),
		})
	}
	s.syncItemSchedules(ctx, tmpl, item, true)
	s.closeLeftGateCards(ctx, tmpl, inst, item, fromStepID)
	return nil
}

// sendsBack reports whether moving item to toStepID returns it to a step it was
// handed in from, and the config of that hand-in's require_commits hook. A
// return without a hand-in since the last one (say, after a pause) does not
// count: commits pushed meanwhile were never reviewed.
func (s *Service) sendsBack(ctx context.Context, tmpl *domain.WorkflowTemplate, item *domain.WorkItem, toStepID string) (hookConfig, bool) {
	handIns := map[string]hookConfig{}
	for _, tr := range tmpl.Transitions {
		if tr.FromStepID != toStepID {
			continue
		}
		for _, h := range tmpl.IntegrationHooks {
			if h.TransitionID == tr.ID && h.Action == actionRequireCommits && isBlockingForgeHook(h) {
				var cfg hookConfig
				if len(h.Config) > 0 {
					_ = json.Unmarshal(h.Config, &cfg)
				}
				handIns[tr.ID] = cfg
			}
		}
	}
	if len(handIns) == 0 {
		return hookConfig{}, false
	}
	history, err := s.store.GetTransitionHistory(ctx, item.ID)
	if err != nil {
		log.Warn("could not read the history of a returning item; the next hand-in may not be checked for new commits", "work_item", item.ID, "err", err)
		return hookConfig{}, false
	}
	for _, h := range slices.Backward(history) {
		if cfg, ok := handIns[h.TransitionID]; ok {
			return cfg, true
		}
		if h.ToStepID == toStepID {
			break
		}
	}
	return hookConfig{}, false
}

func (s *Service) recordSentBackCommit(ctx context.Context, inst *domain.WorkflowInstance, cfg hookConfig, item *domain.WorkItem) error {
	branch := trimBranch(stringField(item.Fields, "combine_branch"))
	repo := handInRepo(inst, cfg, item)
	if branch == "" || repo == "" {
		return errors.New("the item names no Combine branch or repository")
	}
	cmp, ok := s.forges.Comparer("combine")
	if !ok {
		return errors.New("no Combine connection is configured")
	}
	tipCtx, cancel := context.WithTimeout(ctx, sentBackTipTimeout)
	defer cancel()
	tip, err := cmp.BranchTip(tipCtx, repo, branch)
	if err != nil {
		return fmt.Errorf("read the tip of branch %q of %q: %w", branch, repo, err)
	}
	return s.store.SetSentBackCommit(ctx, &domain.SentBackCommit{WorkItemID: item.ID, Repo: repo, Branch: branch, Commit: normalizeSHA(tip)})
}

func (s *Service) forgetSentBackCommit(ctx context.Context, itemID string) {
	if err := s.store.DeleteSentBackCommit(ctx, itemID); err != nil {
		log.Warn("could not clear the commit that was sent back", "work_item", itemID, "err", err)
	}
}

func trimBranch(s string) string {
	return strings.TrimPrefix(strings.TrimSpace(s), "refs/heads/")
}

// authorizeWorkCheckOverride decides whether req may skip the require_commits
// check. It goes by the authenticated caller, never by the actor the client
// names, and refuses when it cannot tell the caller from the item's worker.
func (s *Service) authorizeWorkCheckOverride(inst *domain.WorkflowInstance, item *domain.WorkItem, req TransitionRequest) error {
	if strings.TrimSpace(req.Reason) == "" {
		return fmt.Errorf("%w: overriding the work check requires a reason", domain.ErrValidation)
	}
	return s.refuseItemWorker(inst, item, req.CallerIDs, req.ActorAgentID, "override the work check")
}

// refuseItemWorker returns domain.ErrPermissionDenied when the authenticated
// caller, or the actor they name, is item's own worker, or when Flow cannot
// tell. action completes "the item's own worker cannot ...".
//
// The worker is known by worker_identity, by local workers' names and by the
// names the local seed gave the local-worker role, which work_item:write
// cannot change; the item's current assignee is refused too.
// Earlier assignees are deliberately not: assignment says who should act next,
// not who did the work, and anyone with work_item:write could otherwise block a
// Lead for good by assigning them the item once.
//
// Without worker_identity Flow refuses everyone, except when it runs the
// workers on the local runtime: those always sign in under a local worker's
// name, so the names are enough to tell them from the local user.
func (s *Service) refuseItemWorker(inst *domain.WorkflowInstance, item *domain.WorkItem, callerIDs []string, actorID, action string) error {
	if len(callerIDs) == 0 {
		return fmt.Errorf("%w: an authenticated caller is required to %s", domain.ErrPermissionDenied, action)
	}
	var workers []string
	if cfg, ok := runtimeConfig(inst); ok {
		if len(cfg.WorkerIdentity) == 0 && !s.localWorkers() {
			return fmt.Errorf("%w: nobody can %s until worker_identity is set in the instance's runtime config, because Flow cannot tell you from the item's worker", domain.ErrPermissionDenied, action)
		}
		workers = append(workers, cfg.WorkerIdentity...)
	}
	if c := s.agentProviderConfig(); c != nil {
		// Seeded worker identities carry no groups; only their names tell.
		workers = append(workers, c.SeededWorkers...)
	}
	if a := strings.TrimSpace(item.AssignedAgentID); a != "" {
		workers = append(workers, a)
	}
	for _, id := range append(slices.Clone(callerIDs), actorID) {
		id = strings.TrimSpace(id)
		// Local workers sign in under a name per work item, which
		// worker_identity cannot list.
		local := strings.HasPrefix(strings.ToLower(id), domain.LocalWorkerPrincipalPrefix)
		if local || slices.ContainsFunc(workers, func(w string) bool { return strings.EqualFold(w, id) }) {
			return fmt.Errorf("%w: the item's own worker cannot %s. Commit and push your work, and ask your Lead", domain.ErrPermissionDenied, action)
		}
	}
	return nil
}

// localWorkers reports whether Flow runs its workers on the local runtime
// (--worker-runtime=local), whose workers' keys are only ever minted for
// domain.LocalWorkerPrincipal names.
func (s *Service) localWorkers() bool { return s.agentProviderConfig() != nil }

func (s *Service) auditWorkCheckOverride(ctx context.Context, inst *domain.WorkflowInstance, item *domain.WorkItem, transitionID string, req TransitionRequest) {
	s.recordAudit(ctx, inst, domain.AuditEvent{
		Type:       domain.AuditEventWorkCheckOverridden,
		AgentID:    req.CallerIDs[0],
		WorkflowID: item.InstanceID,
		Payload: mustMarshalJSON(auditActor(map[string]any{
			"work_item_id":  item.ID,
			"transition_id": transitionID,
			"reason":        req.Reason,
		}, req.CallerIDs[0], req.ActorAgentID)),
	})
}
