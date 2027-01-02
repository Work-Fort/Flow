// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// ExpressionType is the type of a variable or of an expression's result, as
// CEL writes it. Engines may return others than these.
type ExpressionType string

const (
	ExpressionBool   ExpressionType = "bool"
	ExpressionInt    ExpressionType = "int"
	ExpressionString ExpressionType = "string"
	// ExpressionDyn is only known when the expression is evaluated.
	ExpressionDyn  ExpressionType = "dyn"
	ExpressionList ExpressionType = "list(dyn)"
	ExpressionMap  ExpressionType = "map(string, dyn)"
)

// ExpressionEnv is what an expression can use besides the language itself.
type ExpressionEnv struct {
	Variables map[string]ExpressionType
	// StringTests are methods of strings that take a string: s.name(arg).
	StringTests map[string]func(s, arg string) bool
}

// ExpressionEngine compiles the CEL expressions of guards and rule filters.
type ExpressionEngine interface {
	// CheckExpression returns the type of the expression's result, or why it
	// doesn't compile.
	CheckExpression(env ExpressionEnv, expression string) (ExpressionType, error)
	// CompileExpression prepares the expression for evaluation, which fails when
	// it costs too much.
	CompileExpression(env ExpressionEnv, expression string) (Expression, error)
	// InspectExpression says what the expression is made of, or why it doesn't
	// compile.
	InspectExpression(env ExpressionEnv, expression string) (ExpressionInfo, error)
}

// ExpressionInfo is what an expression is made of.
type ExpressionInfo struct {
	Type ExpressionType
	// Nodes counts its parts, with macros expanded, and Depth how deep they nest.
	Nodes, Depth int
	// Reads are the variables of the environment that it uses, each followed by the
	// constant names of the fields it takes from it, such as [item fields risk].
	Reads [][]string
	// Names are all field names and string constants in it.
	Names []string
	// ComputedKey: it looks up a map or list with a key that is no constant.
	ComputedKey bool
}

// Expression is a compiled expression.
type Expression interface {
	// Evaluate returns the result for the values of the variables.
	Evaluate(vars map[string]any) (any, error)
}

// CronSchedule is a parsed cron expression.
type CronSchedule interface {
	// Next returns the first time after t that matches, in t's time zone. It
	// is zero when there is none.
	Next(t time.Time) time.Time
}

// CronParser parses cron expressions of 5 fields: minute, hour, day of month,
// month and day of week.
type CronParser interface {
	ParseCron(expr string) (CronSchedule, error)
}

// Evaluators evaluate the expressions that templates, rules and schedules are
// written with. Without its port, an expression is refused.
type Evaluators struct {
	Expressions ExpressionEngine
	Cron        CronParser
}

var (
	errNoExpressionEngine = errors.New("no expression engine is configured")
	errNoCronParser       = errors.New("no cron parser is configured")
)

// Check returns an error when a port is missing.
func (e Evaluators) Check() error {
	if e.Expressions == nil {
		return errNoExpressionEngine
	}
	if e.Cron == nil {
		return errNoCronParser
	}
	return nil
}

func (e Evaluators) checkExpression(env ExpressionEnv, expression string) (ExpressionType, error) {
	if e.Expressions == nil {
		return "", errNoExpressionEngine
	}
	return e.Expressions.CheckExpression(env, expression)
}

func (e Evaluators) compileExpression(env ExpressionEnv, expression string) (Expression, error) {
	if e.Expressions == nil {
		return nil, errNoExpressionEngine
	}
	return e.Expressions.CompileExpression(env, expression)
}

// ParseCron parses a 5-field cron expression, evaluated in UTC. Descriptors
// (@daily) and time zone prefixes are refused.
func (e Evaluators) ParseCron(expr string) (CronSchedule, error) {
	expr = strings.TrimSpace(expr)
	if strings.HasPrefix(expr, "@") || strings.HasPrefix(expr, "TZ=") || strings.HasPrefix(expr, "CRON_TZ=") {
		return nil, fmt.Errorf("%w: cron_expr must be 5 fields (minute hour day-of-month month day-of-week) in UTC", ErrValidation)
	}
	if n := len(strings.Fields(expr)); n != 5 {
		return nil, fmt.Errorf("%w: cron_expr must have 5 fields, has %d", ErrValidation, n)
	}
	if e.Cron == nil {
		return nil, fmt.Errorf("%w: cron_expr: %v", ErrValidation, errNoCronParser)
	}
	sch, err := e.Cron.ParseCron(expr)
	if err != nil {
		return nil, fmt.Errorf("%w: cron_expr: %v", ErrValidation, err)
	}
	return sch, nil
}
