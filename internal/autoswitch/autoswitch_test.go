// SPDX-License-Identifier: Apache-2.0
package autoswitch

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/log"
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
	// listErrs are the errors of the next list calls; then they succeed.
	listErrs []error
	lists    int
}

func (f *fakeHive) ListAutoSwitchAgents(context.Context) ([]Agent, error) {
	f.lists++
	if len(f.listErrs) > 0 {
		err := f.listErrs[0]
		f.listErrs = f.listErrs[1:]
		return nil, err
	}
	return f.agents, nil
}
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
	s.SetMode(ModeDryRun)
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
	s.SetMode(ModeOff)
	s.Pass(context.Background())
	s.SetMode(ModeOn)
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

// offList is the Tuesday case after the reset, with flow-lead moved by hand to
// chatgpt-work, which isn't on its list.
func offList(p Pool) (*Service, *fakeHive, *fakeWaker, *fakePoster) {
	pools, s, hive, w, post := tuesday(t0.Add(2 * time.Minute))
	p.Account = "chatgpt-work"
	s.cfg.Pools = &fakePools{pools: append(pools, p)}
	hive.agents = hive.agents[:1]
	hive.agents[0].Account, hive.agents[0].OffList = "chatgpt-work", true
	return s, hive, w, post
}

func TestOffListAgentStaysOnAUsableAccount(t *testing.T) {
	soon, now := at(20*time.Minute), t0.Add(2*time.Minute)
	for name, p := range map[string]Pool{
		"quota left":             {Fresh: true, Known: true, Remaining: 40, ReadAt: now},
		"little left":            {Fresh: true, Known: true, Remaining: 3, ReadAt: now},
		"unknown quota":          {Fresh: true, ReadAt: now},
		"exhausted, resets soon": {Fresh: true, Known: true, BackAt: soon, ReadAt: now},
		"refused, back soon":     {Fresh: true, Known: true, Refused: true, BackAt: soon, ReadAt: now},
		"old reading, no reset":  {Known: true, ReadAt: now.Add(-30 * time.Hour)},
		"exhausted, has reset":   {Known: true, BackAt: at(0), ReadAt: now.Add(-30 * time.Hour)},
	} {
		for _, mode := range []string{ModeOn, ModeDryRun} {
			t.Run(name+"/"+mode, func(t *testing.T) {
				var logs bytes.Buffer
				log.SetOutput(&logs)
				defer log.SetOutput(os.Stderr)
				s, hive, w, post := offList(p)
				s.SetMode(mode)
				s.Pass(context.Background())
				s.Pass(context.Background())
				if len(hive.calls) != 0 || len(w.woken) != 0 || len(post.lines) != 0 {
					t.Fatalf("calls = %+v, woken = %v, lines = %v", hive.calls, w.woken, post.lines)
				}
				if n := strings.Count(logs.String(), "off list, left in place"); n != 2 || !strings.Contains(logs.String(), "flow-lead") {
					t.Fatalf("logged %d times, want once per pass: %s", n, logs.String())
				}
			})
		}
	}
}

func TestOffListAgentLeavesADeadAccount(t *testing.T) {
	now := t0.Add(2 * time.Minute)
	for name, tc := range map[string]struct {
		pool Pool
		why  string
	}{
		"exhausted":              {Pool{Fresh: true, Known: true, ReadAt: now}, "it is exhausted"},
		"exhausted, old reading": {Pool{Known: true, BackAt: at(9 * time.Hour), ReadAt: now.Add(-9 * time.Hour)}, "it is exhausted"},
		"refused":                {Pool{Fresh: true, Known: true, Refused: true, BackAt: at(5 * time.Hour), ReadAt: now}, "its requests are refused"},
	} {
		t.Run(name, func(t *testing.T) {
			why := "moved off `chatgpt-work`, which a person chose, because " + tc.why
			s, hive, w, post := offList(tc.pool)
			ctx := context.Background()
			s.Pass(ctx)
			if len(hive.calls) != 1 || hive.calls[0] != (switchCall{"claude-work", "claude-opus-5-5", "a1"}) || len(post.lines) != 0 {
				t.Fatalf("calls = %+v, lines = %v", hive.calls, post.lines)
			}
			hive.finished["rol_claude-work"] = true
			hive.agents[0].Account, hive.agents[0].OffList = "claude-work", false
			s.Pass(ctx)
			if len(post.lines) != 1 || !strings.Contains(post.lines[0], "flow-lead") || !strings.Contains(post.lines[0], why) {
				t.Fatalf("lines = %v", post.lines)
			}
			if len(w.woken) != 1 || !strings.Contains(w.woken[0], why) || strings.Contains(w.woken[0], "quota again") {
				t.Fatalf("woken = %v", w.woken)
			}

			s, hive, _, post = offList(tc.pool)
			s.SetMode(ModeDryRun)
			s.Pass(ctx)
			if len(hive.calls) != 0 || len(post.lines) != 1 || !strings.Contains(post.lines[0], why) {
				t.Fatalf("dry run: calls = %+v, lines = %v", hive.calls, post.lines)
			}
		})
	}
}

// Without off_list (an older Hive) an agent outside its list moves as before.
func TestMissingOffListIsUnchanged(t *testing.T) {
	s, hive, _, post := offList(Pool{Fresh: true, Known: true, Remaining: 40, ReadAt: t0})
	hive.agents[0].OffList = false
	s.Pass(context.Background())
	if len(hive.calls) != 1 || hive.calls[0].account != "claude-work" || len(post.lines) != 0 {
		t.Fatalf("calls = %+v, lines = %v", hive.calls, post.lines)
	}
}

// One failed list call doesn't lose the pass; two do, with one warning.
func TestListAgentsIsRetriedOnce(t *testing.T) {
	down := errors.New("timeout")
	for name, tc := range map[string]struct {
		errs                []error
		lists, calls, warns int
	}{
		"first call fails": {[]error{down}, 2, 1, 0},
		"both calls fail":  {[]error{down, down}, 2, 0, 1},
	} {
		t.Run(name, func(t *testing.T) {
			var logs bytes.Buffer
			log.SetOutput(&logs)
			defer log.SetOutput(os.Stderr)
			_, s, hive, _, _ := tuesday(t0.Add(2 * time.Minute))
			s.cfg.RetryAfter = time.Millisecond
			hive.listErrs = tc.errs
			s.Pass(context.Background())
			if hive.lists != tc.lists || len(hive.calls) != tc.calls {
				t.Fatalf("lists = %d, calls = %+v", hive.lists, hive.calls)
			}
			if n := strings.Count(logs.String(), "retrying once"); n != 1 {
				t.Fatalf("retry logged %d times: %s", n, logs.String())
			}
			if n := strings.Count(logs.String(), "nothing is switched"); n != tc.warns {
				t.Fatalf("warned %d times, want %d: %s", n, tc.warns, logs.String())
			}
		})
	}
}

// The wait before the retry ends with ctx.
func TestListRetryStopsWithContext(t *testing.T) {
	_, s, hive, _, _ := tuesday(t0.Add(2 * time.Minute))
	s.cfg.RetryAfter = time.Hour
	hive.listErrs = []error{errors.New("timeout")}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	s.Pass(ctx)
	if hive.lists != 1 || len(hive.calls) != 0 {
		t.Fatalf("lists = %d, calls = %+v", hive.lists, hive.calls)
	}
}

// switchOne moves flow-lead from claude-personal, as Allot reports it in p, to
// claude-work and returns who was woken and what was logged.
func switchOne(t *testing.T, p Pool, set func(*Config)) ([]string, string) {
	t.Helper()
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)
	pools, s, hive, w, _ := tuesday(t0.Add(2 * time.Minute))
	p.Account = "claude-personal"
	s.cfg.Pools = &fakePools{pools: []Pool{pools[0], p}}
	hive.agents = hive.agents[:1]
	set(&s.cfg)
	s.Pass(context.Background())
	hive.finished["rol_claude-work"] = true
	hive.agents[0].Account = "claude-work"
	s.Pass(context.Background())
	if len(hive.calls) != 1 || hive.calls[0].agents != "a1" {
		t.Fatalf("calls = %+v, want one switch", hive.calls)
	}
	return w.woken, logs.String()
}

func TestOnlyAgentsThatNeedItAreWoken(t *testing.T) {
	now := t0.Add(2 * time.Minute)
	healthy := Pool{Fresh: true, Known: true, Remaining: 40, ReadAt: now}
	exhausted := Pool{Fresh: true, Known: true, BackAt: at(5 * time.Hour), ReadAt: now}
	backSoon := Pool{Fresh: true, Known: true, BackAt: at(20 * time.Minute), ReadAt: now}
	refused := Pool{Fresh: true, Known: true, Remaining: 40, Refused: true, ReadAt: now}
	down := errors.New("down")
	for name, tc := range map[string]struct {
		pool              Pool
		waits, work, held bool
		waitsErr, workErr error
		woken             bool
	}{
		"healthy, idle":                    {pool: healthy},
		"healthy, has work":                {pool: healthy, work: true, woken: true},
		"healthy, has work, a wake waits":  {pool: healthy, work: true, waits: true},
		"healthy, work unknown":            {pool: healthy, workErr: down, woken: true},
		"healthy, idle, wakes unknown":     {pool: healthy, waitsErr: down},
		"exhausted":                        {pool: exhausted, woken: true},
		"exhausted, has work":              {pool: exhausted, work: true, woken: true},
		"exhausted, a wake waits":          {pool: exhausted, work: true, waits: true},
		"exhausted, wakes unknown":         {pool: exhausted, waitsErr: down, woken: true},
		"exhausted, back soon":             {pool: backSoon, woken: true},
		"refused":                          {pool: refused, woken: true},
		"healthy, has work, but is held":   {pool: healthy, work: true, held: true},
		"exhausted, has work, but is held": {pool: exhausted, work: true, held: true},
	} {
		t.Run(name, func(t *testing.T) {
			heldCalls := 0
			woken, logs := switchOne(t, tc.pool, func(c *Config) {
				// The hold is placed while the rollout runs.
				c.Held = func(context.Context, string) bool { heldCalls++; return tc.held && heldCalls > 1 }
				c.WakeWaits = func(context.Context, string) (bool, error) { return tc.waits, tc.waitsErr }
				c.HasWork = func(context.Context, string) (bool, error) { return tc.work, tc.workErr }
			})
			if got := len(woken) == 1; got != tc.woken || len(woken) > 1 {
				t.Fatalf("woken = %v, want a wake: %v", woken, tc.woken)
			}
			want := "switched silently (idle)"
			switch {
			case tc.held:
				want = "the agent is held; not woken"
			case tc.woken:
				want = "switched and woken"
			}
			if !strings.Contains(logs, want) {
				t.Errorf("logs lack %q: %s", want, logs)
			}
		})
	}
}

// Switched off while a rollout runs, and on again after it: the agents that wait
// for it are still woken, once.
func TestRolloutIsFinishedAfterOffAndOn(t *testing.T) {
	_, s, hive, w, _ := tuesday(t0.Add(2 * time.Minute))
	ctx := context.Background()
	s.Pass(ctx)
	s.SetMode(ModeOff)
	hive.finished["rol_claude-work"] = true
	s.Pass(ctx)
	if len(hive.calls) != 1 || len(w.woken) != 0 {
		t.Fatalf("off: calls = %+v, woken = %v", hive.calls, w.woken)
	}
	for i := range hive.agents {
		hive.agents[i].Account = "claude-work"
	}
	s.SetMode(ModeOn)
	s.Pass(ctx)
	s.Pass(ctx)
	if len(hive.calls) != 1 || len(w.woken) != 2 {
		t.Fatalf("on again: calls = %+v, woken = %v", hive.calls, w.woken)
	}
}
