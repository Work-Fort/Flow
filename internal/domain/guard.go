// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"encoding/json"
	"fmt"

	"github.com/google/cel-go/cel"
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

func celEnv() (*cel.Env, error) {
	return cel.NewEnv(
		cel.Variable("item", cel.MapType(cel.StringType, cel.DynType)),
		cel.Variable("actor", cel.MapType(cel.StringType, cel.DynType)),
		cel.Variable("approval", cel.MapType(cel.StringType, cel.DynType)),
	)
}

// EvaluateGuard returns nil if expression is empty or evaluates true.
// Returns ErrGuardDenied for false, ErrInvalidGuard for compile/eval errors.
func EvaluateGuard(expression string, ctx GuardContext) error {
	if expression == "" {
		return nil
	}
	env, err := celEnv()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidGuard, err)
	}
	ast, issues := env.Compile(expression)
	if issues != nil && issues.Err() != nil {
		return fmt.Errorf("%w: %v", ErrInvalidGuard, issues.Err())
	}
	prg, err := env.Program(ast)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidGuard, err)
	}
	if ctx.Actor.Groups == nil {
		ctx.Actor.Groups = []string{}
	}
	data, _ := json.Marshal(ctx)
	var vars map[string]any
	json.Unmarshal(data, &vars) //nolint:errcheck
	out, _, err := prg.Eval(vars)
	if err != nil {
		return fmt.Errorf("%w: eval: %v", ErrInvalidGuard, err)
	}
	if result, ok := out.Value().(bool); !ok || !result {
		return ErrGuardDenied
	}
	return nil
}

// ValidateGuard compiles the expression and returns ErrInvalidGuard if it fails.
func ValidateGuard(expression string) error {
	if expression == "" {
		return nil
	}
	env, err := celEnv()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidGuard, err)
	}
	_, issues := env.Compile(expression)
	if issues != nil && issues.Err() != nil {
		return fmt.Errorf("%w: %v", ErrInvalidGuard, issues.Err())
	}
	return nil
}
