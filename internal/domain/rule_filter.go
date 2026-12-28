// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"fmt"
	"path"
	"slices"
)

// RuleEventFields are the event fields rule filters and templates can use
// by bare name (as well as event.<name>). Fields an event doesn't have are
// empty strings.
var RuleEventFields = []string{
	"trigger", "type", "action", "result", "tag", "repo", "upstream_repo", "commit_sha",
	"branch", "target_branch", "head_repo", "number", "url", "title", "actor", "author_association",
	"run_id", "backfill", "step", "from_step", "to_step", "transition", "comment", "slot",
	// instance.idle: the active work in progress, the floor and the ready
	// items (ready_text lists them, one per line, for posts).
	"floor", "ready_count", "ready_text",
	// item.unblocked: the item whose completion unblocked the source.
	"blocker", "blocker_title",
	// item.stale: why (step, worker_exited), since when and how long.
	"reason", "idle_since", "idle_for", "idle_seconds", "ci",
	// hive.model_issue: the account and model, since when, how many agents
	// and teams use it, and who they are (affected, bounded, one text);
	// reason and url are shared with other triggers.
	"account", "model", "since", "agent_count", "team_count", "affected",
	// allot.pool_reset: when the account's quota reset (with account).
	"reset_at",
	// upstream.release.ready: the release's new database migrations and the
	// source item's deploy_changes, or "none". Only templates see it: it is
	// worked out after the filter passed, and empty in filters.
	"deploy_changes",
}

// Rule scope variables that are not maps: wip (instance.idle and
// item.created: the number of active items) and ready (instance.idle: the top
// ready items, each a map like item). They are 0 and [] for other triggers.
const (
	RuleVarWIP   = "wip"
	RuleVarReady = "ready"
)

// ruleScopeVars are the maps rule filters and templates see: the event,
// the source item ("item" in filters), the instance and the rule's vars.
var ruleScopeVars = []string{"event", "item", "source", "created", "instance", "vars", "rule", "error"}

func reservedRuleVar(name string) bool {
	return slices.Contains(ruleScopeVars, name) || slices.Contains(RuleEventFields, name) || name == RuleVarWIP || name == RuleVarReady
}

// glob is s.glob(pattern): shell-style matching as path.Match does it ("v*"
// matches "v1.2.3"). A bad pattern matches nothing.
func glob(s, pattern string) bool {
	ok, err := path.Match(pattern, s)
	return err == nil && ok
}

func ruleFilterEnv(r *InstanceRule) ExpressionEnv {
	vars := map[string]ExpressionType{}
	for name := range r.Vars {
		if !reservedRuleVar(name) {
			vars[name] = ExpressionString
		}
	}
	for _, name := range ruleScopeVars {
		vars[name] = ExpressionMap
	}
	for _, name := range RuleEventFields {
		vars[name] = ExpressionDyn
	}
	vars[RuleVarWIP], vars[RuleVarReady] = ExpressionInt, ExpressionList
	return ExpressionEnv{Variables: vars, StringTests: map[string]func(s, arg string) bool{"glob": glob}}
}

// ValidateRuleFilter compiles the rule's When; it must be a boolean.
func (e Evaluators) ValidateRuleFilter(r *InstanceRule) error {
	if r.When == "" {
		return nil
	}
	t, err := e.checkExpression(ruleFilterEnv(r), r.When)
	if err != nil {
		return fmt.Errorf("%w: when: %v", ErrValidation, err)
	}
	if t != ExpressionBool && t != ExpressionDyn {
		return fmt.Errorf("%w: when must be a boolean expression, is %s", ErrValidation, t)
	}
	return nil
}

// EvaluateRuleFilter evaluates the rule's When over scope: the event fields
// by name, the maps event, item, source, created, instance and vars, and
// wip and ready. An empty When passes.
func (e Evaluators) EvaluateRuleFilter(r *InstanceRule, scope map[string]any) (bool, error) {
	if r.When == "" {
		return true, nil
	}
	filter, err := e.compileExpression(ruleFilterEnv(r), r.When)
	if err != nil {
		return false, fmt.Errorf("%w: when: %v", ErrValidation, err)
	}
	vars := map[string]any{}
	for _, name := range ruleScopeVars {
		vars[name] = map[string]any{}
	}
	for _, name := range RuleEventFields {
		vars[name] = ""
	}
	vars[RuleVarWIP], vars[RuleVarReady] = int64(0), []any{}
	for k, v := range scope {
		vars[k] = v
	}
	out, err := filter.Evaluate(vars)
	if err != nil {
		return false, fmt.Errorf("when: %v", err)
	}
	b, ok := out.(bool)
	if !ok {
		return false, fmt.Errorf("when is not a boolean")
	}
	return b, nil
}
