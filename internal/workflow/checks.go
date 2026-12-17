// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
)

// maxListedChecks caps the checks named in one message.
const maxListedChecks = 20

// checkReport is the one evaluation of a commit's checks that both the CI
// notice and the merge check go by.
type checkReport struct {
	total int
	// blocking are the checks that have not passed, unfinished ones included.
	blocking []domain.CommitCheck
	// ignored have not passed either, but the project lists them in
	// non_blocking_checks.
	ignored []domain.CommitCheck
	// unmatched are the listed names that no check on the commit has.
	unmatched []string
}

func checkPassed(c domain.CommitCheck) bool {
	switch c.State {
	case "success", "skipped", "neutral":
		return true
	}
	return false
}

func checkUnfinished(c domain.CommitCheck) bool {
	switch c.State {
	case "", "queued", "in_progress", "waiting", "requested", "pending", "expected":
		return true
	}
	return false
}

// evaluateChecks sorts checks by whether they block. A state it does not know
// blocks.
func evaluateChecks(checks []domain.CommitCheck, nonBlocking []string) checkReport {
	r := checkReport{total: len(checks)}
	for _, c := range checks {
		switch {
		case checkPassed(c):
		case slices.Contains(nonBlocking, c.Name):
			r.ignored = append(r.ignored, c)
		default:
			r.blocking = append(r.blocking, c)
		}
	}
	for _, name := range nonBlocking {
		if !slices.ContainsFunc(checks, func(c domain.CommitCheck) bool { return c.Name == name }) {
			r.unmatched = append(r.unmatched, name)
		}
	}
	byName := func(a, b domain.CommitCheck) int {
		return strings.Compare(a.Name+"\n"+a.State, b.Name+"\n"+b.State)
	}
	slices.SortFunc(r.blocking, byName)
	slices.SortFunc(r.ignored, byName)
	return r
}

// readChecks reads and evaluates the checks of a commit.
func readChecks(ctx context.Context, forge domain.GitForge, repo, sha string, nonBlocking []string) (checkReport, error) {
	reader, ok := forge.(domain.CheckReader)
	if !ok {
		return checkReport{}, fmt.Errorf("%w: %s cannot list checks", domain.ErrInvalidState, forge.Name())
	}
	return readChecksFrom(ctx, reader, repo, sha, nonBlocking)
}

// readChecksFrom reads and evaluates the checks of a commit with reader, which
// may be nil if no forge can list them.
func readChecksFrom(ctx context.Context, reader domain.CheckReader, repo, sha string, nonBlocking []string) (checkReport, error) {
	if reader == nil {
		return checkReport{}, fmt.Errorf("%w: no configured forge can list checks", domain.ErrInvalidState)
	}
	checks, err := reader.ListCommitChecks(ctx, repo, sha)
	if err != nil {
		return checkReport{}, err
	}
	return evaluateChecks(checks, nonBlocking), nil
}

// checksExpected reports whether a pull request commit without any check should
// have some, because the repository has CI: GitHub creates them only seconds
// after a push. Evidence is a run that Flow recorded recently, or a check on the
// pull request's base commit.
func (s *Service) checksExpected(ctx context.Context, reader domain.CheckReader, instanceID, repo string, pr *domain.ForgePullRequest) (bool, error) {
	records, err := s.handledGitHubEvents(ctx, instanceID)
	if err != nil {
		return false, fmt.Errorf("the commit has no checks, and Flow's records of earlier runs could not be read: %w", err)
	}
	if slices.ContainsFunc(records, func(r githubEventRecord) bool {
		return (r.Type == "ci" || r.Type == "workflow_run") && strings.EqualFold(r.UpstreamRepo, repo)
	}) {
		return true, nil
	}
	base := normalizeSHA(pr.BaseSHA)
	if base == "" {
		return false, fmt.Errorf("%w: the commit has no checks, and the forge did not report the base commit that shows whether the repository has any", domain.ErrInvalidState)
	}
	r, err := readChecksFrom(ctx, reader, repo, base, nil)
	if err != nil {
		return false, fmt.Errorf("the commit has no checks, and those of base branch %q (%s), which show whether the repository has any, could not be read: %w", pr.TargetBranch, base, err)
	}
	return r.total > 0, nil
}

func (r checkReport) unfinished() bool { return slices.ContainsFunc(r.blocking, checkUnfinished) }

// onlyCancelled reports whether every blocking check was cancelled, as happens
// when a newer push replaces a run, or went stale.
func (r checkReport) onlyCancelled() bool {
	return len(r.blocking) > 0 && !slices.ContainsFunc(r.blocking, func(c domain.CommitCheck) bool {
		return c.State != "cancelled" && c.State != "stale"
	})
}

// outcome identifies the result of the blocking checks. It is equal for equal
// results, so that a notice is posted only when the result changes.
func (r checkReport) outcome() string {
	if len(r.blocking) == 0 {
		return ciPassed
	}
	h := sha256.New()
	for _, c := range r.blocking {
		fmt.Fprintf(h, "%q %q\n", c.Name, c.State)
	}
	return "not_passed:" + hex.EncodeToString(h.Sum(nil)[:8])
}

// notes tells the Lead about non_blocking_checks, as text to append to a notice.
// Listed names without a check are mentioned only next to a blocking check: they
// may explain why a renamed job blocks, but a job may also just not have run.
func (r checkReport) notes() string {
	var b strings.Builder
	if len(r.ignored) > 0 {
		fmt.Fprintf(&b, " Did not pass, but does not block: %s.", checkList(r.ignored))
	}
	if len(r.blocking) > 0 && len(r.unmatched) > 0 {
		names := make([]string, len(r.unmatched))
		for i, n := range r.unmatched {
			names[i] = mdCode(n, 100)
		}
		fmt.Fprintf(&b, " No check on this commit is named %s, as listed in `non_blocking_checks`.", strings.Join(capList(names), ", "))
	}
	return b.String()
}

func checkList(checks []domain.CommitCheck) string {
	names := make([]string, len(checks))
	for i, c := range checks {
		names[i] = fmt.Sprintf("%s (%s)", mdCode(c.Name, 100), stateText(c))
	}
	return strings.Join(capList(names), ", ")
}

func stateText(c domain.CommitCheck) string {
	if c.State == "" {
		return "unfinished"
	}
	return strings.ReplaceAll(cleanText(c.State, 40), "_", " ")
}

func capList(list []string) []string {
	if extra := len(list) - maxListedChecks; extra > 0 {
		return append(slices.Clone(list[:maxListedChecks]), fmt.Sprintf("%d more", extra))
	}
	return list
}

// describeRefusal says which checks stopped a merge and what to do.
func (r checkReport) describeRefusal(itemID, commit string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "nothing was merged.\nCommit: %s\nNot passed:\n", commit)
	lines := make([]string, len(r.blocking))
	for i, c := range r.blocking {
		lines[i] = fmt.Sprintf("%s: %s", cleanText(c.Name, 100), stateText(c))
	}
	fmt.Fprintf(&b, "  %s\n", strings.Join(capList(lines), "\n  "))
	if len(r.unmatched) > 0 {
		names := make([]string, len(r.unmatched))
		for i, n := range r.unmatched {
			names[i] = cleanText(n, 100)
		}
		fmt.Fprintf(&b, "Listed in non_blocking_checks, but no check on this commit has the name (renamed?):\n  %s\n", strings.Join(capList(names), "\n  "))
	}
	b.WriteString("Wait for unfinished checks and re-run or fix the others, then retry the merge. ")
	b.WriteString(overrideHint(itemID))
	return b.String()
}

func describeMissingChecks(itemID, commit string) string {
	return fmt.Sprintf("nothing was merged.\nCommit: %s\nIt has no checks yet, although this repository has CI. GitHub creates them some seconds after a push: wait for them to pass, then retry the merge.\n"+
		"If none appear within a few minutes, path filters may have skipped every workflow for this change. No check will come then, and the override is the way to merge. %s", commit, overrideHint(itemID))
}

func describeUnreadableChecks(itemID, commit string) string {
	return fmt.Sprintf("the checks of commit %s could not be verified, so nothing was merged. Try again in a minute. %s\nCause", commit, overrideHint(itemID))
}

func overrideHint(itemID string) string {
	return fmt.Sprintf("To merge anyway, for example because a check is known to be broken, add a reason:\n  flow items transition %s --transition <merge-transition> --override-checks \"<reason>\"", itemID)
}

// checksOverride is an authorized request to merge despite the checks.
type checksOverride struct {
	reason string
	caller string // authenticated, when known
	actor  string // named by the client
}

// newChecksOverride returns the override asked for in req, nil if none. The
// caller has already been checked for MergeCapability.
func newChecksOverride(tmpl *domain.WorkflowTemplate, transitionID string, req TransitionRequest) (*checksOverride, error) {
	if req.OverrideChecks == nil {
		return nil, nil
	}
	if !transitionHasAction(tmpl, transitionID, "merge_pr") {
		return nil, fmt.Errorf("%w: checks can only be overridden on a transition that merges a pull request", domain.ErrValidation)
	}
	ov := &checksOverride{reason: strings.TrimSpace(*req.OverrideChecks), actor: req.ActorAgentID, caller: req.ActorAgentID}
	if ov.reason == "" {
		return nil, fmt.Errorf("%w: overriding the checks requires its own reason", domain.ErrValidation)
	}
	if len(req.CallerIDs) > 0 {
		ov.caller = req.CallerIDs[0]
	}
	return ov, nil
}

// auditChecksOverride records a merge despite the checks. Without any check on
// the commit, "checks" is empty and "checks_missing" is true.
func (s *Service) auditChecksOverride(ctx context.Context, inst *domain.WorkflowInstance, item *domain.WorkItem, ov *checksOverride, repo string, num int64, commit string, r checkReport, missing bool, checksErr error) {
	payload := map[string]any{
		"work_item_id":   item.ID,
		"repo":           repo,
		"pr_number":      num,
		"commit":         commit,
		"reason":         ov.reason,
		"actor_agent_id": ov.actor,
		"checks":         append([]domain.CommitCheck{}, r.blocking...),
	}
	if missing {
		payload["checks_missing"] = true
	}
	if checksErr != nil {
		payload["checks_error"] = truncate(checksErr.Error(), 1000)
	}
	s.recordAudit(ctx, inst, domain.AuditEvent{
		Type: domain.AuditEventForgeChecksOverridden, AgentID: ov.caller, WorkflowID: item.InstanceID, Payload: mustMarshalJSON(payload),
	})
}

// checksErrorIsFinal reports whether reading the checks again soon is pointless.
func checksErrorIsFinal(err error) bool {
	if strings.Contains(strings.ToLower(err.Error()), "rate limit") {
		return false // GitHub reports these as 403
	}
	return errors.Is(err, domain.ErrPermissionDenied) || errors.Is(err, domain.ErrNotFound) ||
		errors.Is(err, domain.ErrValidation) || errors.Is(err, domain.ErrInvalidState)
}
