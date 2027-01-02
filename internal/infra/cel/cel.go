// SPDX-License-Identifier: Apache-2.0

// Package cel implements domain.ExpressionEngine with cel-go.
package cel

import (
	"fmt"
	"slices"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/ast"
	"cel.dev/cel-go/common/operators"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"

	"github.com/Work-Fort/Flow/internal/domain"
)

// costLimit is the most that one evaluation may cost. Guards and filters cost some
// hundreds; the limit stops nested loops over what others put into an item.
const costLimit = 1_000_000

// Engine compiles CEL expressions.
type Engine struct{}

var _ domain.ExpressionEngine = Engine{}

var celTypes = map[domain.ExpressionType]*cel.Type{
	domain.ExpressionBool:   cel.BoolType,
	domain.ExpressionInt:    cel.IntType,
	domain.ExpressionString: cel.StringType,
	domain.ExpressionDyn:    cel.DynType,
	domain.ExpressionList:   cel.ListType(cel.DynType),
	domain.ExpressionMap:    cel.MapType(cel.StringType, cel.DynType),
}

func newEnv(env domain.ExpressionEnv) (*cel.Env, error) {
	opts := make([]cel.EnvOption, 0, len(env.Variables)+len(env.StringTests))
	for name, test := range env.StringTests {
		opts = append(opts, stringTest(name, test))
	}
	for name, typ := range env.Variables {
		t, ok := celTypes[typ]
		if !ok {
			return nil, fmt.Errorf("variable %s has unknown type %q", name, typ)
		}
		opts = append(opts, cel.Variable(name, t))
	}
	return cel.NewEnv(opts...)
}

// stringTest adds s.name(arg). It is false for anything but strings.
func stringTest(name string, test func(s, arg string) bool) cel.EnvOption {
	return cel.Function(name,
		cel.MemberOverload("string_"+name+"_string", []*cel.Type{cel.StringType, cel.StringType}, cel.BoolType,
			cel.BinaryBinding(func(lhs, rhs ref.Val) ref.Val {
				s, ok1 := lhs.Value().(string)
				arg, ok2 := rhs.Value().(string)
				return types.Bool(ok1 && ok2 && test(s, arg))
			})))
}

func compile(env domain.ExpressionEnv, expression string) (*cel.Env, *cel.Ast, error) {
	e, err := newEnv(env)
	if err != nil {
		return nil, nil, err
	}
	ast, issues := e.Compile(expression)
	if err := issues.Err(); err != nil {
		return nil, nil, err
	}
	return e, ast, nil
}

// CheckExpression implements domain.ExpressionEngine.
func (Engine) CheckExpression(env domain.ExpressionEnv, expression string) (domain.ExpressionType, error) {
	_, ast, err := compile(env, expression)
	if err != nil {
		return "", err
	}
	return domain.ExpressionType(ast.OutputType().String()), nil
}

// CompileExpression implements domain.ExpressionEngine.
func (Engine) CompileExpression(env domain.ExpressionEnv, expression string) (domain.Expression, error) {
	e, ast, err := compile(env, expression)
	if err != nil {
		return nil, err
	}
	prg, err := e.Program(ast, cel.CostLimit(costLimit))
	if err != nil {
		return nil, err
	}
	return program{prg}, nil
}

// InspectExpression implements domain.ExpressionEngine.
func (Engine) InspectExpression(env domain.ExpressionEnv, expression string) (domain.ExpressionInfo, error) {
	_, checked, err := compile(env, expression)
	if err != nil {
		return domain.ExpressionInfo{}, err
	}
	info := domain.ExpressionInfo{Type: domain.ExpressionType(checked.OutputType().String())}
	for _, n := range ast.MatchDescendants(ast.NavigateAST(checked.NativeRep()), ast.AllMatcher()) {
		info.Nodes++
		info.Depth = max(info.Depth, n.Depth()+1)
		switch n.Kind() {
		case ast.IdentKind:
			if _, ok := env.Variables[n.AsIdent()]; ok {
				info.Reads = append(info.Reads, readPath(n))
			}
		case ast.SelectKind:
			info.Names = append(info.Names, n.AsSelect().FieldName())
		case ast.LiteralKind:
			if s, ok := n.AsLiteral().Value().(string); ok {
				info.Names = append(info.Names, s)
			}
		case ast.CallKind:
			if c := n.AsCall(); isIndex(c) && c.Args()[1].Kind() != ast.LiteralKind {
				info.ComputedKey = true
			}
		}
	}
	return info, nil
}

func isIndex(c ast.CallExpr) bool {
	return slices.Contains([]string{operators.Index, operators.OptIndex, operators.OptSelect}, c.FunctionName()) && len(c.Args()) == 2
}

// readPath is the variable n with the constant fields that the expression takes
// from it.
func readPath(n ast.NavigableExpr) []string {
	path := []string{n.AsIdent()}
	for {
		p, ok := n.Parent()
		if !ok {
			return path
		}
		switch p.Kind() {
		case ast.SelectKind:
			path = append(path, p.AsSelect().FieldName())
		case ast.CallKind:
			c := p.AsCall()
			if !isIndex(c) || c.Args()[0].ID() != n.ID() || c.Args()[1].Kind() != ast.LiteralKind {
				return path
			}
			path = append(path, fmt.Sprint(c.Args()[1].AsLiteral().Value()))
		default:
			return path
		}
		n = p
	}
}

type program struct{ prg cel.Program }

func (p program) Evaluate(vars map[string]any) (any, error) {
	out, _, err := p.prg.Eval(vars)
	if err != nil {
		return nil, err
	}
	return out.Value(), nil
}
