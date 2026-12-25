// SPDX-License-Identifier: Apache-2.0
package policy

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/log"

	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"

	"github.com/Work-Fort/Flow/internal/domain"
)

// ErrNoDraft is returned for a draft that has neither form.
var ErrNoDraft = errors.New("draft.policy or draft.hujson is required")

// propose proposes next: its own document if it has one, or else an edit of the
// stored document that leaves its tests alone.
func propose(next *Policy) *proposal {
	next = next.Clone()
	return &proposal{policy: next, whole: len(next.source) > 0, modeled: []string{"groups", "flow"}}
}

func proposeDraft(before *Policy, draft *policyv1.PolicyDraft) (*proposal, error) {
	switch d := draft.GetSource().(type) {
	case *policyv1.PolicyDraft_Policy:
		return proposeShared(before, d.Policy), nil
	case *policyv1.PolicyDraft_Hujson:
		return proposeSource(d.Hujson), nil
	}
	return nil, ErrNoDraft
}

// review checks pr and brings its policy into the form to store. The tests in
// the document only run if runTests is set.
func (m *Manager) review(ctx context.Context, before *Policy, pr *proposal, runTests bool) (*policyv1.ValidationReport, error) {
	report := &policyv1.ValidationReport{}
	if pr.policy == nil || hasErrors(pr.issues) {
		report.Issues = pr.issues
		return report, nil
	}
	pr.policy.normalize()
	if err := pr.policy.ValidateForWrite(); err != nil {
		issue := issueOf(err)
		var i int
		if n, _ := fmt.Sscanf(issue.GetPath(), "rules[%d]", &i); n == 1 && i < len(pr.ruleAt) {
			issue.Path = fmt.Sprintf("rules[%d]", pr.ruleAt[i])
		}
		report.Issues = append(pr.issues, issue)
		return report, nil
	}
	next, err := m.ResolveInstances(ctx, pr.policy)
	if err != nil {
		return nil, err
	}
	pr.policy = next

	var source []byte
	if pr.whole {
		source, err = pinSource(next.source, next, func(ref string) (string, error) { return m.instanceID(ctx, ref) })
	} else {
		var dropped uint32
		source, dropped, err = updateSource(before.source, next, pr.modeled)
		if pr.structured {
			report.CommentsDropped = dropped
		}
	}
	if err != nil {
		return nil, err
	}
	next.setSource(source)
	pr.ready = true

	if err := m.addWarnings(ctx, pr); err != nil {
		return nil, err
	}
	report.Issues = pr.issues
	if runTests {
		if report.Tests, err = m.runTests(ctx, next); err != nil {
			return nil, err
		}
	}
	report.Valid = !slices.ContainsFunc(report.Tests, func(t *policyv1.AssertionResult) bool { return !t.GetPassed() })
	return report, nil
}

// addWarnings adds what a person should look at but may save.
func (m *Manager) addWarnings(ctx context.Context, pr *proposal) error {
	unknown, err := m.unknownTargets(ctx, pr.policy)
	if err != nil {
		return err
	}
	for _, w := range unknown {
		pr.issues.warnf("grants_nothing", "", "%s", w)
	}
	for _, w := range pr.policy.WildcardWarnings() {
		pr.issues.warnf("grants_everyone", "", "%s", w)
	}
	for i, r := range pr.policy.Flow {
		if i < len(pr.ruleAt) {
			i = pr.ruleAt[i]
		}
		if w := privilegedTeamGrant(r); w != "" {
			path := fmt.Sprintf("rules[%d].grants", i)
			pr.issues.warnf("privileged_team_grant", path, "%s: the rule %s", path, w)
		}
		for j, entry := range r.Principals {
			path := fmt.Sprintf("rules[%d].principals[%d]", i, j)
			if kind, name := classify(entry); kind == entryGroup {
				if _, ok := pr.policy.Groups[name]; !ok {
					pr.issues.warnf("unknown_group", path, "%s: the policy has no group %q, so only people whose sign-in gives them that group match", path, name)
				}
			} else if strings.HasPrefix(entry, "team:") {
				pr.issues.warnf("unknown_team", path, "%s: Flow does not know the members of teams yet, so %q matches nobody", path, entry)
			}
		}
	}
	return nil
}

// saved turns a report that is not valid into an error, for the policy API
// without reports.
func saved(rev *domain.PolicyRevision, report *policyv1.ValidationReport, err error) (*domain.PolicyRevision, error) {
	if err != nil || rev != nil {
		return rev, err
	}
	for _, i := range report.GetIssues() {
		if i.GetSeverity() == severityError {
			return nil, fmt.Errorf("%w: %s", domain.ErrValidation, i.GetMessage())
		}
	}
	return nil, fmt.Errorf("%w: the policy is not valid", domain.ErrValidation)
}

// SaveDraft saves draft as a new revision. Requires policy:operate, and callers
// without policy:super_admin are limited by checkDelegated. The revision is nil
// if the report is not valid.
func (m *Manager) SaveDraft(ctx context.Context, c Change, draft *policyv1.PolicyDraft) (*domain.PolicyRevision, *policyv1.ValidationReport, error) {
	return m.apply(ctx, c, writeShared, func(before *Policy) (*proposal, error) { return proposeDraft(before, draft) })
}

// CheckDraft returns the report that SaveDraft would, and saves nothing. For a
// delegated admin it includes what they may not change.
func (m *Manager) CheckDraft(ctx context.Context, caller Caller, draft *policyv1.PolicyDraft) (*policyv1.ValidationReport, error) {
	snap := m.Snapshot()
	current := snap.Policy
	before := current
	if before == nil {
		before = &Policy{}
	}
	before, err := m.ResolveInstances(ctx, before)
	if err != nil {
		return nil, err
	}
	pr, err := proposeDraft(before, draft)
	if err != nil {
		return nil, err
	}
	report, err := m.review(ctx, before, pr, true)
	if err != nil {
		return nil, err
	}
	if pr.ready && current != nil && !m.can(current, caller, CapPolicySuperAdmin) && m.can(current, caller, CapPolicyOperate) {
		if err := m.checkDelegated(snap.Source, before, pr.policy, caller); err != nil {
			report.Valid = false
			report.Issues = append(report.Issues, &policyv1.ValidationIssue{Severity: severityError, Code: "policy_admin_required", Message: err.Error()})
		}
	}
	return report, nil
}

// RestoreRevision is Rollback with a report, and runs the tests in the document.
// Requires policy:super_admin, whatever the old revision would change. The
// revision is nil if the old content is not valid any more.
func (m *Manager) RestoreRevision(ctx context.Context, c Change, revision int64) (*domain.PolicyRevision, *policyv1.ValidationReport, error) {
	c.Source = RevisionRollback
	return m.apply(ctx, c, writeSharedWhole, func(*Policy) (*proposal, error) {
		rev, err := m.store.GetPolicyRevision(ctx, revision)
		if err != nil {
			return nil, err
		}
		p, err := FromRevision(rev)
		if err != nil {
			log.Warn("policy revision to restore is not valid", "revision", revision, "err", err)
			return &proposal{issues: issueList{issueOf(err)}}, nil
		}
		pr := propose(p)
		pr.issues, pr.rolledBackFrom = slices.Clone(p.testIssues), &rev.Revision
		return pr, nil
	})
}

// StoredSource returns the document of rev, or its groups and rules as one if it
// was saved without.
func StoredSource(rev *domain.PolicyRevision) (string, error) {
	if rev.Document != "" {
		return rev.Document, nil
	}
	p := &Policy{}
	if err := decodeStrict(rev.GroupsJSON, &p.Groups); err != nil {
		return "", fmt.Errorf("decode groups of policy revision %d: %w", rev.Revision, err)
	}
	if err := decodeStrict(rev.RulesJSON, &p.Flow); err != nil {
		return "", fmt.Errorf("decode rules of policy revision %d: %w", rev.Revision, err)
	}
	return p.Source()
}
