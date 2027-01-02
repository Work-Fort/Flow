// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"errors"
	"fmt"
	"slices"
	"unicode/utf8"
)

// Limits of the expressions in a workflow that comes from somewhere else. What an
// expression may cost when it runs is limited for all of them, by the engine.
const (
	MaxPortableExpression      = 1000
	maxPortableExpressionNodes = 1000
	maxPortableExpressionDepth = 64
)

// localNames only have a meaning in one fort.
var (
	localVariables = []string{"actor", "instance"}
	localFields    = []string{"milestone_id", "milestone_key"}
)

// CheckPortableGuard checks a transition guard of a portable workflow.
func (e Evaluators) CheckPortableGuard(expression string) error {
	return e.checkPortable(guardEnv, expression)
}

// CheckPortableRuleFilter checks the filter of a rule in a portable workflow.
func (e Evaluators) CheckPortableRuleFilter(r *InstanceRule) error {
	return e.checkPortable(ruleFilterEnv(r), r.When)
}

func (e Evaluators) checkPortable(env ExpressionEnv, expression string) error {
	if expression == "" {
		return nil
	}
	if utf8.RuneCountInString(expression) > MaxPortableExpression {
		return fmt.Errorf("the expression is longer than %d characters", MaxPortableExpression)
	}
	if e.Expressions == nil {
		return errNoExpressionEngine
	}
	info, err := e.Expressions.InspectExpression(env, expression)
	if err != nil {
		return err
	}
	if info.Type != ExpressionBool && info.Type != ExpressionDyn {
		return fmt.Errorf("the expression must be true or false, not %s", info.Type)
	}
	if info.Nodes > maxPortableExpressionNodes || info.Depth > maxPortableExpressionDepth {
		return fmt.Errorf("the expression is too complex: at most %d parts, nested %d deep", maxPortableExpressionNodes, maxPortableExpressionDepth)
	}
	for _, path := range info.Reads {
		switch {
		case slices.Contains(localVariables, path[0]) || path[0] == "event" && len(path) > 1 && slices.Contains(localVariables, path[1]):
			return fmt.Errorf("the expression reads %s, which only has a meaning in one fort", path[0])
		case len(path) == 1 && env.Variables[path[0]] == ExpressionMap:
			return fmt.Errorf("the expression uses all of %s; name the field it needs", path[0])
		}
	}
	for _, name := range info.Names {
		if slices.Contains(localFields, name) {
			return fmt.Errorf("the expression reads %s, which only has a meaning in one fort", name)
		}
	}
	if info.ComputedKey {
		return errors.New("the expression looks up a field by a computed name; write the name itself")
	}
	return nil
}
