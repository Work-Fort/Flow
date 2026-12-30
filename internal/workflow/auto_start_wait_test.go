// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"sync"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Checks may start while something waits for them, as when Flow stops just
// after it started. With a sync.WaitGroup this fails under -race.
func TestAutoStart_StartDuringWait(t *testing.T) {
	for _, cfg := range []string{`{"auto_start":true}`, unblockedCfg} {
		f := newAutoStartFixture(t, cfg)
		ctx := context.Background()
		var starters sync.WaitGroup
		for _, start := range []func(){
			func() { f.svc.RunAutoStart(ctx) },
			func() { f.svc.StartAutoStart(ctx) },
			func() { f.svc.CheckAutoStart(ctx, "ins_wk") },
		} {
			starters.Go(func() {
				for range 10 {
					start()
				}
			})
		}
		started := make(chan struct{})
		go func() { starters.Wait(); close(started) }()
		for waiting := true; waiting; {
			f.svc.WaitAutoStart()
			select {
			case <-started:
				waiting = false
			default:
			}
		}
		f.svc.WaitAutoStart()
	}
}

// endingStore ends a context once the instances are listed.
type endingStore struct {
	domain.Store
	end  func()
	gets int
}

func (s *endingStore) ListInstances(ctx context.Context, teamID string) ([]*domain.WorkflowInstance, error) {
	defer s.end()
	return s.Store.ListInstances(ctx, teamID)
}

func (s *endingStore) GetInstance(ctx context.Context, id string) (*domain.WorkflowInstance, error) {
	s.gets++
	return s.Store.GetInstance(ctx, id)
}

func TestAutoStart_StopsWithContext(t *testing.T) {
	f := newAutoStartFixture(t, `{"auto_start":true}`)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store := &endingStore{Store: f.svc.store, end: cancel}
	f.svc.store = store
	f.svc.StartAutoStart(ctx)
	f.svc.WaitAutoStart()
	if store.gets != 0 {
		t.Errorf("instances looked at after the context ended = %d, want 0", store.gets)
	}
}
