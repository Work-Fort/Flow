// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// githubNotice is a message about one GitHub event.
type githubNotice struct {
	key  string // idempotency key without the channel
	text string
	wake bool // ping the configured handles
	// items select channel and mentions; instanceWide also notifies the
	// instance's own channel.
	items        []*domain.WorkItem
	instanceWide bool
	// ciOutcome is the result of the commit's checks that the notice reports.
	ciOutcome string
	// noticed lists channels that already have a notice about the same
	// failure; they are skipped.
	noticed []string
}

// issueBodyTimeout bounds fetching an issue body; the item is created without
// it when GitHub does not answer in time.
const issueBodyTimeout = 15 * time.Second

// failedRunWindow is how far back event records are searched to name the
// workflows behind a failed CI result, and to find earlier notices about it.
const failedRunWindow = 30 * 24 * time.Hour

// trunkTipTimeout bounds finding out whether the trunk moved past a commit.
const trunkTipTimeout = 10 * time.Second

// checksTimeout bounds reading the checks of a commit for a notice.
const checksTimeout = 60 * time.Second

var (
	workItemRef    = regexp.MustCompile(`\bwi_[0-9a-fA-F]{4,}\b`)
	githubRepoName = regexp.MustCompile(`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)
)

// trustedAuthor reports whether a GitHub author association belongs to the
// team. A missing association counts as an outsider.
func trustedAuthor(association string) bool {
	switch strings.ToUpper(strings.TrimSpace(association)) {
	case "OWNER", "MEMBER", "COLLABORATOR":
		return true
	}
	return false
}

// routeGitHubEvent applies the state changes of one event and returns the
// notice to post; nil means the event is only recorded.
func (s *Service) routeGitHubEvent(ctx context.Context, inst *domain.WorkflowInstance, ev *domain.UpstreamEvent) (*githubNotice, error) {
	gh := instanceConfig(inst, "github")
	// Prefer the configured spelling: external links are matched by it.
	repo := eventRepo(inst, ev)
	if repo == "" {
		return nil, nil
	}
	var n *githubNotice
	var err error
	switch ev.Type {
	case "issue":
		if ev.Action == "opened" && ev.Number > 0 {
			n, err = s.onIssueOpened(ctx, inst, repo, ev)
		}
	case "pull_request":
		if ev.Number > 0 {
			n, err = s.onPullRequest(ctx, inst, repo, ev)
		}
	case "review":
		if ev.Result == "changes_requested" && trustedAuthor(ev.AuthorAssociation) && ev.Number > 0 {
			var items []*domain.WorkItem
			items, err = s.linkedItems(ctx, inst.ID, "pull_request", repo, ev.Number)
			n = &githubNotice{wake: true, items: items,
				text: fmt.Sprintf("🔁 Changes requested on PR %s by %s.%s", numberLink(repo, "pull", ev), mdCode(ev.Actor, 60), itemRefs(items))}
		}
	case "ci", "workflow_run":
		n, err = s.onCI(ctx, inst, gh, repo, ev)
	case "release":
		label := "Release"
		if ev.Tag != "" {
			label += " " + mdCode(ev.Tag, 100)
		}
		link := fmt.Sprintf("[%s](%s)", repo, safeURL(ev.URL, "https://github.com/"+repo+"/releases"))
		switch ev.Action {
		case "ready":
			n = &githubNotice{wake: true, text: fmt.Sprintf("🚀 %s of %s is ready: its release workflow finished.", label, link)}
		case "failed":
			text := fmt.Sprintf("❌ %s of %s failed.", label, link)
			if ev.Tag == "" {
				text = untaggedReleaseFailure(ev, link)
			}
			n = &githubNotice{wake: true, text: text}
			var records []githubEventRecord
			if records, err = s.handledGitHubEvents(ctx, inst.ID); err == nil {
				n.noticed = releaseFailureNoticed(records, newGitHubEventRecord("", ev, false))
			}
		}
	}
	if err != nil || n == nil {
		return nil, err
	}
	if n.key == "" {
		n.key = "github:" + ev.ID
	}
	return n, nil
}

// untaggedReleaseFailure names the workflow and commit of a failed release
// that has no tag, as far as the event has them.
func untaggedReleaseFailure(ev *domain.UpstreamEvent, link string) string {
	what, on := "A release workflow", ""
	if cleanText(ev.Title, 100) != "" {
		what = mdCode(ev.Title, 100)
	}
	if sha := cleanSHA(ev.CommitSHA); sha != "" {
		on = " on `" + sha + "`"
	}
	return fmt.Sprintf("❌ %s failed%s in %s, before it created a tag.", what, on, link)
}

// onIssueOpened creates a triage item for issues from the team. For anyone
// else only the link and author are posted, never their text.
func (s *Service) onIssueOpened(ctx context.Context, inst *domain.WorkflowInstance, repo string, ev *domain.UpstreamEvent) (*githubNotice, error) {
	link := numberLink(repo, "issues", ev)
	if !trustedAuthor(ev.AuthorAssociation) {
		return &githubNotice{wake: true, text: fmt.Sprintf("🆕 New issue from outside the team: %s by %s.", link, mdCode(ev.Actor, 60))}, nil
	}
	item, err := s.ensureIssueItem(ctx, inst, repo, ev)
	if err != nil {
		return nil, err
	}
	n := &githubNotice{wake: true, text: fmt.Sprintf("🆕 New issue %s by %s: %s.", link, mdCode(ev.Actor, 60), mdCode(ev.Title, 160))}
	if item.InstanceID == inst.ID {
		n.items = []*domain.WorkItem{item}
	}
	n.text += itemRefs([]*domain.WorkItem{item})
	return n, nil
}

// ensureIssueItem returns the work item linked to an issue, creating it in the
// template's first step if there is none. Creating an item never starts a
// worker. The item ID derives from the issue, so a retry after a crash between
// creating and linking finds the same item.
func (s *Service) ensureIssueItem(ctx context.Context, inst *domain.WorkflowInstance, repo string, ev *domain.UpstreamEvent) (*domain.WorkItem, error) {
	linked, err := s.linkedItems(ctx, "", "issue", repo, ev.Number)
	if err != nil {
		return nil, err
	}
	if len(linked) > 0 {
		return linked[0], nil
	}
	extID := fmt.Sprintf("%s#%d", repo, ev.Number)
	issueURL := safeURL(ev.URL, fmt.Sprintf("https://github.com/%s/issues/%d", repo, ev.Number))
	sum := sha256.Sum256([]byte(inst.ID + "\n" + strings.ToLower(extID)))
	id := "wi_" + hex.EncodeToString(sum[:6])

	item, err := s.store.GetWorkItem(ctx, id)
	if errors.Is(err, domain.ErrNotFound) {
		tmpl, terr := s.store.GetTemplate(ctx, inst.TemplateID)
		if terr != nil {
			return nil, terr
		}
		if len(tmpl.Steps) == 0 {
			return nil, fmt.Errorf("template %s has no steps", tmpl.ID)
		}
		first := slices.MinFunc(tmpl.Steps, func(a, b domain.Step) int { return cmp.Compare(a.Position, b.Position) })
		item = &domain.WorkItem{
			ID: id, InstanceID: inst.ID, CurrentStepID: first.ID, Priority: domain.PriorityNormal,
			Title:       cmp.Or(cleanText(ev.Title, 200), "GitHub issue "+extID),
			Description: "GitHub issue: " + issueURL,
			Fields: mustMarshalJSON(map[string]any{
				"github_repo": repo, "github_issue_number": ev.Number,
				"github_issue_url": issueURL, "github_issue_state": "open",
				"requester": "github:" + cleanText(ev.Actor, 60),
			}),
		}
		if body := s.issueBody(ctx, repo, ev.Number); body != "" {
			item.Description += "\n\n" + body
		}
		if err := ctx.Err(); err != nil {
			return nil, err // do not keep a bodyless item because of a shutdown
		}
		if err = s.store.CreateWorkItem(ctx, item); err == nil {
			defer s.emitItemCreated(ctx, inst, item)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("create work item for issue %s: %w", extID, err)
	}
	if err := s.store.UpsertExternalLink(ctx, &domain.ExternalLink{
		WorkItemID: item.ID, ServiceType: "issue", Adapter: "github", ExternalID: extID, URL: issueURL,
	}); err != nil {
		return nil, err
	}
	return item, nil
}

// issueBody fetches an issue's body from GitHub; empty when unavailable.
func (s *Service) issueBody(ctx context.Context, repo string, number int64) string {
	forge, ok := s.forges.Get("github")
	if !ok {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, issueBodyTimeout)
	defer cancel()
	issue, err := forge.GetIssue(ctx, repo, number)
	if err != nil {
		log.Warn("github issue body unavailable; creating the work item without it", "repo", repo, "issue", number, "err", err)
		return ""
	}
	body := strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, issue.Body)
	return truncate(strings.TrimSpace(body), 64<<10)
}

// onPullRequest reconciles linked items through HandleGitHubPRState, then
// reports merges and closes, and wakes the Lead for PRs from outside the team.
func (s *Service) onPullRequest(ctx context.Context, inst *domain.WorkflowInstance, repo string, ev *domain.UpstreamEvent) (*githubNotice, error) {
	trusted := trustedAuthor(ev.AuthorAssociation)
	items, err := s.linkedItems(ctx, inst.ID, "pull_request", repo, ev.Number)
	if err != nil {
		return nil, err
	}
	// Only the team may bind a PR to a work item by naming it in the title.
	if ref := workItemRef.FindString(ev.Title); len(items) == 0 && trusted && ref != "" {
		item, err := s.store.GetWorkItem(ctx, ref)
		if err != nil && !errors.Is(err, domain.ErrNotFound) {
			return nil, err
		}
		if err == nil && item.InstanceID == inst.ID {
			items = append(items, item)
		}
	}

	pr := &domain.ForgePullRequest{Number: ev.Number, State: "open", URL: safeURL(ev.URL, fmt.Sprintf("https://github.com/%s/pull/%d", repo, ev.Number))}
	known := true
	switch ev.Action {
	case "opened", "updated", "reopened":
		pr.HeadSHA = ev.CommitSHA
	case "closed":
		pr.State, pr.HeadSHA = "closed", ev.CommitSHA
	case "merged":
		// commit_sha is the merge commit here, never the PR head.
		pr.State, pr.Merged, pr.MergeSHA = "closed", true, ev.CommitSHA
	default:
		known = false
	}
	if known {
		for i, item := range items {
			current := int64Field(item.Fields, "github_pr_number")
			if current > ev.Number || (current == ev.Number && !pr.Merged && boolField(item.Fields, "github_pr_merged")) {
				continue // a newer PR replaced this one, or Flow already saw the merge
			}
			updated, _, err := s.HandleGitHubPRState(ctx, item.ID, pr, githubEventsActor)
			if err != nil {
				return nil, fmt.Errorf("reconcile %s: %w", item.ID, err)
			}
			items[i] = updated
		}
	}

	link := numberLink(repo, "pull", ev)
	switch ev.Action {
	case "opened":
		if !trusted && len(items) == 0 {
			return &githubNotice{wake: true, text: fmt.Sprintf("🆕 New PR from outside the team: %s by %s. Adopt: `flow items adopt-pr %s %d`", link, mdCode(ev.Actor, 60), inst.ID, ev.Number)}, nil
		}
	case "merged", "closed":
		icon := map[string]string{"merged": "🔀", "closed": "🚫"}[ev.Action]
		text := fmt.Sprintf("%s PR %s %s", icon, link, ev.Action)
		if trusted && ev.Title != "" {
			text += ": " + mdCode(ev.Title, 160)
		}
		return &githubNotice{text: text + "." + itemRefs(items), items: items}, nil
	}
	return nil, nil
}

// Outcomes of a commit's checks besides checkReport.outcome's "not_passed:...".
const (
	ciPassed     = "passed"
	ciFailed     = "failed" // reported by the event; the checks could not be read
	ciUnreadable = "unreadable"
)

// checksRetryWindow is how long an event is retried while the checks cannot be
// read. After that the notice says that the results could not be read, so
// that an outage does not hold up the feed for good.
const checksRetryWindow = 10 * time.Minute

// onCI reports the result of a commit's checks: failures on the trunk or on
// tracked work, and successes a work item is waiting for. The event only
// triggers the report; the result comes from the commit's single checks, because
// a workflow's result does not say which of its jobs block.
//
// The combined ci event is sent again only when its own result changes, which
// can miss a re-run that fixed the last blocking job. So later workflow runs
// on a commit that had a ci event are evaluated too, and each distinct outcome
// is posted once.
func (s *Service) onCI(ctx context.Context, inst *domain.WorkflowInstance, gh forgeInstanceConfig, repo string, ev *domain.UpstreamEvent) (*githubNotice, error) {
	ciEvent := ev.Type == "ci"
	if ev.CommitSHA == "" || (!ciEvent && ev.Action != "completed") {
		return nil, nil
	}
	evFailed := ciEvent && failedConclusion(ev.Result)
	if ciEvent && !evFailed && ev.Result != "success" && ev.Result != "cancelled" {
		return nil, nil
	}
	trunk := ev.Branch != "" && ev.Branch == gh.DefaultBase
	if gh.DefaultBase == "" {
		trunk = ev.Branch == "main" || ev.Branch == "master"
	}
	// A fork's branch may share the name of ours, but is neither our trunk
	// nor a tracked branch.
	fork := ev.HeadRepo != "" && !strings.EqualFold(ev.HeadRepo, ev.UpstreamRepo)
	trunk = trunk && !fork
	all, err := s.store.ListWorkItems(ctx, inst.ID, "", "", "")
	if err != nil {
		return nil, err
	}
	// waiting items have this commit; tracking ones have its branch, but Flow
	// has not seen the commit on it yet.
	var waiting, withTracking []*domain.WorkItem
	for _, it := range all {
		open := !boolField(it.Fields, "github_pr_merged") && stringField(it.Fields, "github_pr_state") != "closed"
		published := stringField(it.Fields, "published_commit")
		head := firstNonEmpty(stringField(it.Fields, "github_pr_head_sha"), published)
		switch {
		case stringField(it.Fields, "github_pr_merge_sha") == ev.CommitSHA, open && head == ev.CommitSHA:
			waiting = append(waiting, it)
			withTracking = append(withTracking, it)
		case open && head != "" && !trunk && !fork && ev.Branch != "" &&
			firstNonEmpty(stringField(it.Fields, "upstream_branch"), stringField(it.Fields, "combine_branch")) == ev.Branch:
			withTracking = append(withTracking, it)
		}
	}
	if len(withTracking) == 0 && !trunk {
		return nil, nil
	}
	records, err := s.handledGitHubEvents(ctx, inst.ID)
	if err != nil {
		return nil, err
	}
	rec := newGitHubEventRecord("", ev, false)
	last, hadCI := lastCIOutcome(records, rec)
	if !ciEvent && !hadCI {
		return nil, nil // the first ci event is still to come
	}

	report, checksErr := s.commitChecks(ctx, inst, repo, ev)
	if checksErr != nil && !checksErrorIsFinal(checksErr) && time.Since(ev.RecordedAt) < checksRetryWindow {
		return nil, fmt.Errorf("read checks of %s: %w", cleanSHA(ev.CommitSHA), checksErr)
	}

	where := fmt.Sprintf("[%s@%s](%s)", repo, cleanSHA(ev.CommitSHA), safeURL(ev.URL, "https://github.com/"+repo+"/actions"))
	if ev.Branch != "" {
		branch := ev.Branch
		if fork {
			branch = ev.HeadRepo + ":" + branch
		}
		where += " on " + mdCode(branch, 100)
	}
	n := &githubNotice{wake: true, items: waiting}
	failed := false
	switch {
	case checksErr != nil && evFailed:
		failed, n.ciOutcome = true, ciFailed
		n.text = fmt.Sprintf("❌ CI failed for %s.", where)
		if names := failedWorkflows(records, rec); len(names) > 0 {
			n.text += " Failed: " + strings.Join(names, ", ") + "."
		}
		n.text += " The results of the single checks could not be read."
	case checksErr != nil:
		n.ciOutcome = ciUnreadable
		n.text = fmt.Sprintf("⚠️ CI finished for %s, but its results could not be read, so Flow cannot tell whether it passed. Cause: %s.", where, mdCode(checksErr.Error(), 300))
	case report.unfinished():
		return nil, nil // the run that finishes last brings another event
	case len(report.blocking) > 0:
		failed, n.ciOutcome = true, report.outcome()
		n.text = fmt.Sprintf("❌ CI did not pass for %s. Not passed: %s.%s", where, checkList(report.blocking), report.notes())
	default:
		n.ciOutcome = report.outcome()
		n.text = fmt.Sprintf("✅ CI passed for %s.%s", where, report.notes())
	}

	// A push cancels the runs of the commit it replaces; that is no news.
	cancelled := (checksErr == nil && report.onlyCancelled()) || (checksErr != nil && ev.Result == "cancelled")
	if cancelled && replacedByNewerCommit(records, rec) {
		return nil, nil
	}
	// On the trunk only the newest commit's failure needs anyone's attention.
	if failed && trunk && (replacedByNewerCommit(records, rec) || s.trunkMovedPast(ctx, inst, ev)) {
		return nil, nil
	}
	if failed {
		n.instanceWide = trunk
		if !cancelled {
			n.items = withTracking
		}
	}
	if len(n.items) == 0 && !n.instanceWide {
		return nil, nil
	}
	n.text += itemRefs(n.items)
	if failed && !cancelled {
		n.text += s.reworkHint(ctx, inst, waiting)
	}

	if n.ciOutcome == ciFailed {
		// Without an attempt number the event ID tells changed results apart.
		attempt := ev.ID
		if ev.RunAttempt > 0 {
			attempt = fmt.Sprint(ev.RunAttempt)
		}
		// The same commit can run on its PR branch and then on the trunk.
		n.key = fmt.Sprintf("github:ci:%s:%s:%s:%s:%s:%s", repo, ev.HeadRepo, ev.Branch, ev.CommitSHA, attempt, ev.Result)
	} else {
		if n.ciOutcome == last {
			return nil, nil
		}
		// The event ID lets an outcome that comes back be posted again.
		n.key = fmt.Sprintf("github:ci:%s:%s:%s:%s", repo, ev.CommitSHA, ev.ID, n.ciOutcome)
	}
	if failed {
		rec.CIOutcome = n.ciOutcome
		n.noticed = releaseFailureNoticed(records, rec)
		n.text += s.ciExcerpts(ctx, inst, gh, ev.CommitSHA)
	}
	return n, nil
}

// commitChecks evaluates the checks of the commit in ev, read through Combine
// if the instance has a Combine repository, else or if that fails from GitHub.
func (s *Service) commitChecks(ctx context.Context, inst *domain.WorkflowInstance, repo string, ev *domain.UpstreamEvent) (checkReport, error) {
	access := upstreamPRs{combineRepo: strings.TrimSpace(instanceConfig(inst, "combine").Repo)}
	if forge, ok := s.forges.Get("github"); ok {
		access.github = forge
	}
	reader, nonBlocking := s.checkReader(access), instanceConfig(inst, "github").NonBlockingChecks
	ctx, cancel := context.WithTimeout(ctx, checksTimeout)
	defer cancel()
	r, err := readChecksFrom(ctx, reader, repo, ev.CommitSHA, nonBlocking)
	if cc, ok := reader.(combineChecks); ok && err == nil && failedConclusion(ev.Result) && len(r.blocking)+len(r.ignored) == 0 {
		// Combine lists neither commit statuses nor workflows that failed
		// without a failed job. GitHub's adapter does, so let it decide.
		err = fmt.Errorf("%w: Combine lists no failed check, although the run failed", domain.ErrInvalidState)
		if cc.fallback != nil {
			var ghErr error
			if r, ghErr = readChecksFrom(ctx, cc.fallback, repo, ev.CommitSHA, nonBlocking); ghErr != nil {
				err = &checksUnreadableError{combine: err, github: ghErr}
			} else {
				err = nil
			}
		}
	}
	if err == nil && r.total == 0 && ev.Result != "success" {
		// Something ran, so an empty list is not a pass.
		err = fmt.Errorf("%w: no checks are listed for the commit", domain.ErrInvalidState)
	}
	return r, err
}

// lastCIOutcome returns the outcome last reported for the commit and branch of
// ev, and whether a ci event for them was handled before.
func lastCIOutcome(records []githubEventRecord, ev githubEventRecord) (outcome string, hadCI bool) {
	for _, r := range records {
		if !sameCommit(r, ev) || !sameBranch(r, ev) {
			continue
		}
		hadCI = hadCI || r.Type == "ci"
		outcome = cmp.Or(r.CIOutcome, outcome)
	}
	return outcome, hadCI
}

// replacedByNewerCommit reports whether another commit on the branch of ev had
// a workflow run that is newer than every run of ev's commit. Run IDs increase.
func replacedByNewerCommit(records []githubEventRecord, ev githubEventRecord) bool {
	if ev.Branch == "" {
		return false
	}
	own, other := ev.RunID, int64(0)
	for _, r := range records {
		if r.Type != "workflow_run" || !strings.EqualFold(r.UpstreamRepo, ev.UpstreamRepo) || !sameBranch(r, ev) {
			continue
		}
		if r.CommitSHA == ev.CommitSHA {
			own = max(own, r.RunID)
		} else {
			other = max(other, r.RunID)
		}
	}
	return own > 0 && other > own
}

// trunkMovedPast reports whether the branch of ev has newer commits on top of
// ev's commit in Combine. Combine may lag behind GitHub, so a tip that differs is
// not enough: the commit must be in the branch's history. When that cannot be
// read the answer is false, so that no failure is lost.
func (s *Service) trunkMovedPast(ctx context.Context, inst *domain.WorkflowInstance, ev *domain.UpstreamEvent) bool {
	repo := strings.TrimSpace(instanceConfig(inst, "combine").Repo)
	cmp, ok := s.forges.Comparer("combine")
	if !ok || repo == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, trunkTipTimeout)
	defer cancel()
	tip, err := cmp.BranchTip(ctx, repo, ev.Branch)
	if err == nil && strings.EqualFold(tip, ev.CommitSHA) {
		return false
	}
	contains := false
	if err == nil {
		contains, err = cmp.BranchContains(ctx, repo, ev.Branch, ev.CommitSHA)
	}
	if err != nil {
		log.Warn("could not tell whether the trunk moved past a failed commit; reporting the failure", "instance", inst.ID, "repo", repo, "commit", cleanSHA(ev.CommitSHA), "err", err)
		return false
	}
	return contains
}

func failedConclusion(result string) bool {
	switch result {
	case "failure", "timed_out", "startup_failure":
		return true
	}
	return false
}

// handledGitHubEvents returns the recent event records of an instance, oldest
// first.
func (s *Service) handledGitHubEvents(ctx context.Context, instanceID string) ([]githubEventRecord, error) {
	events, err := s.store.ListAuditEventsFiltered(ctx, domain.AuditFilter{
		WorkflowID: instanceID, EventType: string(domain.AuditEventGitHubEventHandled), Since: time.Now().Add(-failedRunWindow),
	})
	if err != nil {
		return nil, err
	}
	out := make([]githubEventRecord, 0, len(events))
	for _, e := range events {
		var r githubEventRecord
		if json.Unmarshal(e.Payload, &r) == nil {
			out = append(out, r)
		}
	}
	return out, nil
}

// failedRuns returns the workflow runs behind a ci event whose latest recorded
// attempt failed.
func failedRuns(records []githubEventRecord, ci githubEventRecord) []githubEventRecord {
	runs := map[int64]githubEventRecord{}
	for _, r := range records {
		if r.Type != "workflow_run" || r.Action != "completed" || !sameCommit(r, ci) ||
			!sameBranch(r, ci) {
			continue
		}
		if prev, ok := runs[r.RunID]; !ok || r.RunAttempt >= prev.RunAttempt {
			runs[r.RunID] = r
		}
	}
	var out []githubEventRecord
	for _, r := range runs {
		if failedConclusion(r.Result) {
			out = append(out, r)
		}
	}
	return out
}

func sameCommit(a, b githubEventRecord) bool {
	return a.CommitSHA != "" && a.CommitSHA == b.CommitSHA && strings.EqualFold(a.UpstreamRepo, b.UpstreamRepo)
}

func sameBranch(a, b githubEventRecord) bool {
	return a.Branch == b.Branch && strings.EqualFold(a.HeadRepo, b.HeadRepo)
}

// failedWorkflows names the workflows that failed behind a ci event.
func failedWorkflows(records []githubEventRecord, ci githubEventRecord) []string {
	var names []string
	for _, r := range failedRuns(records, ci) {
		if r.Title != "" {
			names = append(names, mdCode(r.Title, 80))
		}
	}
	slices.Sort(names)
	names = slices.Compact(names)
	if extra := len(names) - 5; extra > 0 {
		names = append(names[:5], fmt.Sprintf("%d more", extra))
	}
	return names
}

// releaseFailureNoticed returns the channels that already have a notice about
// the failure in ev. A failed release run produces both release/failed and a
// failed ci event for its commit, in either order; the first one posted covers
// the second, unless ci also failed because of another workflow.
func releaseFailureNoticed(records []githubEventRecord, ev githubEventRecord) []string {
	isRelease := func(r githubEventRecord) bool { return r.Type == "release" && r.Action == "failed" }
	isCI := func(r githubEventRecord) bool {
		// A ci notice can also come from a workflow run or a cancelled ci event.
		return (r.Type == "ci" && failedConclusion(r.Result)) ||
			r.CIOutcome == ciFailed || strings.HasPrefix(r.CIOutcome, "not_passed:")
	}
	var noticed []string
	for _, r := range records {
		if !sameCommit(r, ev) || r.EventID == ev.EventID {
			continue
		}
		if isRelease(ev) && isCI(r) && len(r.Deliveries) == 0 {
			continue // repeated an outcome that was already posted
		}
		switch {
		case isRelease(ev) && isRelease(r):
			// The ci notice covered that failure. This is another one, such as
			// a failed re-run, for which no new ci event may follow.
			noticed = nil
		case isRelease(ev) && isCI(r) && onlyReleaseFailed(records, r, ev),
			isCI(ev) && isRelease(r) && onlyReleaseFailed(records, ev, r):
			noticed = nil
			for _, d := range r.Deliveries {
				if d.Error == "" {
					noticed = append(noticed, d.Channel)
				}
			}
		}
	}
	return noticed
}

// onlyReleaseFailed reports whether a failed ci event names no workflow other
// than the one of the failed release. Both the event's title, which lists the
// failed workflows, and the recorded runs are checked.
func onlyReleaseFailed(records []githubEventRecord, ci, release githubEventRecord) bool {
	if ci.HeadRepo != "" && !strings.EqualFold(ci.HeadRepo, ci.UpstreamRepo) {
		return false // a fork's run of the same commit
	}
	if ci.Title != "" && ci.Title != release.Title {
		return false
	}
	return !slices.ContainsFunc(failedRuns(records, ci), func(r githubEventRecord) bool {
		return r.RunID != release.RunID && r.Title != release.Title
	})
}

// linkedItems returns the work items linked to a GitHub issue or PR, in one
// instance or, when instanceID is empty, in any.
func (s *Service) linkedItems(ctx context.Context, instanceID, serviceType, repo string, number int64) ([]*domain.WorkItem, error) {
	links, err := s.store.ListExternalLinksByAdapter(ctx, "github", serviceType)
	if err != nil {
		return nil, err
	}
	extID := fmt.Sprintf("%s#%d", repo, number)
	var out []*domain.WorkItem
	for _, l := range links {
		if !strings.EqualFold(l.ExternalID, extID) {
			continue
		}
		item, err := s.store.GetWorkItem(ctx, l.WorkItemID)
		if errors.Is(err, domain.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if instanceID == "" || item.InstanceID == instanceID {
			out = append(out, item)
		}
	}
	return out, nil
}

// postIssueCloseFailed tells the Lead that a linked GitHub issue stayed open.
func (s *Service) postIssueCloseFailed(ctx context.Context, inst *domain.WorkflowInstance, item *domain.WorkItem, ref issueRef, cause error) {
	if s.chat == nil || !instanceConfig(inst, "github").Events {
		return
	}
	cfg, _ := runtimeConfig(inst)
	channel := s.workerNotifyChannel(ctx, inst, cfg, item)
	if channel == "" {
		return
	}
	text := fmt.Sprintf("⚠️ Flow could not close %s#%d for %s: %s. Close it by hand.", ref.Repo, ref.Number, item.ID, mdCode(cause.Error(), 200))
	if _, err := s.postNotice(context.WithoutCancel(ctx), inst,
		domain.ChatNotice{Channel: channel, Content: text, Mentions: notifyMentions(inst, item)},
		map[string]any{"work_item_id": item.ID}); err != nil {
		log.Warn("issue close notice failed", "work_item", item.ID, "channel", channel, "err", err)
	}
}

// noticeKey scopes an idempotency key to a channel, within Sharkfin's limit.
func noticeKey(key, channel string) string {
	k := key + ":" + channel
	if len(k) > 255 {
		sum := sha256.Sum256([]byte(k))
		k = "github:sha256:" + hex.EncodeToString(sum[:])
	}
	return k
}

func itemRefs(items []*domain.WorkItem) string {
	if len(items) == 0 {
		return ""
	}
	ids := make([]string, len(items))
	for i, it := range items {
		ids[i] = it.ID
	}
	return " Work item: " + strings.Join(ids, ", ") + "."
}

func numberLink(repo, kind string, ev *domain.UpstreamEvent) string {
	return fmt.Sprintf("[%s#%d](%s)", repo, ev.Number, safeURL(ev.URL, fmt.Sprintf("https://github.com/%s/%s/%d", repo, kind, ev.Number)))
}

// safeURL returns raw if it is a plain https URL that cannot break out of a
// Markdown link, otherwise fallback.
func safeURL(raw, fallback string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || len(raw) > 500 ||
		strings.ContainsFunc(raw, func(r rune) bool { return r <= ' ' || r > '~' || strings.ContainsRune("<>()[]`\\\"", r) }) {
		return fallback
	}
	return raw
}

func cleanSHA(sha string) string {
	sha = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.ASCII_Hex_Digit, r) {
			return r
		}
		return -1
	}, sha)
	return sha[:min(len(sha), 7)]
}

// cleanText makes untrusted text a bounded single line without control or
// invisible formatting characters.
func cleanText(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), r == unicode.ReplacementChar:
			return -1
		}
		return r
	}, s)
	return truncate(strings.Join(strings.Fields(s), " "), n)
}

// mdCode renders untrusted text as inline code, so that links, mentions and
// other markup in it stay inert.
func mdCode(s string, n int) string {
	s = strings.ReplaceAll(cleanText(s, n), "`", "'")
	if s == "" {
		return "(unknown)"
	}
	return "`" + s + "`"
}
