// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"golang.org/x/mod/semver"

	"github.com/Work-Fort/Flow/internal/domain"
)

// deployDoneStep is the key of the step where completed deploy items end.
// Declined and superseded ones end at other steps.
const deployDoneStep = "done"

// deployTarget is where a rule queues its deploy items, and what tells the
// items of its service apart from others on the same board.
type deployTarget struct {
	instance      string
	repo, service string
}

// deployTargets returns where the run's rule queues deploy items. A rule that
// queues none, such as one that only asks for coordination, uses the targets
// of the instance's other release rules.
func deployTargets(inst *domain.WorkflowInstance, j *ruleJob) []deployTarget {
	// deploy_changes is being worked out: a field that uses it must not ask
	// for it again.
	scope := maps.Clone(j.scope)
	delete(scope, "deploy_changes")
	if event, ok := scope["event"].(map[string]any); ok {
		event = maps.Clone(event)
		delete(event, "deploy_changes")
		scope["event"] = event
	}
	repo, _ := scope["repo"].(string)
	of := func(r *domain.InstanceRule, scope map[string]any) []deployTarget {
		var out []deployTarget
		for _, a := range r.Do {
			if a.CreateItem == nil {
				continue
			}
			t := deployTarget{instance: a.CreateItem.Instance, repo: repo}
			if v, ok := a.CreateItem.Fields["repo"]; ok {
				t.repo = strings.TrimSpace(domain.RenderRuleTemplate(v, scope))
			}
			t.service = strings.TrimSpace(domain.RenderRuleTemplate(a.CreateItem.Fields["service"], scope))
			if !slices.Contains(out, t) {
				out = append(out, t)
			}
		}
		return out
	}
	if out := of(&j.rule, scope); len(out) > 0 {
		return out
	}
	var out []deployTarget
	for i := range inst.Rules {
		r := &inst.Rules[i]
		if r.Disabled || r.Key == j.rule.Key || !r.MatchesTrigger(domain.TriggerReleaseReady) {
			continue
		}
		// The other rule's templates see its own vars.
		other := maps.Clone(scope)
		vars := make(map[string]any, len(r.Vars))
		for k, v := range r.Vars {
			vars[k] = v
			other[k] = v
		}
		other["vars"] = vars
		out = append(out, of(r, other)...)
	}
	return out
}

// matches reports whether a deploy item is for the target's service and
// repository. An item may lack one of the two fields, but not both.
func (t deployTarget) matches(item *domain.WorkItem) bool {
	matched := false
	for _, f := range []struct{ want, got string }{
		{t.repo, stringField(item.Fields, "repo")},
		{t.service, stringField(item.Fields, "service")},
	} {
		if f.want == "" || f.got == "" {
			continue
		}
		if !strings.EqualFold(f.want, f.got) {
			return false
		}
		matched = true
	}
	return matched
}

// deployedTags returns the tags of the completed deploy items of the release's
// service, the latest completed first.
func (s *Service) deployedTags(ctx context.Context, inst *domain.WorkflowInstance, j *ruleJob) ([]string, error) {
	type deploy struct {
		tag string
		at  time.Time
	}
	var deploys []deploy
	for _, t := range deployTargets(inst, j) {
		target := inst
		if t.instance != "" && t.instance != inst.Key && t.instance != inst.ID {
			var err error
			target, err = s.ruleInstance(ctx, t.instance)
			if errors.Is(err, domain.ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("read deploy instance %s: %w", t.instance, err)
			}
			if !target.AcceptsItemsFromInstance(inst) {
				continue
			}
		}
		tmpl, err := s.store.GetTemplate(ctx, target.TemplateID)
		if err != nil {
			return nil, fmt.Errorf("read the template of deploy instance %s: %w", target.ID, err)
		}
		for _, step := range tmpl.Steps {
			if step.Key != deployDoneStep {
				continue
			}
			items, err := s.store.ListWorkItems(ctx, target.ID, step.ID, "", "")
			if err != nil {
				return nil, fmt.Errorf("list completed deploys of %s: %w", target.ID, err)
			}
			for _, item := range items {
				tag := stringField(item.Fields, "tag")
				if tag == "" || !t.matches(item) {
					continue
				}
				at, err := s.completedAt(ctx, item)
				if err != nil {
					return nil, err
				}
				deploys = append(deploys, deploy{tag, at})
			}
		}
	}
	slices.SortStableFunc(deploys, func(a, b deploy) int { return b.at.Compare(a.at) })
	tags := make([]string, len(deploys))
	for i, d := range deploys {
		tags[i] = d.tag
	}
	return tags, nil
}

// completedAt returns when the item last got to its current step. UpdatedAt
// would not do: editing an old item changes it.
func (s *Service) completedAt(ctx context.Context, item *domain.WorkItem) (time.Time, error) {
	history, err := s.store.GetTransitionHistory(ctx, item.ID)
	if err != nil {
		return time.Time{}, fmt.Errorf("read the history of deploy %s: %w", item.ID, err)
	}
	at := item.CreatedAt
	for _, h := range history {
		if h.ToStepID == item.CurrentStepID && h.Timestamp.After(at) {
			at = h.Timestamp
		}
	}
	return at, nil
}

// baselineRelease returns the release to compare tag with: the first of the
// deployed tags that is a lower version with the same prefix and still exists,
// or else the release before tag ("" if there is none).
func baselineRelease(tags, deployed []string, tag string) (string, error) {
	prefix, version, ok := parseReleaseTag(tag)
	if !ok {
		return "", fmt.Errorf("%w: tag %q has no version", domain.ErrValidation, tag)
	}
	for _, t := range deployed {
		if p, v, ok := parseReleaseTag(t); ok && p == prefix && semver.Compare(v, version) < 0 && slices.Contains(tags, t) {
			return t, nil
		}
	}
	return previousRelease(tags, tag)
}
