// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// maxListedCommits caps the unapproved commits named in a refused merge.
const maxListedCommits = 10

// mergeErrorPrefix starts every error of a merge_pr call to the forge, so that
// a sync can tell a failed merge from other hook errors.
const mergeErrorPrefix = "merge pull request "

// mergedHeadTimeout bounds reading a merged pull request's head, so that a slow
// forge does not hold up closing the item.
const mergedHeadTimeout = 15 * time.Second

var fullSHA = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

func normalizeSHA(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

func approveCommitCommand(itemID, commit string) string {
	return fmt.Sprintf("flow approve %s --commit %s", itemID, commit)
}

// mergeHookError returns item's last_hook_error if a failed merge left it.
func mergeHookError(item *domain.WorkItem) string {
	msg := stringField(item.Fields, "last_hook_error")
	// Older versions wrote some merge errors with a "merge_pr: " prefix.
	if strings.HasPrefix(msg, mergeErrorPrefix) || strings.HasPrefix(msg, "merge_pr: ") {
		return msg
	}
	return ""
}

// mergePullRequest merges the pull request linked to item, but only if its
// live head is the approved commit and its checks have passed; override skips
// only the checks. The merge is pinned to that commit, so the
// forge rejects a push that lands after the check. With a Combine repository
// and Combine's upstream PR API, the pull request is read and merged through
// Combine; otherwise through adapterName.
func (s *Service) mergePullRequest(ctx context.Context, inst *domain.WorkflowInstance, cfg hookConfig, adapterName string, item *domain.WorkItem, ov hookOverrides) error {
	policy, err := s.checkMergePolicy(ctx, inst, ov.caller)
	if err != nil {
		return err
	}
	asActor := policy != nil
	notConfigured := fmt.Errorf("pull request merger %q not configured", adapterName)
	forge, hasForge := s.forges.Get(adapterName)
	var access upstreamPRs
	if adapterName == "github" {
		if a, err := s.upstreamPRAccess(inst, item); err == nil && a.viaCombine() {
			access = a
		}
	}
	var merger domain.PullRequestMerger
	if !access.viaCombine() {
		if !hasForge {
			return notConfigured
		}
		var ok bool
		if merger, ok = forge.(domain.PullRequestMerger); !ok && !asActor {
			return notConfigured
		}
		access = upstreamPRs{github: forge}
	}
	// Only merge PRs Flow linked to this item (opened via open_pr or
	// reconciled via webhook/sync).
	repo, num, err := s.linkedPullRequest(ctx, item.ID, adapterName)
	if err != nil {
		return fmt.Errorf("merge_pr: %w", err)
	}
	ref := fmt.Sprintf("%s%s#%d", mergeErrorPrefix, repo, num)

	// With merge and rebase the branch's own commits stay, and releases read
	// those. A squash leaves only this title.
	method, commitTitle := mergeMethod(cfg, inst, adapterName, item), publicPRTitle(item)
	if isSquash(method) {
		if commitTitle, err = squashTitle(item); err != nil {
			return fmt.Errorf("%s refused: %w", ref, err)
		}
	}

	live, err := access.get(ctx, repo, num)
	if err != nil {
		return fmt.Errorf("%s refused: could not read its current head, so nothing was merged. Try again in a minute: %w", ref, err)
	}
	if live.Merged {
		return fmt.Errorf("%s: %w: it is already merged. Run `flow items sync %s` to update the item", ref, domain.ErrInvalidState, item.ID)
	}
	head, approved := normalizeSHA(live.HeadSHA), normalizeSHA(item.ApprovedCommit)
	if head == "" {
		return fmt.Errorf("%s refused: %w: the forge did not report its current head, so nothing was merged", ref, domain.ErrInvalidState)
	}
	if err := ov.peer.checkHead(approved); err != nil {
		return fmt.Errorf("%s refused: %w", ref, err)
	}
	if head != approved {
		return fmt.Errorf("%s refused: %w: %s", ref, domain.ErrCommitNotApproved, describeUnapproved(ctx, access.github, repo, item.ID, approved, head))
	}

	// Read the checks of exactly the commit that gets merged.
	reader := s.checkReader(access)
	report, checksErr := readChecksFrom(ctx, reader, repo, approved, instanceConfig(inst, adapterName).NonBlockingChecks)
	missing := false
	if checksErr == nil && report.total == 0 {
		missing, checksErr = s.checksExpected(ctx, reader, inst.ID, repo, live)
	}
	override := ov.checks
	overridden := checksErr != nil || missing || len(report.blocking) > 0
	if overridden && override == nil {
		if missing {
			return fmt.Errorf("%s refused: %w: %s", ref, domain.ErrChecksNotPassed, describeMissingChecks(item.ID, approved))
		}
		if checksErr != nil {
			return fmt.Errorf("%s refused: %s: %w", ref, describeUnreadableChecks(item.ID, approved), checksErr)
		}
		return fmt.Errorf("%s refused: %w: %s", ref, domain.ErrChecksNotPassed, report.describeRefusal(item.ID, approved))
	}

	title := fmt.Sprintf("%s (#%d)", commitTitle, num)
	if err := s.recordMerger(ctx, item.ID, num, approved, ov.principal); err != nil {
		return fmt.Errorf("%s refused: could not record who merges it, so nothing was merged: %w", ref, err)
	}
	var res *domain.MergePullRequestResult
	if asActor {
		combineRepo := firstNonEmpty(access.combineRepo, stringField(item.Fields, "combine_repo"), instanceConfig(inst, "combine").Repo)
		if adapterName == "combine" {
			combineRepo = repo
		}
		res, err = s.mergeAsActor(ctx, actorMerge{inst: inst, itemID: item.ID, actor: ov.caller, adapter: adapterName, combineRepo: combineRepo,
			number: num, base: live.TargetBranch, head: approved, method: method, title: title})
	} else if access.viaCombine() {
		res, err = access.combine.MergeUpstreamPullRequest(ctx, domain.MergeUpstreamPullRequestInput{
			Repo:        access.combineRepo,
			Number:      num,
			HeadSHA:     approved,
			Method:      method,
			CommitTitle: title,
			OnBehalfOf:  ov.actor,
		})
	} else {
		res, err = merger.MergePullRequest(ctx, domain.MergePullRequestInput{
			Repo:        repo,
			Number:      num,
			SHA:         approved,
			Method:      method,
			CommitTitle: title,
		})
	}
	if err != nil {
		// Whoever merges it later is not this caller.
		if derr := s.store.DeletePRMerger(context.WithoutCancel(ctx), item.ID); derr != nil {
			log.Warn("could not remove the merger record of a pull request that was not merged", "work_item", item.ID, "err", derr)
		}
	}
	if errors.Is(err, domain.ErrPullRequestChanged) {
		return fmt.Errorf("%s: the pull request changed during the merge, so nothing was merged. Run `flow items sync %s`, then retry the merge: %w", ref, item.ID, err)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", ref, err)
	}
	if overridden {
		s.auditChecksOverride(ctx, inst, item, override, repo, num, approved, report, missing, checksErr)
	}
	fields := decodeFieldsMap(item.Fields)
	fields["github_pr_merged"] = true
	fields["github_pr_state"] = "closed"
	fields["github_pr_head_sha"] = approved
	if res.SHA != "" {
		fields["github_pr_merge_sha"] = res.SHA
	}
	if err := s.saveItemFields(ctx, item, fields); err != nil {
		return err
	}
	payload := map[string]any{
		"work_item_id": item.ID,
		"adapter":      adapterName,
		"repo":         repo,
		"pr_number":    num,
		"head_sha":     approved,
		"merge_sha":    res.SHA,
		"method":       method,
	}
	if asActor {
		payload["via"] = "combine"
		payload["already_merged"] = res.AlreadyMerged
	} else if access.viaCombine() {
		payload["via"] = "combine"
		payload["already_merged"] = res.AlreadyMerged
		payload["base_synced"] = res.BaseSynced
		payload["branch_deleted"] = res.BranchDeleted
		if res.BranchDeleteWarning != "" {
			payload["branch_delete_warning"] = res.BranchDeleteWarning
		}
	}
	s.recordAudit(ctx, inst, domain.AuditEvent{
		Type:       domain.AuditEventForgePRMerged,
		AgentID:    ov.actor,
		WorkflowID: item.InstanceID,
		Payload:    mustMarshalJSON(payload),
	})
	return nil
}

// describeUnapproved says which commits await approval and how to approve them.
func describeUnapproved(ctx context.Context, forge domain.GitForge, repo, itemID, approved, head string) string {
	var b strings.Builder
	b.WriteString("nothing was merged.\n")
	if approved == "" {
		fmt.Fprintf(&b, "Approved commit: none recorded\nNew head: %s\n", head)
	} else {
		fmt.Fprintf(&b, "Approved commit: %s\nNew head: %s\n", approved, head)
		commits, total, err := listUnapproved(ctx, forge, repo, approved, head)
		if err != nil {
			log.Warn("list unapproved commits", "work_item", itemID, "repo", repo, "err", err)
			b.WriteString("The unapproved commits could not be listed. The branch may have been force-pushed, so review the whole pull request.\n")
		} else {
			b.WriteString("Unapproved commits:\n")
			for _, c := range commits {
				fmt.Fprintf(&b, "  %s %s\n", cleanSHA(c.SHA), cleanText(c.Subject, 100))
			}
			if more := total - len(commits); more > 0 {
				fmt.Fprintf(&b, "  and %d more\n", more)
			}
		}
	}
	fmt.Fprintf(&b, "Review the new head. To approve it, someone who may approve the publish gate runs:\n  %s\nThen retry the merge.", approveCommitCommand(itemID, head))
	return b.String()
}

func listUnapproved(ctx context.Context, forge domain.GitForge, repo, approved, head string) ([]domain.ForgeCommit, int, error) {
	if forge == nil {
		return nil, 0, errors.New("no configured forge can list commits")
	}
	lister, ok := forge.(domain.CommitLister)
	if !ok {
		return nil, 0, fmt.Errorf("%s cannot list commits", forge.Name())
	}
	commits, total, err := lister.ListCommitsBetween(ctx, repo, approved, head, maxListedCommits)
	if err == nil && len(commits) == 0 {
		err = errors.New("no commits returned")
	}
	return commits, total, err
}

// ApproveCommitRequest approves the current head of a work item's open pull
// request.
type ApproveCommitRequest struct {
	WorkItemID string
	// Commit is the full SHA the approver reviewed.
	Commit string
	// AgentID is the approver the client names. It is only audited and checked
	// against the item's worker; permission goes by CallerIDs.
	AgentID string
	// CallerIDs are the names of the authenticated caller, canonical name first.
	CallerIDs []string
	Comment   string
	// AuthMethod and Approver are as in ApproveRequest.
	AuthMethod string
	Approver   Approver
}

// ApproveCommit makes req.Commit the commit Flow may merge for an item whose
// pull request is open. It only reads from the forge, and the item keeps its
// step. Errors:
//   - domain.ErrValidation if Commit is not a full SHA
//   - domain.ErrPermissionDenied if the caller is the item's worker or may not
//     approve the publish gate
//   - domain.ErrInvalidState if the item's pull request is not open, or its
//     head is not Commit
//   - domain.ErrSignatureRequired if the publish gate requires signatures
func (s *Service) ApproveCommit(ctx context.Context, req ApproveCommitRequest) (*domain.WorkItem, error) {
	commit := normalizeSHA(req.Commit)
	if !fullSHA.MatchString(commit) {
		return nil, fmt.Errorf("%w: commit must be a full commit SHA", domain.ErrValidation)
	}
	w, err := s.store.GetWorkItem(ctx, req.WorkItemID)
	if err != nil {
		return nil, err
	}
	if b, err := s.peerBinding(ctx, w.ID); err != nil {
		return nil, err
	} else if b != nil && b.HeadSHA != commit {
		return nil, revisionMismatch("the item is only for %s; another commit needs a new handoff", b.HeadSHA)
	}
	_, tmpl, inst, err := s.loadCurrentContext(ctx, w)
	if err != nil {
		return nil, err
	}
	if err := s.refuseItemWorker(inst, w, req.CallerIDs, req.AgentID, "approve a commit"); err != nil {
		return nil, err
	}
	for _, gate := range publishGates(tmpl) {
		// A commit approval stands in for one at the gate, and has no signature.
		if requiresSignature(&gate) {
			return nil, fmt.Errorf("%w: the gate %s takes only signed approvals. Send the item back for rework and approve the new commit there", domain.ErrSignatureRequired, firstNonEmpty(gate.Name, gate.Key))
		}
		if gate.Approval != nil && gate.Approval.NoSelfApproval {
			if err := s.refuseOwnApproval(ctx, w, req.Approver, append([]string{req.AgentID}, req.CallerIDs...)...); err != nil {
				return nil, err
			}
		}
		if err := s.checkGateIdentity(ctx, &gate, req.AuthMethod, req.Approver, req.CallerIDs[0]); err != nil {
			return nil, err
		}
		if gate.Approval != nil && gate.Approval.RequiredApprovers > 1 {
			return nil, fmt.Errorf("%w: the gate %s takes %d approvers. Send the item back for rework and approve the new commit there", domain.ErrInvalidState, firstNonEmpty(gate.Name, gate.Key), gate.Approval.RequiredApprovers)
		}
	}
	if !atOpenPRStep(tmpl, w.CurrentStepID) {
		return nil, fmt.Errorf("%w: a commit can only be approved while the item's GitHub pull request is open. At a gate step, approve without a commit", domain.ErrInvalidState)
	}
	caller := req.CallerIDs[0]
	l, err := s.loadLinkedOpenPR(ctx, w.ID, caller)
	if err != nil {
		return nil, err
	}
	head := normalizeSHA(l.pr.HeadSHA)
	if head != commit {
		return nil, fmt.Errorf("%w: the head of pull request %s#%d is %q, not %s, so nothing was approved. Review the current head, then approve that commit", domain.ErrInvalidState, l.repo, l.num, head, commit)
	}

	patch := &domain.WorkItemPatch{
		ApprovedCommit: &commit,
		FieldsPatch:    map[string]json.RawMessage{"github_pr_head_sha": mustMarshalJSON(commit)},
	}
	if mergeHookError(l.item) != "" {
		patch.FieldsPatch["last_hook_error"] = nil
	}
	updated, err := s.store.PatchWorkItem(ctx, w.ID, patch)
	if err != nil {
		return nil, err
	}
	s.auditPR(ctx, l, domain.AuditEventForgeCommitApproved, caller, nil, auditActor(map[string]any{
		"old_commit": l.item.ApprovedCommit,
		"new_commit": commit,
		"actor":      caller,
		"comment":    req.Comment,
	}, caller, req.AgentID))
	return updated, nil
}

// atOpenPRStep reports whether stepID is where items wait for their pull
// request to merge: a merge_pr transition leaves it or an open_pr one enters it.
func atOpenPRStep(tmpl *domain.WorkflowTemplate, stepID string) bool {
	for _, tr := range tmpl.Transitions {
		if (tr.FromStepID == stepID && transitionHasAction(tmpl, tr.ID, "merge_pr")) ||
			(tr.ToStepID == stepID && transitionHasAction(tmpl, tr.ID, "open_pr")) {
			return true
		}
	}
	return false
}

// publishGates returns the gate steps left by a transition that opens a PR.
func publishGates(tmpl *domain.WorkflowTemplate) []domain.Step {
	var gates []domain.Step
	for _, st := range tmpl.Steps {
		for _, tr := range tmpl.Transitions {
			if st.Type == domain.StepTypeGate && tr.FromStepID == st.ID && transitionHasAction(tmpl, tr.ID, "open_pr") {
				gates = append(gates, st)
				break
			}
		}
	}
	return gates
}

// flagUnapprovedMerge audits a merge made outside Flow whose head is not the
// approved commit, and warns the Lead. The merge has already happened, so
// nothing here may stop the item from closing. Flow's own merges are pinned to
// the approved commit and never match.
func (s *Service) flagUnapprovedMerge(ctx context.Context, inst *domain.WorkflowInstance, item *domain.WorkItem, pr *domain.ForgePullRequest, triggeredBy string) {
	approved := normalizeSHA(item.ApprovedCommit)
	repo := firstNonEmpty(stringField(item.Fields, "github_repo"), instanceConfig(inst, "github").Repo)
	if approved == "" || repo == "" || pr.Number <= 0 {
		return
	}
	head := normalizeSHA(s.mergedHead(ctx, inst, repo, item, pr))
	if head == "" {
		log.Warn("pull request merged, but its head is unknown; cannot tell whether it was approved", "work_item", item.ID, "repo", repo, "pr", pr.Number)
		return
	}
	if head == approved {
		return
	}
	s.recordAudit(ctx, inst, domain.AuditEvent{
		Type:       domain.AuditEventForgeUnapprovedMerge,
		AgentID:    triggeredBy,
		WorkflowID: item.InstanceID,
		Payload: mustMarshalJSON(map[string]any{
			"work_item_id":    item.ID,
			"repo":            repo,
			"pr_number":       pr.Number,
			"approved_commit": approved,
			"merged_commit":   head,
		}),
	})

	if s.chat == nil || !instanceConfig(inst, "github").Events {
		return
	}
	cfg, _ := runtimeConfig(inst)
	channel := s.workerNotifyChannel(ctx, inst, cfg, item)
	if channel == "" {
		return
	}
	link := fmt.Sprintf("[%s#%d](%s)", repo, pr.Number, safeURL(pr.URL, fmt.Sprintf("https://github.com/%s/pull/%d", repo, pr.Number)))
	text := fmt.Sprintf("⚠️ PR %s was merged outside Flow with commits nobody approved. Approved: `%s`. Merged: `%s`. Please review what was added.%s",
		link, cleanSHA(approved), cleanSHA(head), itemRefs([]*domain.WorkItem{item}))
	// The key keeps a webhook and a sync that see the merge at the same time
	// from posting twice.
	key := fmt.Sprintf("github:unapproved-merge:%s#%d:%s", strings.ToLower(repo), pr.Number, item.ID)
	if _, err := s.postNotice(context.WithoutCancel(ctx), inst, domain.ChatNotice{
		Channel: channel, Content: text, Mentions: notifyMentions(inst, item), IdempotencyKey: noticeKey(key, channel),
	}, map[string]any{"work_item_id": item.ID}); err != nil {
		log.Warn("unapproved merge notice failed", "work_item", item.ID, "channel", channel, "err", err)
	}
}

// mergedHead returns the head commit of the merged pull request pr. Combine's
// merge events carry only the merge commit, so the forge is asked; if it does
// not answer, the last head Flow saw is used.
func (s *Service) mergedHead(ctx context.Context, inst *domain.WorkflowInstance, repo string, item *domain.WorkItem, pr *domain.ForgePullRequest) string {
	if pr.HeadSHA != "" {
		return pr.HeadSHA
	}
	if s.forges != nil {
		if access, err := s.upstreamPRAccess(inst, item); err == nil {
			ctx, cancel := context.WithTimeout(ctx, mergedHeadTimeout)
			defer cancel()
			live, err := access.get(ctx, repo, pr.Number)
			if err == nil && live.HeadSHA != "" {
				return live.HeadSHA
			}
			log.Warn("could not read the head of a merged pull request; using the last one seen", "work_item", item.ID, "repo", repo, "pr", pr.Number, "err", err)
		}
	}
	return stringField(item.Fields, "github_pr_head_sha")
}
