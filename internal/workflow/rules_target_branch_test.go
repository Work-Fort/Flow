// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
)

// Rules see the branch a pull request was merged into. Without one (older
// Combine) it is empty, and rules that don't use it run as before.
func TestUpstreamRuleEvent_TargetBranch(t *testing.T) {
	const (
		old    = `commit_sha != ''`
		toMain = `commit_sha != '' && target_branch == 'main' && event.target_branch == 'main'`
	)
	for _, c := range []struct {
		target, when string
		want         bool
	}{
		{"main", toMain, true},
		{"release/1", toMain, false},
		{"", toMain, false},
		{"main", old, true},
		{"", old, true},
	} {
		inst := &domain.WorkflowInstance{ID: "ins_1"}
		ev := upstreamRuleEvent(inst, &domain.UpstreamEvent{ID: "e1", Type: "pull_request", Action: "merged",
			CommitSHA: "abc", Branch: "main", TargetBranch: c.target}, nil)
		r := &domain.InstanceRule{Key: "r", On: "upstream.pull_request.merged", When: c.when}
		if err := evaluators.New().ValidateRuleFilter(r); err != nil {
			t.Fatal(err)
		}
		got, err := evaluators.New().EvaluateRuleFilter(r, (&Service{}).ruleScope(context.Background(), inst, r, ev))
		if err != nil || got != c.want {
			t.Errorf("target %q, when %q = %v, %v; want %v", c.target, c.when, got, err, c.want)
		}
	}
}
