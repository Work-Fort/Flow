// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

type fakeLimits struct {
	mu      sync.Mutex
	reports []domain.QuotaLimitReport
	err     error
	hold    chan struct{} // if set, reports take until it is closed
	timed   bool          // every report had a deadline
}

func (l *fakeLimits) ReportLimit(ctx context.Context, r domain.QuotaLimitReport) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, l.timed = ctx.Deadline()
	l.reports = append(l.reports, r)
	if l.hold != nil {
		<-l.hold
	}
	return l.err
}

func newLimitFixture(t *testing.T) (*routingFixture, *fakeLimits) {
	t.Helper()
	f, l := newRoutingFixture(t, `{}`), &fakeLimits{}
	f.svc.workers.defaults.Routing.Limits = l
	return f, l
}

// stoppedAt sets when the runtime says that the item's worker stopped.
func (f *routingFixture) stoppedAt(id string, at time.Time) {
	f.l.mu.Lock()
	defer f.l.mu.Unlock()
	st := f.l.status[id]
	st.StoppedAt = &at
	f.l.status[id] = st
}

func TestReportLimit_UsedUpAccount(t *testing.T) {
	f, l := newLimitFixture(t)
	f.startWith(t, "wi_a", "", flowItem)
	runs, err := f.store.ListWorkerRuns(context.Background(), "wi_a")
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs = %+v, %v", runs, err)
	}
	exit := time.Now().Add(-time.Minute).UTC()
	f.stoppedAt("wi_a", exit)
	f.die("wi_a", domain.WorkerExitLimitReached)

	if len(l.reports) != 1 || !l.timed {
		t.Fatalf("reports = %+v, with a deadline: %t", l.reports, l.timed)
	}
	want := domain.QuotaLimitReport{
		Provider: "anthropic", Account: "claude-a", Model: runs[0].Model, At: exit, RetryAt: exit.Add(15 * time.Minute), Code: "worker_exit_80",
		TeamID: runs[0].TeamID, ProjectID: "prj_1", InstanceID: "ins_wk", WorkItemID: "wi_a", WorkerRunID: runs[0].ID,
	}
	if want.Model == "" || want.WorkerRunID == "" {
		t.Fatalf("run = %+v", runs[0])
	}
	if l.reports[0] != want {
		t.Errorf("report =\n%+v\nwant\n%+v", l.reports[0], want)
	}

	// Neither later sweeps nor a restart of Flow report it again.
	f.svc.SweepWorkerLiveness(context.Background())
	f.restartFlow(false)
	f.svc.workers.defaults.Routing.Limits = l
	f.svc.SweepWorkerLiveness(context.Background())
	if len(l.reports) != 1 {
		t.Errorf("reported again: %+v", l.reports)
	}
}

// A report that fails changes nothing for Flow.
func TestReportLimit_FailureKeepsFailover(t *testing.T) {
	f, l := newLimitFixture(t)
	l.err = errors.New("HTTP 403")
	f.startWith(t, "wi_a", "", flowItem)
	f.die("wi_a", domain.WorkerExitLimitReached)
	if len(l.reports) != 1 {
		t.Fatalf("reports = %+v", l.reports)
	}
	if s := f.spec(t, "wi_a"); s.Env[envAllotAccount] != "claude-b" {
		t.Errorf("spec = %+v", s)
	}
	if d := f.deathPayload(t, domain.AuditEventWorkerExited); d.ExhaustedAccount != "claude-a" || d.CooldownUntil == nil {
		t.Errorf("worker_exited = %+v", d)
	}
}

// The next worker starts while the quota service has yet to answer.
func TestReportLimit_SlowServiceHoldsNothingUp(t *testing.T) {
	f, l := newLimitFixture(t)
	f.startWith(t, "wi_a", "", flowItem)
	f.restartFlow(true)
	l.hold = make(chan struct{})
	release := sync.OnceFunc(func() { close(l.hold) })
	defer release()
	f.svc.workers.defaults.Routing.Limits = l
	f.l.kill("wi_a", domain.WorkerExitLimitReached, "")
	f.svc.SweepWorkerLiveness(context.Background())
	started := func() int {
		f.l.mu.Lock()
		defer f.l.mu.Unlock()
		return len(f.ll.started)
	}
	for deadline := time.Now().Add(20 * time.Second); started() < 2; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the next worker waits for the report")
		}
	}
	release()
	f.svc.WaitWorkers()
	if len(l.reports) != 1 || !l.timed {
		t.Errorf("reports = %+v, with a deadline: %t", l.reports, l.timed)
	}
}

func TestReportLimit_NotReported(t *testing.T) {
	for name, tc := range map[string]struct {
		code            int
		stopped         time.Duration // before now
		provider, accnt string
	}{
		"another exit":      {1, time.Minute, "p", "x"},
		"no provider":       {domain.WorkerExitLimitReached, time.Minute, "", "x"},
		"no account":        {domain.WorkerExitLimitReached, time.Minute, "p", ""},
		"deadline has past": {domain.WorkerExitLimitReached, accountCooldown + time.Minute, "p", "x"},
	} {
		t.Run(name, func(t *testing.T) {
			f, l := newLimitFixture(t)
			f.hive.set = `{"strategy":"s","candidates":[{"id":"c:1","credential_source":"secret","allot":{"provider":"` + tc.provider + `","account":"` + tc.accnt + `"},"profile":{"runtime":"native","model":"m"}}]}`
			f.startWith(t, "wi_a", "", flowItem)
			f.stoppedAt("wi_a", time.Now().Add(-tc.stopped))
			f.die("wi_a", tc.code)
			f.deathPayload(t, domain.AuditEventWorkerExited)
			if len(l.reports) != 0 {
				t.Errorf("reports = %+v", l.reports)
			}
		})
	}
}

// A death that could not be recorded is handled again. Its limit is not sent
// twice, and after a restart of Flow it has the same times, so that the quota
// service takes it for a duplicate.
func TestReportLimit_Replay(t *testing.T) {
	f, l := newLimitFixture(t)
	ctx := context.Background()
	f.startWith(t, "wi_a", "", flowItem)
	f.stoppedAt("wi_a", time.Now().Add(-time.Minute))
	f.l.kill("wi_a", domain.WorkerExitLimitReached, "")
	f.svc.workers.defaults.Routing.Limits = l

	item, err := f.store.GetWorkItem(ctx, "wi_a")
	if err != nil {
		t.Fatal(err)
	}
	h, err := f.svc.workerHistories(ctx, "ins_wk")
	if err != nil {
		t.Fatal(err)
	}
	report := func(clock time.Time) {
		f.clock = clock
		st, err := f.l.InspectWorker(ctx, "wi_a", "")
		if err != nil {
			t.Fatal(err)
		}
		f.svc.reportLimit(ctx, item, deathPayload{WorkItemID: "wi_a", SpawnEventID: h["wi_a"].spawned.ID, StoppedAt: st.StoppedAt}, spawnedRouting(h["wi_a"].spawned))
	}
	report(time.Now())
	report(time.Now().Add(time.Minute))
	if len(l.reports) != 1 {
		t.Fatalf("reports = %+v", l.reports)
	}
	f.restartFlow(false)
	f.svc.workers.defaults.Routing.Limits = l
	report(time.Now().Add(2 * time.Minute))
	if len(l.reports) != 2 || l.reports[0] != l.reports[1] {
		t.Errorf("reports = %+v, want the same one", l.reports)
	}
}
