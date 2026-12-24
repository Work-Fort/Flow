// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"fmt"
	"path"
	"slices"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/types"
	"github.com/google/cel-go/common/types/ref"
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

// globFunction adds s.glob(pattern): shell-style matching as path.Match
// does it ("v*" matches "v1.2.3"). A bad pattern matches nothing.
var globFunction = cel.Function("glob",
	cel.MemberOverload("string_glob_string", []*cel.Type{cel.StringType, cel.StringType}, cel.BoolType,
		cel.BinaryBinding(func(lhs, rhs ref.Val) ref.Val {
			s, ok1 := lhs.Value().(string)
			p, ok2 := rhs.Value().(string)
			if !ok1 || !ok2 {
				return types.False
			}
			ok, err := path.Match(p, s)
			return types.Bool(err == nil && ok)
		})))

func ruleCELEnv(r *InstanceRule) (*cel.Env, error) {
	opts := []cel.EnvOption{globFunction}
	for _, name := range ruleScopeVars {
		opts = append(opts, cel.Variable(name, cel.MapType(cel.StringType, cel.DynType)))
	}
	for _, name := range RuleEventFields {
		opts = append(opts, cel.Variable(name, cel.DynType))
	}
	opts = append(opts, cel.Variable(RuleVarWIP, cel.IntType), cel.Variable(RuleVarReady, cel.ListType(cel.DynType)))
	for name := range r.Vars {
		if !reservedRuleVar(name) {
			opts = append(opts, cel.Variable(name, cel.StringType))
		}
	}
	return cel.NewEnv(opts...)
}

// ValidateRuleFilter compiles the rule's When; it must be a boolean.
func ValidateRuleFilter(r *InstanceRule) error {
	if r.When == "" {
		return nil
	}
	env, err := ruleCELEnv(r)
	if err != nil {
		return fmt.Errorf("%w: when: %v", ErrValidation, err)
	}
	ast, issues := env.Compile(r.When)
	if issues != nil && issues.Err() != nil {
		return fmt.Errorf("%w: when: %v", ErrValidation, issues.Err())
	}
	if t := ast.OutputType(); t != cel.BoolType && t != cel.DynType {
		return fmt.Errorf("%w: when must be a boolean expression, is %s", ErrValidation, t)
	}
	return nil
}

// EvaluateRuleFilter evaluates the rule's When over scope: the event fields
// by name, the maps event, item, source, created, instance and vars, and
// wip and ready. An empty When passes.
func EvaluateRuleFilter(r *InstanceRule, scope map[string]any) (bool, error) {
	if r.When == "" {
		return true, nil
	}
	env, err := ruleCELEnv(r)
	if err != nil {
		return false, fmt.Errorf("%w: when: %v", ErrValidation, err)
	}
	ast, issues := env.Compile(r.When)
	if issues != nil && issues.Err() != nil {
		return false, fmt.Errorf("%w: when: %v", ErrValidation, issues.Err())
	}
	prg, err := env.Program(ast)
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
	out, _, err := prg.Eval(vars)
	if err != nil {
		return false, fmt.Errorf("when: %v", err)
	}
	b, ok := out.Value().(bool)
	if !ok {
		return false, fmt.Errorf("when is not a boolean")
	}
	return b, nil
}
