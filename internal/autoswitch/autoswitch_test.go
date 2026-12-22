// SPDX-License-Identifier: Apache-2.0
package autoswitch

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 23, 4, 0, 0, 0, time.UTC)

func at(d time.Duration) *time.Time { v := t0.Add(d); return &v }

type fakePools struct {
	pools []Pool
	err   error
}

func (f *fakePools) Pools(context.Context) ([]Pool, error) { return f.pools, f.err }

type switchCall struct {
	account, model string
	agents         string
}

type fakeHive struct {
	agents   []Agent
	calls    []switchCall
	finished map[string]bool
	startErr error
}

func (f *fakeHive) ListAutoSwitchAgents(context.Context) ([]Agent, error) { return f.agents, nil }
func (f *fakeHive) StartSwitch(_ context.Context, account, model string, agents []string) (string, error) {
	f.calls = append(f.calls, switchCall{account, model, strings.Join(agents, ",")})
	if f.startErr != nil {
		return "", f.startErr
	}
	return "rol_" + account, nil
}
func (f *fakeHive) SwitchFinished(_ context.Context, id string) (bool, error) {
	return f.finished[id], nil
}

type fakeWaker struct{ woken []string }

func (f *fakeWaker) Wake(_ context.Context, agent, _, prompt string) error {
	f.woken = append(f.woken, agent+": "+prompt)
	return nil
}

type fakePoster struct{ lines []string }

func (f *fakePoster) Post(_ context.Context, _, content string) error {
	f.lines = append(f.lines, content)
	return nil
}

// The Tuesday case: claude-work is stale at 0% with a reset that has passed.
func tuesday(now time.Time) ([]Pool, *Service, *fakeHive, *fakeWaker, *fakePoster) {
	pools := []Pool{
		{Account: "claude-work", Fresh: false, Remaining: 0, ReadAt: t0.Add(-30 * time.Hour), ResetsAt: at(0)},
		{Account: "claude-personal", Fresh: true, Remaining: 25, ReadAt: now, ResetsAt: at(33 * time.Hour)},
	}
	list := []Choice{{"claude-work", "claude-opus-5-5", true}, {"claude-personal", "claude-opus-5-5", true}}
	hive := &fakeHive{agents: []Agent{
		{ID: "a1", Name: "flow-lead", Account: "claude-personal", Accounts: list},
		{ID: "a2", Name: "hive-lead", Account: "claude-personal", Accounts: list},
	}, finished: map[string]bool{}}
	w, p := &fakeWaker{}, &fakePoster{}
	s := New(Config{Mode: ModeOn, Pools: &fakePools{pools: pools}, Switcher: hive, Waker: w, Poster: p, Now: func() time.Time { return now }})
	return pools, s, hive, w, p
}

func TestBeforeTheResetNothingMoves(t *testing.T) {
	_, s, hive, _, _ := tuesday(t0.Add(-time.Minute))
	s.Pass(context.Background())
	if len(hive.calls) != 0 {
		t.Fatalf("switched before the reset: %+v", hive.calls)
	}
}

func TestStaleAccountThatResetIsUsed(t *testing.T) {
	_, s, hive, w, _ := tuesday(t0.Add(2 * time.Minute))
	ctx := context.Background()
	s.Pass(ctx)
	if len(hive.calls) != 1 || hive.calls[0] != (switchCall{"claude-work", "claude-opus-5-5", "a1,a2"}) {
		t.Fatalf("calls = %+v", hive.calls)
	}
	s.Pass(ctx) // still running: no second rollout, no wake
	if len(hive.calls) != 1 || len(w.woken) != 0 {
		t.Fatalf("calls = %+v, woken = %v", hive.calls, w.woken)
	}
	// a1 moved, a2 didn't: a1 is woken, a2 is tried again.
	hive.finished["rol_claude-work"] = true
	hive.agents[0].Account = "claude-work"
	s.Pass(ctx)
	if len(w.woken) != 1 || !strings.HasPrefix(w.woken[0], "a1: ") || !strings.Contains(w.woken[0], "claude-work") {
		t.Fatalf("woken = %v", w.woken)
	}
	if len(hive.calls) != 2 || hive.calls[1].agents != "a2" {
		t.Fatalf("calls = %+v", hive.calls)
	}
}

func TestBusyIsNotAFailure(t *testing.T) {
	_, s, hive, _, p := tuesday(t0.Add(time.Minute))
	hive.startErr = ErrBusy
	for range 5 {
		s.Pass(context.Background())
	}
	if len(hive.calls) != 5 || len(p.lines) != 0 {
		t.Fatalf("calls = %d, lines = %v", len(hive.calls), p.lines)
	}
}

func TestSwitchingAndUnusableAreSkipped(t *testing.T) {
	_, s, hive, _, _ := tuesday(t0.Add(time.Minute))
	hive.agents[0].Switching = true
	hive.agents[1].Accounts[0].Usable = false // credential not mounted
	s.Pass(context.Background())
	if len(hive.calls) != 0 {
		t.Fatalf("calls = %+v", hive.calls)
	}
}

func TestFreshButEmptyAccountIsSkipped(t *testing.T) {
	now := t0.Add(-time.Hour)
	s := New(Config{Mode: ModeOn})
	pools := map[string]Pool{
		"claude-work":     {Account: "claude-work", Fresh: true, Remaining: 5, ReadAt: now, ResetsAt: at(0)},
		"claude-personal": {Account: "claude-personal", Fresh: true, Remaining: 40, ReadAt: now},
	}
	both := []Choice{{"claude-work", "", true}, {"claude-personal", "", true}}
	got, _, ok := s.Target(Agent{Accounts: both}, pools, now)
	if !ok || got.Account != "claude-personal" {
		t.Fatalf("target = %+v, %v", got, ok)
	}
	// A stale reading of an account that hasn't reset yet doesn't count.
	pools["claude-personal"] = Pool{Account: "claude-personal", Fresh: false, Remaining: 40, ReadAt: now}
	if got, _, ok := s.Target(Agent{Accounts: both}, pools, now); ok {
		t.Fatalf("target = %+v on stale data", got)
	}
	// Accounts not on the list are never used.
	if _, _, ok := s.Target(Agent{Accounts: []Choice{{"agy-gemini", "", true}}}, pools, now); ok {
		t.Fatal("used an account Allot doesn't know")
	}
}

func TestFailuresStopAfterMaxTriesAndPostOnce(t *testing.T) {
	_, s, hive, w, p := tuesday(t0.Add(time.Minute))
	hive.agents = hive.agents[:1]
	hive.startErr = errors.New("403")
	ctx := context.Background()
	for range 6 {
		s.Pass(ctx)
	}
	if len(hive.calls) != 3 {
		t.Fatalf("tries = %d, want 3", len(hive.calls))
	}
	if len(p.lines) != 1 || !strings.Contains(p.lines[0], "a1") || len(w.woken) != 0 {
		t.Fatalf("lines = %v, woken = %v", p.lines, w.woken)
	}
}

func TestDryRunOnlyPostsOnce(t *testing.T) {
	_, s, hive, w, p := tuesday(t0.Add(time.Minute))
	s.cfg.Mode = ModeDryRun
	s.Pass(context.Background())
	s.Pass(context.Background())
	if len(hive.calls) != 0 || len(w.woken) != 0 {
		t.Fatalf("dry run acted: %+v %v", hive.calls, w.woken)
	}
	if len(p.lines) != 2 || !strings.Contains(p.lines[0], "would switch flow-lead from `claude-personal` to `claude-work`") {
		t.Fatalf("lines = %v", p.lines)
	}
}

func TestOffAndAllotDown(t *testing.T) {
	_, s, hive, _, _ := tuesday(t0.Add(time.Minute))
	s.cfg.Mode = ModeOff
	s.Pass(context.Background())
	s.cfg.Mode = ModeOn
	s.cfg.Pools = &fakePools{err: errors.New("down")}
	s.Pass(context.Background())
	if len(hive.calls) != 0 {
		t.Fatalf("calls = %+v", hive.calls)
	}
}

func TestParseMode(t *testing.T) {
	for in, want := range map[string]string{"": ModeOff, "off": ModeOff, " on ": ModeOn, "dry-run": ModeDryRun} {
		if got, err := ParseMode(in); err != nil || got != want {
			t.Errorf("ParseMode(%q) = %q, %v", in, got, err)
		}
	}
	if _, err := ParseMode("yes"); err == nil {
		t.Error("yes accepted")
	}
}

// A held agent is neither switched nor woken; after the release it is.
func TestHeldAgentIsNotSwitchedOrWoken(t *testing.T) {
	_, s, hive, w, _ := tuesday(t0.Add(2 * time.Minute))
	held := map[string]bool{"a2": true}
	s.cfg.Held = func(_ context.Context, id string) bool { return held[id] }
	ctx := context.Background()
	s.Pass(ctx)
	if len(hive.calls) != 1 || hive.calls[0].agents != "a1" {
		t.Fatalf("calls = %+v", hive.calls)
	}
	held["a1"] = true // held while its rollout runs
	hive.finished["rol_claude-work"] = true
	hive.agents[0].Account = "claude-work"
	s.Pass(ctx)
	if len(w.woken) != 0 {
		t.Fatalf("woken while held: %v", w.woken)
	}
	held = map[string]bool{}
	s.Pass(ctx)
	if len(hive.calls) != 2 || hive.calls[1].agents != "a2" {
		t.Fatalf("after the release: calls = %+v", hive.calls)
	}
}

func TestOnPoolsSeesEveryRead(t *testing.T) {
	var reads int
	pools := &fakePools{pools: []Pool{{Account: "claude-work", ResetsAt: at(0)}}}
	hive := &fakeHive{finished: map[string]bool{}}
	s := New(Config{Mode: ModeOn, Pools: pools, Switcher: hive, Now: func() time.Time { return t0 },
		OnPools: func(_ context.Context, p []Pool) { reads += len(p) }})
	s.Pass(context.Background())
	s.run = &rollout{id: "rol_1"} // a rollout that isn't finished
	s.Pass(context.Background())
	pools.err = errors.New("down")
	s.Pass(context.Background())
	if reads != 2 {
		t.Fatalf("reads = %d, want 2: also while a rollout runs, not when Allot fails", reads)
	}
}
