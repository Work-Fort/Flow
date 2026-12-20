// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"slices"
	"testing"
)

func TestWorkerExitReason(t *testing.T) {
	code := func(n int) *int { return &n }
	for _, tc := range []struct {
		code   *int
		reaped bool
		want   string
	}{
		{nil, false, WorkerExitReasonUnknown},
		{nil, true, WorkerExitReasonReaped},
		{code(0), false, WorkerExitReasonClean},
		{code(255), true, WorkerExitReason255},
		{code(WorkerExitSignInRejected), false, WorkerExitReasonSignInRejected},
		{code(WorkerExitLimitReached), false, WorkerExitReasonLimitReached},
		{code(137), false, WorkerExitReasonOther},
		{code(-1), false, WorkerExitReasonOther},
	} {
		got := WorkerExitReason(tc.code, tc.reaped)
		if got != tc.want || !slices.Contains(WorkerExitReasons, got) {
			t.Errorf("WorkerExitReason(%v, %v) = %q, want %q", tc.code, tc.reaped, got, tc.want)
		}
	}
}
