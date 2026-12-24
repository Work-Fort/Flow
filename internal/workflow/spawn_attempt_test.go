// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"fmt"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// bootedLauncher runs booted once a worker VM runs, before the start returns.
// The first loseAnswers starts then fail as if Nexus had never answered, and a
// running VM is returned as it is, like the real launchers do.
type bootedLauncher struct {
	*inspectingLauncher
	booted      func(attempt string)
	loseAnswers int
}

func (l *bootedLauncher) SpawnWorker(ctx context.Context, spec domain.WorkerSpec) (domain.WorkerHandle, error) {
	if st, err := l.InspectWorker(ctx, spec.WorkItemID, ""); err == nil && st.State == domain.WorkerStateRunning {
		return domain.WorkerHandle{VMName: st.VMName, VMID: st.VMID, Node: st.Node}, nil
	}
	h, err := l.inspectingLauncher.SpawnWorker(ctx, spec)
	if err != nil {
		return h, err
	}
	l.booted(spec.Env[EnvSpawnAttemptID])
	if l.loseAnswers > 0 {
		l.loseAnswers--
		return domain.WorkerHandle{}, fmt.Errorf("start worker vm: no answer: %w", domain.ErrRuntimeUnavailable)
	}
	return h, nil
}

func newBootedFixture(t *testing.T, store domain.Store) (*livenessFixture, *bootedLauncher) {
	t.Helper()
	f, _ := newHoldFixture(t, store, func(*Service) {})
	l := &bootedLauncher{inspectingLauncher: f.l}
	f.svc.workers.launcher = l
	return f, l
}

func authorizeAttempt(svc *Service, attempt string) error {
	return svc.authorizeWorkerJob(context.Background(), runtimeInstanceConfig{WorkerIdentity: []string{"app-dev"}},
		WorkerJobRequest{WorkItemID: "wi_wk", CallerIDs: []string{"app-dev"}, SpawnAttemptID: attempt})
}

// A worker may run a job as soon as it is up, even before Flow has the answer
// to the start of its VM.
func TestSpawnAttempt_CurrentBeforeStartReturns(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f, l := newBootedFixture(t, store)
		boots := 0
		l.booted = func(attempt string) {
			boots++
			if err := authorizeAttempt(f.svc, attempt); err != nil {
				t.Errorf("a worker that just started is refused: %v", err)
			}
		}
		f.transition(t, "trn_df_start")
		if boots != 1 {
			t.Fatalf("boots = %d, want 1", boots)
		}
	})
}

// A worker whose start got no answer keeps its attempt when the retry finds it
// running, and its VM is recorded then.
func TestSpawnAttempt_LostStartAnswerKeepsAttempt(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f, l := newBootedFixture(t, store)
		l.loseAnswers = 1
		var started []string
		l.booted = func(attempt string) { started = append(started, attempt) }
		f.transition(t, "trn_df_start")
		q, err := store.GetQueuedSpawn(context.Background(), "wi_wk")
		if err != nil {
			t.Fatalf("the start is not queued: %v", err)
		}
		if got := f.svc.attemptQueuedSpawn(context.Background(), q); got != spawnStarted {
			t.Fatalf("retry = %v, want started", got)
		}
		if len(started) != 1 {
			t.Fatalf("started = %v, want one worker", started)
		}
		if err := authorizeAttempt(f.svc, started[0]); err != nil {
			t.Errorf("the running worker is refused: %v", err)
		}
		a, err := store.GetHoldAttempt(context.Background(), domain.HoldTargetWorker, "wkr_wi_wk")
		if err != nil || a.SpawnAttemptID != started[0] || a.VMID != "vm-1" {
			t.Errorf("attempt = %+v, %v; want %s on vm-1", a, err, started[0])
		}
	})
}
