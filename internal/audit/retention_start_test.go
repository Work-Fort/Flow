// SPDX-License-Identifier: Apache-2.0
package audit_test

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Work-Fort/Flow/internal/audit"
	"github.com/Work-Fort/Flow/internal/domain"
)

type countingProjects struct {
	domain.ProjectStore
	passes atomic.Int32
}

func (p *countingProjects) ListProjects(context.Context) ([]*domain.Project, error) {
	p.passes.Add(1)
	return nil, nil
}

// The first pass waits until the daemon has started, but not a whole interval.
func TestRetentionPruner_FirstPass(t *testing.T) {
	for _, tc := range []struct{ interval, first time.Duration }{
		{time.Hour, 2 * time.Minute},
		{time.Second, time.Second},
	} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			p := &countingProjects{}
			go audit.NewRetentionPruner(audit.RetentionConfig{
				Projects: p, Audit: struct{ domain.AuditEventStore }{}, Interval: tc.interval,
			}).Run(ctx)
			for _, step := range []struct {
				wait time.Duration
				want int32
			}{{tc.first - time.Millisecond, 0}, {time.Millisecond, 1}, {tc.interval, 2}} {
				time.Sleep(step.wait)
				synctest.Wait()
				if got := p.passes.Load(); got != step.want {
					t.Errorf("interval %s: %d passes, want %d", tc.interval, got, step.want)
				}
			}
		})
	}
}
