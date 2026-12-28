// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"encoding/json"
	"fmt"
)

type GuardContext struct {
	Item     GuardItem     `json:"item"`
	Actor    GuardActor    `json:"actor"`
	Approval GuardApproval `json:"approval"`
}

type GuardItem struct {
	Title    string         `json:"title"`
	Priority string         `json:"priority"`
	Fields   map[string]any `json:"fields"`
	Step     string         `json:"step"`
	// Planning: empty milestone fields and position 0 when unassigned.
	MilestoneID       string `json:"milestone_id"`
	MilestoneKey      string `json:"milestone_key"`
	MilestoneStatus   string `json:"milestone_status"`
	MilestonePosition int    `json:"milestone_position"`
	Bucket            string `json:"bucket"`
	Rank              int64  `json:"rank"`
}

type GuardActor struct {
	RoleID  string `json:"role_id"`
	AgentID string `json:"agent_id"`
	// Groups are the caller's identity groups (OIDC groups claim, or the
	// groups an mTLS/key identity carries); guards see them as
	// actor.groups, an empty list when unknown.
	Groups []string `json:"groups"`
}

type GuardApproval struct {
	Count      int `json:"count"`
	Rejections int `json:"rejections"`
}

// guardEnv has the maps guards see: the fields of GuardContext.
var guardEnv = ExpressionEnv{Variables: map[string]ExpressionType{
	"item": ExpressionMap, "actor": ExpressionMap, "approval": ExpressionMap,
}}

// EvaluateGuard returns nil if expression is empty or evaluates true.
// Returns ErrGuardDenied for false, ErrInvalidGuard for compile/eval errors.
func (e Evaluators) EvaluateGuard(expression string, ctx GuardContext) error {
	if expression == "" {
		return nil
	}
	guard, err := e.compileExpression(guardEnv, expression)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidGuard, err)
	}
	if ctx.Actor.Groups == nil {
		ctx.Actor.Groups = []string{}
	}
	data, _ := json.Marshal(ctx)
	var vars map[string]any
	json.Unmarshal(data, &vars) //nolint:errcheck
	out, err := guard.Evaluate(vars)
	if err != nil {
		return fmt.Errorf("%w: eval: %v", ErrInvalidGuard, err)
	}
	if result, ok := out.(bool); !ok || !result {
		return ErrGuardDenied
	}
	return nil
}

// ValidateGuard compiles the expression and returns ErrInvalidGuard if it fails.
func (e Evaluators) ValidateGuard(expression string) error {
	if expression == "" {
		return nil
	}
	if _, err := e.checkExpression(guardEnv, expression); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidGuard, err)
	}
	return nil
}
