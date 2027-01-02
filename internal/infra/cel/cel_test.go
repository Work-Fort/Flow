// SPDX-License-Identifier: Apache-2.0
package cel_test

import (
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/cel"
)

// Nested loops over what someone put into an item end instead of blocking Flow.
func TestEvaluateStopsAtCostLimit(t *testing.T) {
	env := domain.ExpressionEnv{Variables: map[string]domain.ExpressionType{"item": domain.ExpressionMap}}
	p, err := cel.Engine{}.CompileExpression(env, `item.l.all(a, item.l.all(b, item.l.all(c, a + b + c >= 0.0)))`)
	if err != nil {
		t.Fatal(err)
	}
	list := func(n int) map[string]any {
		l := make([]any, n)
		for i := range l {
			l[i] = float64(i)
		}
		return map[string]any{"item": map[string]any{"l": l}}
	}
	if out, err := p.Evaluate(list(5)); err != nil || out != true {
		t.Errorf("short list = %v, %v", out, err)
	}
	if out, err := p.Evaluate(list(2000)); err == nil || !strings.Contains(err.Error(), "cost") {
		t.Errorf("long list = %v, %v, want the cost limit", out, err)
	}
}
