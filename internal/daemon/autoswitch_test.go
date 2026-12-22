// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/autoswitch"
)

func TestPoolResets(t *testing.T) {
	now := time.Date(2026, 12, 24, 4, 0, 0, 0, time.UTC)
	past, future := now, now.Add(time.Minute)
	got := poolResets([]autoswitch.Pool{
		{Account: "no-window"}, {Account: "later", ResetsAt: &future}, {Provider: "claude", Account: "work", ResetsAt: &past},
	}, now)
	if len(got) != 1 || got[0].Account != "work" || got[0].Provider != "claude" || !got[0].ResetAt.Equal(past) {
		t.Fatalf("resets = %+v", got)
	}
}
