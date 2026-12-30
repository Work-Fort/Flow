// SPDX-License-Identifier: Apache-2.0
package schedules_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/schedules"
)

// fakeWaker answers its answers in turn, the last one again and again.
type fakeWaker struct {
	mu      sync.Mutex
	answers []domain.WakeAgentResult
	err     error
	calls   []domain.WakeAgentRequest
}

func (f *fakeWaker) WakeAgent(_ context.Context, req domain.WakeAgentRequest) (domain.WakeAgentResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, req)
	if f.err != nil {
		return domain.WakeAgentResult{}, f.err
	}
	res := f.answers[0]
	if len(f.answers) > 1 {
		f.answers = f.answers[1:]
	}
	return res, nil
}

func answers(statuses ...domain.WakeStatus) *fakeWaker {
	f := &fakeWaker{}
	for _, s := range statuses {
		f.answers = append(f.answers, domain.WakeAgentResult{Status: s})
	}
	return f
}

type startEnv struct {
	*env
	waker *fakeWaker
}

func newStartEnv(t *testing.T, w *fakeWaker, sw domain.AgentSwitchReader) *startEnv {
	return &startEnv{newEnv(t, schedules.Config{Waker: w, Switches: sw}), w}
}

func (e *startEnv) want(t *testing.T, what string, calls int) {
	t.Helper()
	e.svc.WaitStarts()
	e.waker.mu.Lock()
	defer e.waker.mu.Unlock()
	if len(e.waker.calls) != calls {
		t.Fatalf("%s: %d wake calls, want %d", what, len(e.waker.calls), calls)
	}
}

func (e *startEnv) enqueue(t *testing.T, agent string) *domain.AgentWake {
	t.Helper()
	w, err := e.svc.EnqueueWake(context.Background(), &flowv1.AgentWake{AgentId: agent})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// later moves the clock and lets the scheduler look at the starts.
func (e *startEnv) later(d time.Duration) {
	e.svc.WaitStarts()
	e.advance(d)
	e.svc.CheckStarts(context.Background())
	e.svc.WaitStarts()
}

func (e *startEnv) schedule(t *testing.T, agent string) {
	t.Helper()
	if err := e.svc.Create(context.Background(), &domain.Schedule{AgentID: agent, Interval: time.Hour, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	e.advance(time.Hour)
	if n := e.svc.Tick(context.Background()); n != 1 {
		t.Fatalf("fired %d", n)
	}
}

func TestStart_ScheduleStartsStoppedAgentOnce(t *testing.T) {
	e := newStartEnv(t, answers(domain.WakeStatusWaking), nil)
	e.schedule(t, "lead")
	e.want(t, "schedule fired", 1)
	if c := e.waker.calls[0]; c.AgentID != "lead" || c.Reason != domain.WakeReasonSchedule {
		t.Fatalf("call = %+v", c)
	}
	for range 10 {
		e.later(time.Minute)
	}
	e.want(t, "wake still waiting", 1)
}

func TestStart_ConnectedAgentIsNotStarted(t *testing.T) {
	e := newStartEnv(t, answers(domain.WakeStatusWaking), nil)
	_, leave := e.svc.Hub().Subscribe("lead")
	e.schedule(t, "lead")
	e.later(2 * time.Minute)
	e.want(t, "connected", 0)

	// Its stream ends right after a wake that it never acknowledged: the look
	// a minute later starts it.
	e.enqueue(t, "lead")
	leave()
	e.want(t, "just left", 0)
	e.later(2 * time.Minute)
	e.want(t, "gone with a wake waiting", 1)
}

func TestStart_WakeAfterDisconnectNeedNotWait(t *testing.T) {
	e := newStartEnv(t, answers(domain.WakeStatusWaking), nil)
	_, leave := e.svc.Hub().Subscribe("lead")
	e.enqueue(t, "lead")
	leave()
	e.enqueue(t, "lead")
	e.want(t, "second wake", 1)
}

func TestStart_BurstMakesOneCall(t *testing.T) {
	e := newStartEnv(t, answers(domain.WakeStatusWaking), nil)
	for range 5 {
		e.enqueue(t, "lead")
	}
	e.want(t, "burst", 1)
}

func TestStart_FinalAnswersAreNotRetried(t *testing.T) {
	for _, status := range []domain.WakeStatus{domain.WakeStatusNotWakeable, domain.WakeStatusDisabled} {
		e := newStartEnv(t, answers(status), nil)
		e.enqueue(t, "lead")
		for range 20 {
			e.later(5 * time.Minute)
		}
		e.want(t, string(status), 1)
	}
}

func TestStart_PassingAnswersAreRetriedWhileAWakeWaits(t *testing.T) {
	for _, status := range []domain.WakeStatus{domain.WakeStatusHeld, domain.WakeStatusLocked, domain.WakeStatusCapacityExceeded} {
		e := newStartEnv(t, answers(status, status, domain.WakeStatusWaking), nil)
		e.enqueue(t, "lead")
		e.later(time.Second)
		e.want(t, string(status)+": before the backoff", 1)
		for range 5 {
			e.later(5 * time.Minute)
		}
		e.want(t, string(status)+": until it starts", 3)
	}

	e := newStartEnv(t, &fakeWaker{err: errors.New("hive is down")}, nil)
	w := e.enqueue(t, "lead")
	e.later(5 * time.Minute)
	e.want(t, "error", 2)
	if _, err := e.store.AckAgentWake(context.Background(), w.WakeID, e.clock()); err != nil {
		t.Fatal(err)
	}
	e.later(5 * time.Minute)
	e.want(t, "nothing waits any more", 2)
}

func TestStart_RunningAgentIsLookedAtAFewTimes(t *testing.T) {
	// The agent was just stopping: a later look starts it.
	e := newStartEnv(t, answers(domain.WakeStatusAlreadyRunning, domain.WakeStatusWaking), nil)
	e.enqueue(t, "lead")
	e.later(time.Minute)
	e.want(t, "was stopping", 2)

	// It runs, but has no runner that opens the stream.
	e = newStartEnv(t, answers(domain.WakeStatusAlreadyRunning), nil)
	e.enqueue(t, "lead")
	for range 30 {
		e.later(time.Minute)
	}
	e.want(t, "never connects", 5)
}

func TestStart_RespectsHiveSwitch(t *testing.T) {
	sw := &fakeSwitches{sw: map[string]*domain.AgentSwitch{
		"off": {Step: "off"}, "moving": {Enabled: true, Step: "stopping"},
	}}
	e := newStartEnv(t, answers(domain.WakeStatusWaking), sw)
	e.enqueue(t, "off")
	e.enqueue(t, "moving")
	e.later(time.Minute)
	e.want(t, "off or switching", 0)
	sw.mu.Lock()
	sw.sw["moving"] = &domain.AgentSwitch{Enabled: true, Step: "on"}
	sw.mu.Unlock()
	e.later(5 * time.Minute)
	e.want(t, "switch settled", 1)

	// Work wakes skip an agent that is off, as schedules do.
	w, err := e.svc.EnqueueWorkWake(context.Background(), &flowv1.AgentWake{AgentId: "off"})
	if w != nil || err != nil {
		t.Fatalf("work wake of a switched-off agent = %+v, %v", w, err)
	}
	if w, err = e.svc.EnqueueWorkWake(context.Background(), &flowv1.AgentWake{AgentId: "moving"}); err != nil || w.Reason != domain.WakeReasonWork {
		t.Fatalf("work wake = %+v, %v", w, err)
	}
}

func TestStart_RestartPicksUpWaitingWakes(t *testing.T) {
	e := newStartEnv(t, answers(domain.WakeStatusWaking), nil)
	if err := e.store.EnqueueAgentWake(context.Background(), &domain.AgentWake{
		WakeID: "wak_old", AgentID: "lead", Reason: "work", FiredAt: e.clock(), ExpiresAt: e.clock().Add(time.Hour),
	}, false); err != nil {
		t.Fatal(err)
	}
	e.svc.RecoverStarts(context.Background())
	e.svc.CheckStarts(context.Background())
	e.want(t, "runners get time to reconnect", 0)
	e.later(2 * time.Minute)
	e.want(t, "after the restart", 1)
}

func TestStartNeeded(t *testing.T) {
	sw := &fakeSwitches{sw: map[string]*domain.AgentSwitch{
		"off": {Step: "off"}, "moving": {Enabled: true, Step: "stopping"}, "on": {Enabled: true, Step: "on"},
	}}
	e := newStartEnv(t, answers(domain.WakeStatusCapacityExceeded), sw)
	want := func(agent string, needed, now bool) {
		t.Helper()
		if n, w, err := e.svc.StartNeeded(context.Background(), agent); n != needed || w != now || err != nil {
			t.Errorf("%s: needed %v, now %v, %v; want %v, %v", agent, n, w, err, needed, now)
		}
	}
	want("on", false, false)
	e.enqueue(t, "off")
	e.enqueue(t, "moving")
	w := e.enqueue(t, "on")
	want("off", false, false)
	want("moving", true, false)
	want("on", true, true)
	if _, err := e.store.AckAgentWake(context.Background(), w.WakeID, e.clock()); err != nil {
		t.Fatal(err)
	}
	want("on", false, false)
	e.enqueue(t, "on")
	want("on", true, true)
	e.svc.WaitStarts()
	e.advance(domain.DefaultWakeTTL)
	want("on", false, false)
}

// Off, wakes wait; on again, only the agents that no start covered are started.
func TestSetStarts(t *testing.T) {
	ctx := context.Background()
	e := newStartEnv(t, answers(domain.WakeStatusWaking), nil)
	set := func(on bool) {
		t.Helper()
		if err := e.svc.SetStarts(ctx, on); err != nil {
			t.Fatal(err)
		}
	}
	e.advance(time.Hour) // past the wait for runners after a start of Flow
	e.enqueue(t, "a")
	e.want(t, "on", 1)
	set(false)
	e.enqueue(t, "b")
	e.later(time.Hour)
	e.want(t, "off", 1)
	set(true)
	e.want(t, "on again", 2)
	set(true)
	e.later(time.Hour)
	set(false)
	set(true)
	e.later(time.Hour)
	e.want(t, "toggled once more", 2)
}
