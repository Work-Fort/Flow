// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/liveness"
)

type recordingMetrics struct {
	domain.NopMetrics
	mu     sync.Mutex
	events []string
}

func (m *recordingMetrics) add(e string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events = append(m.events, e)
}

func (m *recordingMetrics) WorkerExited(inst, reason string) { m.add("exit " + inst + " " + reason) }
func (m *recordingMetrics) RuleRun(result string)            { m.add("rule " + result) }

func (m *recordingMetrics) want(t *testing.T, want ...string) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if !slices.Equal(m.events, want) {
		t.Errorf("metrics = %v, want %v", m.events, want)
	}
}

func TestMetrics_WorkerExitCountedOnce(t *testing.T) {
	f := newLivenessFixture(t, `{"node_url":"http://n1"}`, `{"combine_repo":"flow"}`)
	m := &recordingMetrics{}
	f.svc.WithMetrics(m)
	ctx := context.Background()
	f.transition(t, "trn_df_start")
	f.svc.SweepWorkerLiveness(ctx)
	m.want(t)
	f.l.kill("wi_wk", 255, "")
	f.svc.SweepWorkerLiveness(ctx)
	f.svc.SweepWorkerLiveness(ctx)
	m.want(t, "exit ins_wk "+domain.WorkerExitReason255)
}

// A worker whose account needs a sign-in is counted too, with and without
// another candidate to move on to.
func TestMetrics_SignInExitCountedOnce(t *testing.T) {
	f, _ := newParentShareFixture(t, `{}`, "a", "b")
	m := &recordingMetrics{}
	f.svc.WithMetrics(m)
	exit := "exit ins_wk " + domain.WorkerExitReasonSignInRejected
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	f.die("wi_a", domain.WorkerExitSignInRejected)
	f.svc.SweepWorkerLiveness(context.Background())
	m.want(t, exit)
	f.die("wi_a", domain.WorkerExitSignInRejected)
	f.svc.SweepWorkerLiveness(context.Background())
	m.want(t, exit, exit)
}

func TestMetrics_RuleRuns(t *testing.T) {
	f := newRulesFixture(t)
	m := &recordingMetrics{}
	f.svc.WithMetrics(m)
	f.addInstance(t, "app", nil, domain.InstanceRule{Key: "hello", On: domain.TriggerItemCreated,
		Do: []domain.RuleAction{{Post: &domain.RulePost{Channel: "ops", Text: "hi"}}}})
	f.newItem(t, "ins_app", "wi_1", "")
	m.want(t, "rule succeeded")
	f.chat.postErr = func(domain.ChatNotice) error { return domain.ErrPermissionDenied }
	f.newItem(t, "ins_app", "wi_2", "")
	m.want(t, "rule succeeded", "rule failed")
}

func TestLoops_BackgroundLoopsTick(t *testing.T) {
	f := newLivenessFixture(t, `{"node_url":"http://n1"}`, `{"combine_repo":"flow"}`)
	loops := liveness.New()
	f.svc.WithLoops(loops)
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	f.svc.workers.livenessInterval = time.Millisecond
	wg.Go(func() { f.svc.RunWorkerReconciler(ctx, time.Millisecond) })
	wg.Go(func() { f.svc.RunRuleSchedules(ctx, time.Millisecond) })
	wg.Go(func() { f.svc.RunStaleSweep(ctx, time.Millisecond) })
	wg.Go(func() { f.svc.RunGitHubEvents(ctx, 0) }) // switched off

	names := []string{liveness.GitHubEvents, liveness.RuleSchedules, liveness.StaleSweep, liveness.WorkerLiveness, liveness.WorkerReconciler}
	deadline := time.Now().Add(10 * time.Second)
	for {
		ticked := []string{}
		for _, l := range loops.List() {
			if (l.Interval == 0) != (l.Name == liveness.GitHubEvents) {
				t.Fatalf("loop = %+v", l)
			}
			if l.Interval == 0 || !l.LastTick.IsZero() {
				ticked = append(ticked, l.Name)
			}
		}
		if slices.Equal(ticked, names) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("ticked: %v, want %v", ticked, names)
		}
		time.Sleep(time.Millisecond)
	}
}
