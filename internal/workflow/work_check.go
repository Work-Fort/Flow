// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
)

// actionRequireCommits is the integration hook action that opts a transition
// into the hand-in check: the item's Combine branch must have commits beyond
// its base branch.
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
	repo := firstNonEmpty(cfg.Repo, stringField(item.Fields, "combine_repo"), instanceConfig(inst, "combine").Repo)
	if repo == "" {
		return refuse("no Combine repository is known for this item. Run `%s`, then try again", setField("combine_repo"))
	}
	base := trimBranch(firstNonEmpty(cfg.Base, stringField(item.Fields, "base_branch"), instanceConfig(inst, "github").DefaultBase, "main"))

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
	return nil
}

func trimBranch(s string) string {
	return strings.TrimPrefix(strings.TrimSpace(s), "refs/heads/")
}

// authorizeWorkCheckOverride decides whether req may skip the require_commits
// check. It goes by the authenticated caller, never by the actor the client
// names, and refuses when it cannot tell the caller from the item's worker.
func authorizeWorkCheckOverride(inst *domain.WorkflowInstance, item *domain.WorkItem, req TransitionRequest) error {
	if strings.TrimSpace(req.Reason) == "" {
		return fmt.Errorf("%w: overriding the work check requires a reason", domain.ErrValidation)
	}
	return refuseItemWorker(inst, item, req.CallerIDs, req.ActorAgentID, "override the work check")
}

// refuseItemWorker returns domain.ErrPermissionDenied when the authenticated
// caller, or the actor they name, is item's own worker, or when Flow cannot
// tell. action completes "the item's own worker cannot ...".
func refuseItemWorker(inst *domain.WorkflowInstance, item *domain.WorkItem, callerIDs []string, actorID, action string) error {
	if len(callerIDs) == 0 {
		return fmt.Errorf("%w: an authenticated caller is required to %s", domain.ErrPermissionDenied, action)
	}
	var workers []string
	if cfg, ok := runtimeConfig(inst); ok {
		if len(cfg.WorkerIdentity) == 0 {
			return fmt.Errorf("%w: nobody can %s until worker_identity is set in the instance's runtime config, because Flow cannot tell you from the item's worker", domain.ErrPermissionDenied, action)
		}
		workers = append(workers, cfg.WorkerIdentity...)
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

func (s *Service) auditWorkCheckOverride(ctx context.Context, inst *domain.WorkflowInstance, item *domain.WorkItem, transitionID string, req TransitionRequest) {
	s.recordAudit(ctx, inst, domain.AuditEvent{
		Type:       domain.AuditEventWorkCheckOverridden,
		AgentID:    req.CallerIDs[0],
		WorkflowID: item.InstanceID,
		Payload: mustMarshalJSON(map[string]any{
			"work_item_id":   item.ID,
			"transition_id":  transitionID,
			"reason":         req.Reason,
			"actor_agent_id": req.ActorAgentID,
		}),
	})
}
