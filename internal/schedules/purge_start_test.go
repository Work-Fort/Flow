// SPDX-License-Identifier: Apache-2.0
package schedules_test

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/schedules"
)

type purgeStore struct {
	schedules.Store
	purges atomic.Int32
}

func (*purgeStore) ListDueSchedules(context.Context, time.Time, int) ([]*domain.Schedule, error) {
	return nil, nil
}

func (s *purgeStore) PurgeAgentWakes(context.Context, time.Time, time.Time) (int64, error) {
	s.purges.Add(1)
	return 0, nil
}

func (*purgeStore) PurgeResourceShares(context.Context, time.Time) (int64, error) { return 0, nil }

// The first purge comes after PurgeInterval, not while the daemon starts.
func TestRunPurgesAfterInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		store := &purgeStore{}
		go schedules.New(schedules.Config{Store: store, TickInterval: time.Second, PurgeInterval: time.Minute}).Run(ctx)
		time.Sleep(59500 * time.Millisecond)
		synctest.Wait()
		if n := store.purges.Load(); n != 0 {
			t.Errorf("%d purges in the first minute", n)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if n := store.purges.Load(); n != 1 {
			t.Errorf("%d purges after a minute, want 1", n)
		}
	})
}
