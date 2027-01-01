// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/hive"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

type agentDirectory []domain.Principal

func (d agentDirectory) ListPrincipals(context.Context) ([]domain.Principal, error) { return d, nil }

// leaseLauncher runs hook whenever something of a worker is about to be stopped
// or removed.
type leaseLauncher struct {
	*inspectingLauncher
	hook func()
}

func (l *leaseLauncher) StopWorker(ctx context.Context, itemID, node string, grace time.Duration) error {
	l.hook()
	return l.inspectingLauncher.StopWorker(ctx, itemID, node, grace)
}

func (l *leaseLauncher) TeardownWorker(ctx context.Context, itemID, node string) error {
	l.hook()
	return l.inspectingLauncher.TeardownWorker(ctx, itemID, node)
}

// leaseFixture has a worker of the registered agent flow-dev, called ag-dev in
// Hive, on a runtime with node-bound drives.
func leaseFixture(t *testing.T, store domain.Store) *livenessFixture {
	t.Helper()
	f := runsFixture(t, store)
	f.l.place = domain.WorkerPlacement{NodeID: "node-1", SecretsDriveID: "drv-1"}
	f.svc.WithPrincipals(agentDirectory{{Kind: "agent", Principal: "ag-dev", Username: "flow-dev", Enabled: true}})
	return f
}

// lease returns the lease of the last started attempt, or nil.
func (f *livenessFixture) lease(t *testing.T) *domain.WorkerLease {
	t.Helper()
	l, err := f.store.GetWorkerLease(context.Background(), f.l.spawns[len(f.l.spawns)-1].SpawnAttemptID)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestWorkerLease_OfAStart(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := leaseFixture(t, store)
		f.svc.workers.defaults.MaxDurationSec = 3600
		before := time.Now()
		f.transition(t, "trn_df_start")
		l := f.lease(t)
		if !l.ActiveAt(time.Now()) || l.AgentID != "ag-dev" || l.NodeID != "node-1" || l.SecretsDriveID != "drv-1" || l.WorkItemID != "wi_wk" || l.Generation != 1 {
			t.Fatalf("lease = %+v", l)
		}
		if d := l.ExpiresAt.Sub(before); d < 66*time.Minute || d > 68*time.Minute {
			t.Errorf("the lease lasts %s, want the worker's hour and its time to wrap up", d)
		}
	})
}

// The lease of a worker without a limit goes on while the worker runs, and no longer.
func TestWorkerLease_RenewedWhileRunning(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := leaseFixture(t, store)
		now := time.Now()
		f.svc.workers.now = func() time.Time { return now }
		ctx := context.Background()
		f.transition(t, "trn_df_start")
		start := now
		first := f.lease(t)
		if d := first.ExpiresAt.Sub(start).Round(time.Second); d != 24*time.Hour {
			t.Fatalf("the lease lasts %s, want 24h", d)
		}
		now = start.Add(11 * time.Hour)
		f.svc.SweepWorkerLiveness(ctx)
		if l := f.lease(t); !l.ExpiresAt.Equal(first.ExpiresAt) {
			t.Errorf("renewed with 13h left: %+v", l)
		}
		for now.Before(start.Add(72 * time.Hour)) {
			now = now.Add(2 * time.Hour)
			f.svc.SweepWorkerLiveness(ctx)
			if l := f.lease(t); !l.ActiveAt(now) || !l.ActiveAt(now.Add(11*time.Hour)) || l.AttemptID != first.AttemptID || l.Generation != first.Generation {
				t.Fatalf("lease %s after the start = %+v", now.Sub(start), l)
			}
		}
		f.l.kill("wi_wk", 1, "oom")
		f.svc.SweepWorkerLiveness(ctx)
		now = now.Add(time.Hour)
		f.svc.SweepWorkerLiveness(ctx)
		if l := f.lease(t); l.EndedAt == nil || l.ActiveAt(now) {
			t.Errorf("lease of the dead worker = %+v", l)
		}
	})
}

// However a worker ends, its lease ends before anything of it is removed.
func TestWorkerLease_EndsBeforeCleanup(t *testing.T) {
	for name, end := range map[string]func(t *testing.T, f *livenessFixture){
		"handed in": func(t *testing.T, f *livenessFixture) { f.transition(t, "trn_df_review") },
		"operator stop": func(t *testing.T, f *livenessFixture) {
			if _, err := f.svc.StopItemWorker(context.Background(), "wi_wk", "alice"); err != nil {
				t.Fatal(err)
			}
		},
		"crash": func(_ *testing.T, f *livenessFixture) {
			f.l.kill("wi_wk", 1, "oom")
			f.svc.SweepWorkerLiveness(context.Background())
		},
	} {
		t.Run(name, func(t *testing.T) {
			onBothStores(t, func(t *testing.T, store domain.Store) {
				f := leaseFixture(t, store)
				cleanups := 0
				f.svc.workers.launcher = &leaseLauncher{f.l, func() {
					cleanups++
					if f.lease(t).ActiveAt(time.Now()) {
						t.Error("the lease is active while the worker is removed")
					}
				}}
				f.svc.workers.stopper = f.svc.workers.launcher.(domain.WorkerStopper)
				f.transition(t, "trn_df_start")
				if !f.lease(t).ActiveAt(time.Now()) {
					t.Fatal("the running worker has no active lease")
				}
				end(t, f)
				if l := f.lease(t); l.ActiveAt(time.Now()) || l.EndedAt == nil {
					t.Errorf("lease = %+v, want it ended", l)
				}
				if name != "crash" && cleanups == 0 {
					t.Error("nothing was removed")
				}
			})
		})
	}
}

// A restarted worker is another attempt, with its own lease.
func TestWorkerLease_Restart(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := leaseFixture(t, store)
		f.transition(t, "trn_df_start")
		first := f.lease(t)
		if _, err := f.svc.RestartItemWorker(context.Background(), "wi_wk", "alice"); err != nil {
			t.Fatal(err)
		}
		if l := f.lease(t); l.AttemptID == first.AttemptID || !l.ActiveAt(time.Now()) {
			t.Errorf("lease after the restart = %+v", l)
		}
		if l, err := f.store.GetWorkerLease(context.Background(), first.AttemptID); err != nil || l.ActiveAt(time.Now()) {
			t.Errorf("lease of the first attempt = %+v, %v; want it inactive", l, err)
		}
	})
}

// A start that failed after the worker was created leaves no active lease.
func TestWorkerLease_FailedStart(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := leaseFixture(t, store)
		booted := &bootedLauncher{inspectingLauncher: f.l, loseAnswers: 1}
		booted.booted = func(string) {
			if !f.lease(t).ActiveAt(time.Now()) {
				t.Error("no active lease when the worker starts")
			}
		}
		f.svc.workers.launcher = booted
		f.transition(t, "trn_df_start")
		if l := f.lease(t); l == nil || l.ActiveAt(time.Now()) {
			t.Errorf("lease = %+v, want an inactive one", l)
		}
	})
}

// Only an agent that Hive's directory gives as active gets a lease.
func TestWorkerLease_AgentAccessState(t *testing.T) {
	for name, c := range map[string]struct {
		state string
		lease bool
	}{
		"active":      {`,"agent_access_state":"AGENT_ACCESS_STATE_ACTIVE"`, true},
		"disabled":    {`,"agent_access_state":"AGENT_ACCESS_STATE_DISABLED"`, false},
		"unspecified": {`,"agent_access_state":"AGENT_ACCESS_STATE_UNSPECIFIED"`, false},
		"absent":      {"", false},
	} {
		t.Run(name, func(t *testing.T) {
			onBothStores(t, func(t *testing.T, store domain.Store) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					_, _ = io.WriteString(w, `{"principals":[{"kind":"agent","principal":"ag-dev","username":"flow-dev"`+c.state+`}]}`)
				}))
				t.Cleanup(srv.Close)
				dir, err := hive.NewDirectory(svcclient.Config{BaseURL: srv.URL, Token: "tok"})
				if err != nil {
					t.Fatal(err)
				}
				f := leaseFixture(t, store)
				f.svc.WithPrincipals(dir)
				f.transition(t, "trn_df_start")
				if len(f.l.spawns) != 1 {
					t.Fatalf("spawns = %d, want 1", len(f.l.spawns))
				}
				if l := f.lease(t); (l != nil) != c.lease {
					t.Errorf("lease = %+v, want one: %v", l, c.lease)
				}
			})
		})
	}
}

// Without everything a lease binds there is none, and the worker still starts.
func TestWorkerLease_None(t *testing.T) {
	agent := domain.Principal{Kind: "agent", Principal: "ag-dev", Username: "flow-dev", Enabled: true}
	disabled, person := agent, agent
	disabled.Enabled, person.Kind = false, "user"
	twin := agent
	twin.Principal = "ag-twin"
	for name, change := range map[string]func(f *livenessFixture){
		"no node":          func(f *livenessFixture) { f.l.place.NodeID = "" },
		"no drive":         func(f *livenessFixture) { f.l.place.SecretsDriveID = "" },
		"no directory":     func(f *livenessFixture) { f.svc.WithPrincipals(nil) },
		"unknown agent":    func(f *livenessFixture) { f.svc.WithPrincipals(agentDirectory{}) },
		"disabled agent":   func(f *livenessFixture) { f.svc.WithPrincipals(agentDirectory{disabled}) },
		"a person":         func(f *livenessFixture) { f.svc.WithPrincipals(agentDirectory{person}) },
		"two of that name": func(f *livenessFixture) { f.svc.WithPrincipals(agentDirectory{agent, twin}) },
	} {
		t.Run(name, func(t *testing.T) {
			store, err := sqlite.Open(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { store.Close() })
			f := leaseFixture(t, store)
			change(f)
			f.transition(t, "trn_df_start")
			if len(f.l.spawns) != 1 {
				t.Fatalf("spawns = %d, want 1", len(f.l.spawns))
			}
			if l := f.lease(t); l != nil {
				t.Errorf("lease = %+v, want none", l)
			}
		})
	}
}
