// SPDX-License-Identifier: Apache-2.0
package pushwake_test

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/notifications"
	"github.com/Work-Fort/Flow/internal/pushwake"
)

type sweepStore struct {
	pushwake.Store
	sweeps atomic.Int32
}

func (*sweepStore) ListPushTargets(context.Context, time.Time) ([]domain.PushRegistration, error) {
	return nil, nil
}

func (s *sweepStore) PruneExpiredPushRegistrations(context.Context, time.Time) error {
	s.sweeps.Add(1)
	return nil
}

// Expired registrations are first removed after the daemon has started, then
// once per Sweep.
func TestFirstSweepWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		store := &sweepStore{}
		go pushwake.New(pushwake.Config{Store: store, Hub: notifications.NewHub()}).Run(ctx)
		for _, step := range []struct {
			wait time.Duration
			want int32
		}{{80 * time.Second, 0}, {15 * time.Second, 1}, {50 * time.Minute, 1}, {11 * time.Minute, 2}} {
			time.Sleep(step.wait)
			synctest.Wait()
			if got := store.sweeps.Load(); got != step.want {
				t.Errorf("%d sweeps, want %d", got, step.want)
			}
		}
	})
}
