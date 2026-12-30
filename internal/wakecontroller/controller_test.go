// SPDX-License-Identifier: Apache-2.0
package wakecontroller

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// clock is a manual clock.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *clock { return &clock{now: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type wakeCall struct {
	req     domain.WakeAgentRequest
	release chan struct{}
}

// fakeWaker answers with res/err; with block set, each call waits for its
// release channel.
type fakeWaker struct {
	mu    sync.Mutex
	res   domain.WakeAgentResult
	err   error
	block bool
	calls []*wakeCall
	got   chan *wakeCall
}

func newWaker(res domain.WakeAgentResult) *fakeWaker {
	return &fakeWaker{res: res, got: make(chan *wakeCall, 100)}
}

func (w *fakeWaker) WakeAgent(ctx context.Context, req domain.WakeAgentRequest) (domain.WakeAgentResult, error) {
	call := &wakeCall{req: req, release: make(chan struct{})}
	w.mu.Lock()
	w.calls = append(w.calls, call)
	block, res, err := w.block, w.res, w.err
	w.mu.Unlock()
	w.got <- call
	if block {
		select {
		case <-call.release:
		case <-ctx.Done():
			return domain.WakeAgentResult{}, ctx.Err()
		}
	}
	return res, err
}

func (w *fakeWaker) set(res domain.WakeAgentResult, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.res, w.err = res, err
}

func (w *fakeWaker) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.calls)
}

type reaction struct {
	channel string
	seq     int64
	emoji   string
}

type fakeChat struct {
	mu        sync.Mutex
	reactions []reaction
	notices   []domain.ChatNotice
	reactErr  error
}

func (c *fakeChat) AddReaction(_ context.Context, channel string, seq int64, emoji string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reactions = append(c.reactions, reaction{channel, seq, emoji})
	return c.reactErr
}

func (c *fakeChat) PostNotice(_ context.Context, n domain.ChatNotice) (*domain.ChatNoticeResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.notices = append(c.notices, n)
	return &domain.ChatNoticeResult{MessageID: 1}, nil
}

func (c *fakeChat) snapshot() ([]reaction, []domain.ChatNotice) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]reaction{}, c.reactions...), append([]domain.ChatNotice{}, c.notices...)
}

// eligible answers that every event still holds.
type eligible struct{}

func (eligible) CheckWakeTarget(context.Context, domain.WakeEvent) (bool, error) { return true, nil }

type nopStream struct{ eligible }

func (nopStream) StreamWakeEvents(ctx context.Context, _ func(domain.WakeEvent) error) error {
	<-ctx.Done()
	return ctx.Err()
}

func newTestController(t *testing.T, w *fakeWaker, chat *fakeChat, clk *clock, mutate func(*Config)) *Controller {
	t.Helper()
	cfg := Config{Stream: nopStream{}, Waker: w, Chat: chat, Now: clk.Now,
		RunsWorkers:     func(context.Context, string) (bool, error) { return false, nil },
		PersistentAgent: func(_ context.Context, target string) (string, error) { return target, nil }}
	if mutate != nil {
		mutate(&cfg)
	}
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func mention(target string, seq int64) domain.WakeEvent {
	return domain.WakeEvent{Event: "offline_mention", Target: target, TargetType: "agent", Channel: "flow", Seq: seq, MessageID: 100 + seq, From: "kaz"}
}

// handle delivers ev and waits for every wake it started.
func handle(c *Controller, ev domain.WakeEvent) {
	c.Handle(context.Background(), ev)
	c.WaitInflight()
}

func TestNewRequiresStreamAndWaker(t *testing.T) {
	if _, err := New(Config{Waker: newWaker(domain.WakeAgentResult{})}); err == nil {
		t.Error("no stream accepted")
	}
	if _, err := New(Config{Stream: nopStream{}}); err == nil {
		t.Error("no waker accepted")
	}
}

func TestWakingReactsAndCoolsDown(t *testing.T) {
	clk, chat := newClock(), &fakeChat{}
	w := newWaker(domain.WakeAgentResult{Status: domain.WakeStatusWaking, NexusVMID: "vm1"})
	c := newTestController(t, w, chat, clk, nil)

	handle(c, mention("agent-a", 1))
	if w.count() != 1 {
		t.Fatalf("calls = %d", w.count())
	}
	req := w.calls[0].req
	if req.AgentID != "agent-a" || req.Reason != domain.WakeReasonMention || req.Channel != "flow" || req.MessageID != 101 || req.RequestedBy != "kaz" {
		t.Fatalf("request = %+v", req)
	}
	// Within the cooldown: no new wake, but the mention still gets ⏳.
	clk.Advance(DefaultCooldown - time.Second)
	handle(c, mention("agent-a", 2))
	if w.count() != 1 {
		t.Fatalf("wake during cooldown: calls = %d", w.count())
	}
	// Another target is independent.
	handle(c, mention("agent-b", 3))
	clk.Advance(2 * time.Second)
	handle(c, mention("agent-a", 4))
	if w.count() != 3 {
		t.Fatalf("calls = %d, want 3", w.count())
	}
	reactions, notices := chat.snapshot()
	if len(notices) != 0 {
		t.Fatalf("notices = %+v", notices)
	}
	want := []reaction{{"flow", 1, "⏳"}, {"flow", 2, "⏳"}, {"flow", 3, "⏳"}, {"flow", 4, "⏳"}}
	if fmt.Sprint(reactions) != fmt.Sprint(want) {
		t.Fatalf("reactions = %v", reactions)
	}
}

func TestConfiguredCooldown(t *testing.T) {
	clk := newClock()
	w := newWaker(domain.WakeAgentResult{Status: domain.WakeStatusWaking})
	c := newTestController(t, w, &fakeChat{}, clk, func(cfg *Config) { cfg.Cooldown = 5 * time.Second })
	handle(c, mention("a", 1))
	clk.Advance(6 * time.Second)
	handle(c, mention("a", 2))
	if w.count() != 2 {
		t.Fatalf("calls = %d", w.count())
	}
}

func TestSingleFlightCoalesces(t *testing.T) {
	clk, chat := newClock(), &fakeChat{}
	w := newWaker(domain.WakeAgentResult{Status: domain.WakeStatusWaking})
	w.block = true
	c := newTestController(t, w, chat, clk, nil)

	c.Handle(context.Background(), mention("a", 1))
	call := <-w.got
	for seq := int64(2); seq <= 5; seq++ {
		c.Handle(context.Background(), mention("a", seq))
	}
	if w.count() != 1 {
		t.Fatalf("calls = %d while in flight", w.count())
	}
	close(call.release)
	c.WaitInflight()
	if w.count() != 1 {
		t.Fatalf("calls = %d", w.count())
	}
	reactions, _ := chat.snapshot()
	if len(reactions) != 5 { // 4 coalesced + the wake itself
		t.Fatalf("reactions = %v", reactions)
	}
}

func TestAlreadyRunningIsQuiet(t *testing.T) {
	clk, chat := newClock(), &fakeChat{}
	w := newWaker(domain.WakeAgentResult{Status: domain.WakeStatusAlreadyRunning})
	c := newTestController(t, w, chat, clk, nil)
	handle(c, mention("a", 1))
	handle(c, mention("a", 2))
	reactions, notices := chat.snapshot()
	if w.count() != 1 || len(reactions) != 0 || len(notices) != 0 {
		t.Fatalf("calls %d reactions %v notices %v", w.count(), reactions, notices)
	}
}

func TestSilentSkips(t *testing.T) {
	for _, status := range []domain.WakeStatus{domain.WakeStatusDisabled, domain.WakeStatusNotWakeable, domain.WakeStatusHeld} {
		clk, chat := newClock(), &fakeChat{}
		w := newWaker(domain.WakeAgentResult{Status: status, Error: "nope"})
		c := newTestController(t, w, chat, clk, nil)
		handle(c, mention("a", 1))
		clk.Advance(DefaultNegativeCooldown - time.Second)
		handle(c, mention("a", 2))
		if w.count() != 1 {
			t.Errorf("%s: calls = %d during negative cooldown", status, w.count())
		}
		clk.Advance(2 * time.Second)
		handle(c, mention("a", 3))
		reactions, notices := chat.snapshot()
		if w.count() != 2 || len(reactions) != 0 || len(notices) != 0 {
			t.Errorf("%s: calls %d reactions %v notices %v", status, w.count(), reactions, notices)
		}
	}
}

func TestCrashLoopBackoff(t *testing.T) {
	clk, chat := newClock(), &fakeChat{}
	w := newWaker(domain.WakeAgentResult{Status: domain.WakeStatusNexusUnavailable})
	c := newTestController(t, w, chat, clk, func(cfg *Config) { cfg.FailureMax = 20 * time.Second })

	// Backoffs: 5s, 10s, 20s, 20s (capped).
	for i, delay := range []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 20 * time.Second} {
		before := w.count()
		handle(c, mention("a", int64(i*10+1)))
		if w.count() != before+1 {
			t.Fatalf("step %d: no wake", i)
		}
		clk.Advance(delay - time.Second)
		handle(c, mention("a", int64(i*10+2)))
		if w.count() != before+1 {
			t.Fatalf("step %d: wake within backoff %s", i, delay)
		}
		clk.Advance(time.Second)
	}
	// Success resets the backoff.
	w.set(domain.WakeAgentResult{Status: domain.WakeStatusWaking}, nil)
	handle(c, mention("a", 100))
	clk.Advance(DefaultCooldown)
	w.set(domain.WakeAgentResult{Status: domain.WakeStatusLocked}, nil)
	handle(c, mention("a", 101))
	n := w.count()
	clk.Advance(DefaultFailureMin)
	handle(c, mention("a", 102))
	if w.count() != n+1 {
		t.Fatal("backoff not reset by success")
	}

	// Notices are throttled per target and channel.
	_, notices := chat.snapshot()
	if len(notices) != 1 {
		t.Fatalf("notices = %d, want 1 (throttled)", len(notices))
	}
	n0 := notices[0]
	if n0.Channel != "flow" || len(n0.Mentions) != 0 || n0.Mentions == nil ||
		!strings.Contains(n0.Content, "#flow#1") || !strings.Contains(n0.Content, "nexus unavailable") || strings.Contains(n0.Content, "@") {
		t.Fatalf("notice = %+v", n0)
	}
	clk.Advance(DefaultNoticeInterval)
	handle(c, mention("a", 200))
	if _, notices = chat.snapshot(); len(notices) != 2 {
		t.Fatalf("notices = %d after the interval", len(notices))
	}
}

func TestTransportErrorBacksOffAndNotices(t *testing.T) {
	clk, chat := newClock(), &fakeChat{}
	w := newWaker(domain.WakeAgentResult{})
	w.set(domain.WakeAgentResult{}, fmt.Errorf("%w: boom", domain.ErrRuntimeUnavailable))
	c := newTestController(t, w, chat, clk, nil)
	handle(c, mention("a", 1))
	handle(c, mention("a", 2))
	_, notices := chat.snapshot()
	if w.count() != 1 || len(notices) != 1 || !strings.Contains(notices[0].Content, "#flow#1") {
		t.Fatalf("calls %d notices %+v", w.count(), notices)
	}
	// Other channels get their own notice.
	clk.Advance(DefaultFailureMax)
	ev := mention("a", 3)
	ev.Channel = "general"
	handle(c, ev)
	if _, notices = chat.snapshot(); len(notices) != 2 || notices[1].Channel != "general" {
		t.Fatalf("notices = %+v", notices)
	}
}

func TestCapacityExceededHonorsRetryAfter(t *testing.T) {
	for _, tc := range []struct{ retryAfter, want time.Duration }{
		{42 * time.Second, 42 * time.Second},
		{0, DefaultRetryAfterMin},
		{time.Second, DefaultRetryAfterMin},
		{time.Hour, DefaultRetryAfterMax},
	} {
		clk, chat := newClock(), &fakeChat{}
		w := newWaker(domain.WakeAgentResult{Status: domain.WakeStatusCapacityExceeded, RetryAfter: tc.retryAfter})
		c := newTestController(t, w, chat, clk, nil)
		handle(c, mention("a", 1))
		clk.Advance(tc.want - time.Second)
		handle(c, mention("a", 2))
		if w.count() != 1 {
			t.Errorf("retry_after %s: wake before %s", tc.retryAfter, tc.want)
		}
		clk.Advance(time.Second)
		handle(c, mention("a", 3))
		if w.count() != 2 {
			t.Errorf("retry_after %s: no wake after %s", tc.retryAfter, tc.want)
		}
		_, notices := chat.snapshot()
		if len(notices) == 0 || !strings.Contains(notices[0].Content, tc.want.String()) || !strings.Contains(notices[0].Content, "#flow#1") {
			t.Errorf("retry_after %s: notices %+v", tc.retryAfter, notices)
		}
	}
}

func TestTargetFiltering(t *testing.T) {
	clk := newClock()
	w := newWaker(domain.WakeAgentResult{Status: domain.WakeStatusWaking})
	c := newTestController(t, w, &fakeChat{}, clk, nil)
	user := mention("kaz", 1)
	user.TargetType = "user"
	untyped := mention("agent-x", 3)
	untyped.TargetType = ""
	for _, ev := range []domain.WakeEvent{mention("", 1), mention("  ", 1), user, mention("worker-wi-abc12345", 2)} {
		handle(c, ev)
	}
	if w.count() != 0 {
		t.Fatalf("skipped targets woken: %d", w.count())
	}
	handle(c, untyped)
	if w.count() != 1 {
		t.Fatal("target without a type must be woken")
	}
}

type fakeRestarter struct {
	mu  sync.Mutex
	got []domain.WakeEvent
}

func (r *fakeRestarter) RestartWorker(_ context.Context, ev domain.WakeEvent) (domain.WakeAgentResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, ev)
	return domain.WakeAgentResult{Status: domain.WakeStatusWaking}, nil
}

func TestWorkerRestarterHook(t *testing.T) {
	clk, chat := newClock(), &fakeChat{}
	w := newWaker(domain.WakeAgentResult{Status: domain.WakeStatusWaking})
	r := &fakeRestarter{}
	c := newTestController(t, w, chat, clk, func(cfg *Config) { cfg.Restarter = r })
	handle(c, mention("worker-wi-abc12345", 1))
	handle(c, mention("worker-wi-abc12345", 2)) // cooling down
	if w.count() != 0 || len(r.got) != 1 || r.got[0].Target != "worker-wi-abc12345" {
		t.Fatalf("waker %d restarter %+v", w.count(), r.got)
	}
}

func TestReactionFailureDoesNotFailWake(t *testing.T) {
	clk, chat := newClock(), &fakeChat{reactErr: errors.New("no access")}
	w := newWaker(domain.WakeAgentResult{Status: domain.WakeStatusWaking})
	c := newTestController(t, w, chat, clk, nil)
	handle(c, mention("a", 1))
	handle(c, mention("a", 2))
	if w.count() != 1 {
		t.Fatalf("calls = %d", w.count())
	}
}

// scriptStream plays one session per call: events, then the error.
type scriptStream struct {
	eligible
	mu       sync.Mutex
	sessions []session
	calls    int
	done     chan struct{}
}

type session struct {
	events []domain.WakeEvent
	err    error
}

func (s *scriptStream) StreamWakeEvents(ctx context.Context, onEvent func(domain.WakeEvent) error) error {
	s.mu.Lock()
	i := s.calls
	s.calls++
	s.mu.Unlock()
	if i >= len(s.sessions) {
		close(s.done)
		<-ctx.Done()
		return ctx.Err()
	}
	for _, ev := range s.sessions[i].events {
		if err := onEvent(ev); err != nil {
			return err
		}
	}
	return s.sessions[i].err
}

func TestRunReconnectsWithBackoff(t *testing.T) {
	denied := fmt.Errorf("%w: HTTP 403", domain.ErrPermissionDenied)
	stream := &scriptStream{done: make(chan struct{}), sessions: []session{
		{err: io.EOF},
		{err: io.EOF},
		{err: io.EOF},
		{events: []domain.WakeEvent{mention("a", 1)}, err: io.EOF},
		{err: denied},
		{err: io.EOF},
	}}
	clk := newClock()
	w := newWaker(domain.WakeAgentResult{Status: domain.WakeStatusWaking})
	var mu sync.Mutex
	var sleeps []time.Duration
	c := newTestController(t, w, &fakeChat{}, clk, func(cfg *Config) {
		cfg.Stream = stream
		cfg.ReconnectMax = 4 * time.Second
		cfg.Sleep = func(ctx context.Context, d time.Duration) error {
			mu.Lock()
			sleeps = append(sleeps, d)
			mu.Unlock()
			return ctx.Err()
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan struct{})
	go func() { c.Run(ctx); close(finished) }()
	select {
	case <-stream.done:
	case <-time.After(5 * time.Second):
		t.Fatal("stream not reconnected")
	}
	cancel()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return on cancel")
	}
	if w.count() != 1 {
		t.Fatalf("wakes = %d", w.count())
	}
	// Bounds of each wait: jitter takes d/2..d of the backoff.
	bounds := [][2]time.Duration{
		{500 * time.Millisecond, time.Second}, // 1s
		{time.Second, 2 * time.Second},        // 2s
		{2 * time.Second, 4 * time.Second},    // 4s (cap)
		{500 * time.Millisecond, time.Second}, // reset after events
		{DefaultDeniedBackoff, DefaultDeniedBackoff},
		{2 * time.Second, 4 * time.Second}, // 4s (backoff kept doubling, capped)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sleeps) != len(bounds) {
		t.Fatalf("sleeps = %v", sleeps)
	}
	for i, b := range bounds {
		if sleeps[i] < b[0] || sleeps[i] > b[1] {
			t.Errorf("sleep %d = %s, want %s..%s", i, sleeps[i], b[0], b[1])
		}
	}
}

func TestRunStopsOnCancelDuringSleep(t *testing.T) {
	stream := &scriptStream{done: make(chan struct{}), sessions: []session{{err: io.EOF}}}
	c := newTestController(t, newWaker(domain.WakeAgentResult{}), &fakeChat{}, newClock(), func(cfg *Config) {
		cfg.Stream = stream
		cfg.ReconnectMin = time.Hour
		cfg.ReconnectMax = time.Hour
	})
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan struct{})
	go func() { c.Run(ctx); close(finished) }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return on cancel")
	}
}

func TestRunWaitsForInflightWakes(t *testing.T) {
	w := newWaker(domain.WakeAgentResult{Status: domain.WakeStatusWaking})
	w.block = true
	stream := &scriptStream{done: make(chan struct{}), sessions: []session{{events: []domain.WakeEvent{mention("a", 1)}, err: io.EOF}}}
	c := newTestController(t, w, &fakeChat{}, newClock(), func(cfg *Config) { cfg.Stream = stream })
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan struct{})
	go func() { c.Run(ctx); close(finished) }()
	<-w.got
	<-stream.done
	cancel() // the blocked wake sees ctx end
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
	}
}

// A waker that keeps the wake posts its own notices; the mention gets ⏳, and a
// new mention may soon try again.
func TestPendingWakeReactsWithoutNotice(t *testing.T) {
	for _, err := range []error{nil, errors.New("no answer")} {
		clk, chat := newClock(), &fakeChat{}
		w := newWaker(domain.WakeAgentResult{})
		w.set(domain.WakeAgentResult{Status: domain.WakeStatusCapacityExceeded, RetryAfter: time.Hour, Pending: true}, err)
		c := newTestController(t, w, chat, clk, nil)
		handle(c, mention("a", 1))
		handle(c, mention("a", 2)) // part of a burst
		if w.count() != 1 {
			t.Fatalf("calls = %d", w.count())
		}
		clk.Advance(DefaultFailureMin)
		handle(c, mention("a", 3))
		reactions, notices := chat.snapshot()
		if w.count() != 2 || len(reactions) != 3 || len(notices) != 0 {
			t.Fatalf("calls %d reactions %v notices %v", w.count(), reactions, notices)
		}
	}
}
