// SPDX-License-Identifier: Apache-2.0
package webhookout_test

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/webhookout"
)

type pruneStore struct {
	domain.WebhookOutboxStore
	prunes atomic.Int32
}

func (*pruneStore) DueWebhooks(context.Context, time.Time, int) ([]*domain.WebhookMessage, error) {
	return nil, nil
}

func (s *pruneStore) PruneWebhooks(context.Context, time.Time) (int64, error) {
	s.prunes.Add(1)
	return 0, nil
}

// The outbox is first pruned after the daemon has started, then once per
// PruneEvery.
func TestFirstPruneWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		store := &pruneStore{}
		s, err := webhookout.New(webhookout.Config{Store: store})
		if err != nil {
			t.Fatal(err)
		}
		go s.Run(ctx)
		for _, step := range []struct {
			wait time.Duration
			want int32
		}{{3*time.Minute - time.Second, 0}, {2 * time.Second, 1}, {time.Hour - 2*time.Second, 1}, {2 * time.Second, 2}} {
			time.Sleep(step.wait)
			synctest.Wait()
			if got := store.prunes.Load(); got != step.want {
				t.Errorf("%d prunes, want %d", got, step.want)
			}
		}
	})
}
