// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// outOfQuota lets wi_a's worker use up the quota of its account, while every
// further start fails with err.
func outOfQuota(t *testing.T, f *routingFixture, err error) {
	t.Helper()
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	f.l.teardowns = nil
	f.ll.fail["wi_a"] = err
	f.die("wi_a", domain.WorkerExitLimitReached)
}

func TestKeptWorkspace_WaitsForItsNode(t *testing.T) {
	for name, err := range map[string]error{
		"full": &domain.WorkerCapacityError{Nodes: []string{"http://n1"}, Err: domain.ErrWorkerCapacity},
		"down": fmt.Errorf("find the kept work drive: %w", domain.ErrRuntimeUnavailable),
	} {
		t.Run(name, func(t *testing.T) {
			f := newRoutingFixture(t, `{}`)
			outOfQuota(t, f, err)
			if s := f.info(t, "wi_a").State; s != WorkerStateWaiting {
				t.Fatalf("state = %s", s)
			}
			msgs := f.noticesFor("wi_a") // the failover and the wait
			if len(msgs) != 2 || !strings.Contains(msgs[1], "has its workspace") || !strings.Contains(msgs[1], "discards") {
				t.Errorf("notices = %q", msgs)
			}

			f.restartFlow(false)
			delete(f.ll.fail, "wi_a")
			f.svc.retryQueuedSpawns(spawnWake{all: true})
			if s := f.spec(t, "wi_a"); !s.KeepWorkspace || s.WorkspaceNode != "http://n1" || s.Env[envAllotAccount] != "claude-b" {
				t.Errorf("spec = %+v", s)
			}
			wantIDs(t, "removals", f.l.teardowns, "keep:wi_a@http://n1")
		})
	}
}

func TestKeptWorkspace_Lost(t *testing.T) {
	f := newRoutingFixture(t, `{}`)
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	l := &losingLauncher{limitedLauncher: f.ll}
	f.svc.workers.launcher = l
	f.die("wi_a", domain.WorkerExitLimitReached)

	if !slices.Equal(l.kept, []bool{true, false}) {
		t.Fatalf("asked to keep the workspace: %v, want one try with it and one without", l.kept)
	}
	s := f.spec(t, "wi_a")
	if s.KeepWorkspace || s.Env[envAllotAccount] != "claude-b" || f.info(t, "wi_a").State != domain.WorkerStateRunning {
		t.Errorf("spec = %+v", s)
	}
	msgs := f.noticesFor("wi_a")
	if len(msgs) != 2 || !strings.Contains(msgs[1], "had not pushed is lost") || strings.Contains(msgs[1], "n1") {
		t.Errorf("notices = %q", msgs)
	}
	if n := auditTypes(t, f.store, "ins_wk"); n[domain.AuditEventWorkerSpawnFailed] != 0 {
		t.Errorf("audits = %v", n)
	}
}

// losingLauncher has lost every kept workspace.
type losingLauncher struct {
	*limitedLauncher
	kept []bool
}

func (l *losingLauncher) SpawnWorker(ctx context.Context, spec domain.WorkerSpec) (domain.WorkerHandle, error) {
	l.kept = append(l.kept, spec.KeepWorkspace)
	if spec.KeepWorkspace {
		return domain.WorkerHandle{}, fmt.Errorf("no drive on http://n1: %w", domain.ErrWorkspaceLost)
	}
	return l.limitedLauncher.SpawnWorker(ctx, spec)
}

// The node of a worker that could not be released is taken out of Flow's
// configuration.
func TestKeptWorkspace_NodeRemovedBeforeRelease(t *testing.T) {
	f := newRoutingFixture(t, `{}`)
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	f.l.teardownErrs = slices.Repeat([]error{domain.ErrRuntimeUnavailable}, 10)
	f.die("wi_a", domain.WorkerExitLimitReached)
	if s := f.info(t, "wi_a"); s.State == domain.WorkerStateRunning || len(f.ll.started) != 1 {
		t.Fatalf("started although the old worker may still be there: %+v", s)
	}

	f.restartFlow(false)
	l := &losingLauncher{limitedLauncher: f.ll}
	f.svc.workers.launcher = l
	f.l.teardownErrs = []error{fmt.Errorf("node_url is not a configured nexus endpoint: %w", domain.ErrValidation)}
	f.svc.retryQueuedSpawns(spawnWake{all: true})
	if s := f.spec(t, "wi_a"); s.KeepWorkspace || !slices.Equal(l.kept, []bool{true, false}) || f.teardownOf("wi_a") != nil {
		t.Errorf("spec = %+v, tries %v, teardown %+v", s, l.kept, f.teardownOf("wi_a"))
	}
}

// Whatever ends the need for a kept workspace removes it.
func TestKeptWorkspace_Removed(t *testing.T) {
	ctx := context.Background()
	for name, end := range map[string]func(t *testing.T, f *routingFixture){
		"item moves on": func(t *testing.T, f *routingFixture) { f.move(t, "wi_a", "trn_df_review") },
		"stop": func(t *testing.T, f *routingFixture) {
			if _, err := f.svc.StopItemWorker(ctx, "wi_a", "alice"); err != nil {
				t.Fatal(err)
			}
		},
		"restart": func(t *testing.T, f *routingFixture) {
			if _, err := f.svc.RestartItemWorker(ctx, "wi_a", "alice"); err != nil {
				t.Fatal(err)
			}
		},
		// Flow stopped after the item moved and before it stored the teardown.
		"moved while Flow stopped": func(t *testing.T, f *routingFixture) {
			item, err := f.store.GetWorkItem(ctx, "wi_a")
			if err != nil {
				t.Fatal(err)
			}
			item.CurrentStepID = "stp_df_local_review"
			if err := f.store.UpdateWorkItem(ctx, item); err != nil {
				t.Fatal(err)
			}
			f.svc.retryQueuedSpawns(spawnWake{all: true})
		},
	} {
		for _, restarted := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/Flow restarted %v", name, restarted), func(t *testing.T) {
				f := newRoutingFixture(t, `{}`)
				outOfQuota(t, f, &domain.WorkerCapacityError{Nodes: []string{"http://n1"}, Err: domain.ErrWorkerCapacity})
				if restarted {
					f.restartFlow(false)
				}
				end(t, f)
				wantIDs(t, "removals", f.l.teardowns, "keep:wi_a@http://n1", "wi_a@http://n1")
				if q, err := f.store.GetQueuedSpawn(ctx, "wi_a"); err == nil && q.KeepWorkspace {
					t.Errorf("still queued: %+v", q)
				}
			})
		}
	}
}

// The notices about these waits say to restart the worker, so that must not
// discard what they say is kept.
func TestKeptWorkspace_RestartOutOfAWait(t *testing.T) {
	ctx := context.Background()
	restart := func(t *testing.T, f *routingFixture) {
		t.Helper()
		if _, err := f.svc.RestartItemWorker(ctx, "wi_a", "alice"); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("quota", func(t *testing.T) {
		f := newRoutingFixture(t, `{}`)
		f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
		for range 3 {
			f.die("wi_a", domain.WorkerExitLimitReached)
		}
		if s := f.info(t, "wi_a").State; s != WorkerStateWaitingBudget {
			t.Fatalf("state = %s", s)
		}
		restart(t, f)
		if s := f.spec(t, "wi_a"); !s.KeepWorkspace || s.Env[envAllotAccount] != "claude-a" || f.info(t, "wi_a").State != domain.WorkerStateRunning {
			t.Errorf("spec = %+v", s)
		}
		wantIDs(t, "removals", f.l.teardowns, "keep:wi_a@http://n1", "keep:wi_a@http://n1", "keep:wi_a@http://n1")

		restart(t, f) // of a running worker: a fresh workspace
		if s := f.spec(t, "wi_a"); s.KeepWorkspace {
			t.Errorf("spec = %+v", s)
		}
		wantIDs(t, "removals", f.l.teardowns[3:], "wi_a@http://n1")
	})
	t.Run("sign-in", func(t *testing.T) {
		f, l := newParentShareFixture(t, `{}`, "a")
		f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
		f.die("wi_a", domain.WorkerExitSignInRejected)
		wantSignInWait(t, f, l, "a")
		if msg := f.noticesFor("wi_a")[0]; !strings.Contains(msg, "workspace is kept") {
			t.Errorf("notice = %q", msg)
		}
		restart(t, f)
		if s := f.spec(t, "wi_a"); !s.KeepWorkspace || s.CredentialShare != "auth/a" {
			t.Errorf("spec = %+v", s)
		}
		wantIDs(t, "removals", f.l.teardowns, "keep:wi_a@http://n1")
	})
}

// The runtime may remove a worker that exited before Flow looks.
func TestKeptWorkspace_ReapedWithLimitReached(t *testing.T) {
	f := newRoutingFixture(t, `{}`)
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	f.l.vanish("wi_a")
	code := domain.WorkerExitLimitReached
	f.svc.HandleWorkerEvent(context.Background(), domain.WorkerEvent{Type: domain.WorkerEventReaped, WorkItemID: "wi_a", ExitCode: &code})
	if s := f.spec(t, "wi_a"); !s.KeepWorkspace || s.Env[envAllotAccount] != "claude-b" {
		t.Errorf("spec = %+v", s)
	}
	if d := f.deathPayload(t, domain.AuditEventWorkerReaped); d.ExhaustedCandidate != "claude-a:opus" {
		t.Errorf("worker_reaped = %+v", d)
	}
}

// Closing an item in progress removes its worker, or the start that waits for it,
// with the workspace that was kept.
func TestCloseInProgress_RemovesWorker(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		prepare func(*testing.T, *routingFixture)
		removed []string
	}{
		"running": {func(t *testing.T, f *routingFixture) {
			f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
			f.l.teardowns = nil
		}, []string{"wi_a@http://n1"}},
		"waiting with a kept workspace": {func(t *testing.T, f *routingFixture) {
			outOfQuota(t, f, &domain.WorkerCapacityError{Nodes: []string{"http://n1"}, Err: domain.ErrWorkerCapacity})
		}, []string{"keep:wi_a@http://n1", "wi_a@http://n1"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRoutingFixture(t, `{"worker_identity":"flow-worker"}`)
			tc.prepare(t, f)
			before := len(f.l.teardowns)
			req := leadClose()
			req.WorkItemID, req.TransitionID, req.Reason = "wi_a", "trn_df_progress_close", ""
			if _, err := f.svc.TransitionItem(ctx, req); !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("without a reason: err = %v", err)
			}
			if len(f.l.teardowns) != before {
				t.Fatalf("the refused close removed %v", f.l.teardowns[before:])
			}
			req.Reason = "Superseded"
			w, err := f.svc.TransitionItem(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			f.svc.WaitWorkers()
			if w.CurrentStepID != "stp_df_done" {
				t.Errorf("step = %s", w.CurrentStepID)
			}
			wantIDs(t, "removals", f.l.teardowns, tc.removed...)
			if q, err := f.store.GetQueuedSpawn(ctx, "wi_a"); !errors.Is(err, domain.ErrNotFound) {
				t.Errorf("still queued: %+v, %v", q, err)
			}
			if rec := f.teardownOf("wi_a"); rec != nil {
				t.Errorf("teardown left: %+v", rec)
			}
		})
	}
}
