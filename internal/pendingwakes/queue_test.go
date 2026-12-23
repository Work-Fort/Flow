// SPDX-License-Identifier: Apache-2.0
package pendingwakes

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
)

type fixture struct {
	q     *Queue
	store domain.Store

	mu       sync.Mutex
	now      time.Time
	res      domain.WakeAgentResult
	err      error
	calls    []domain.WakeAgentRequest
	notices  []domain.ChatNotice
	chatErr  error
	released int
}

func (f *fixture) WakeAgent(_ context.Context, req domain.WakeAgentRequest) (domain.WakeAgentResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, req)
	return f.res, f.err
}

func (f *fixture) PostNotice(_ context.Context, n domain.ChatNotice) (*domain.ChatNoticeResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.notices = append(f.notices, n)
	return &domain.ChatNoticeResult{}, f.chatErr
}

func (f *fixture) clock() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	f := &fixture{store: store, now: time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)}
	f.restart(t)
	return f
}

// restart replaces the queue, keeping the store.
func (f *fixture) restart(t *testing.T) {
	t.Helper()
	q, err := New(Config{Store: f.store, Waker: f, Chat: f, DefaultChannel: "ops", Now: f.clock, OnRelease: func() { f.released++ }})
	if err != nil {
		t.Fatal(err)
	}
	f.q = q
}

func (f *fixture) answer(s domain.WakeStatus, err error) {
	f.res, f.err = domain.WakeAgentResult{Status: s, RetryAfter: time.Minute}, err
}

func (f *fixture) mention(t *testing.T, agent string, wantPending bool) {
	t.Helper()
	res, _ := f.q.WakeAgent(context.Background(), domain.WakeAgentRequest{AgentID: agent, Reason: domain.WakeReasonMention, Channel: "flow", Seq: 7, RequestedBy: "kaz"})
	if res.Pending != wantPending {
		t.Fatalf("pending = %v, want %v (%+v)", res.Pending, wantPending, res)
	}
}

func (f *fixture) tick(d time.Duration) {
	f.now = f.now.Add(d)
	f.q.Tick(context.Background())
	f.q.Wait()
}

func (f *fixture) want(t *testing.T, what string, pending, calls, notices, released int, holding ...string) {
	t.Helper()
	list, err := f.store.ListPendingWakes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := f.q.Holding(context.Background()); len(list) != pending || len(f.calls) != calls || len(f.notices) != notices || f.released != released || !slices.Equal(got, holding) {
		t.Fatalf("%s: pending %d calls %d notices %d released %d holding %v; want %d %d %d %d %v\n%+v", what,
			len(list), len(f.calls), len(f.notices), f.released, got, pending, calls, notices, released, holding, f.notices)
	}
}

func (f *fixture) wantNotice(t *testing.T, channel, text string) {
	t.Helper()
	n := f.notices[len(f.notices)-1]
	if n.Channel != channel || !strings.Contains(n.Content, text) || strings.Contains(n.Content, "@") || n.Mentions == nil || len(n.Mentions) != 0 || n.IdempotencyKey == "" {
		t.Fatalf("notice = %+v, want %q in %s", n, text, channel)
	}
}

func TestRoomWakeSurvivesRestartAndIsRetried(t *testing.T) {
	f := newFixture(t)
	f.answer(domain.WakeStatusCapacityExceeded, nil)
	f.mention(t, "a", true)
	f.want(t, "refused", 1, 1, 1, 0, "a")
	f.wantNotice(t, "flow", "Waking `a` for #flow#7: waiting for room")

	f.restart(t)
	f.tick(59 * time.Second)
	f.want(t, "before retry_after", 1, 1, 1, 0, "a")
	f.tick(time.Second)
	f.want(t, "at retry_after", 1, 2, 1, 0, "a")
	f.q.RetryForRoom(context.Background()) // not due, but a slot may be free
	f.want(t, "worker queue pass", 1, 3, 1, 0, "a")

	f.answer(domain.WakeStatusWaking, nil)
	f.q.RetryForRoom(context.Background())
	f.want(t, "woken", 0, 4, 2, 1)
	f.wantNotice(t, "flow", "`a` is waking up (#flow#7)")
	if r := f.calls[3]; r.AgentID != "a" || r.Reason != domain.WakeReasonMention || r.Channel != "flow" || r.Seq != 7 || r.RequestedBy != "kaz" {
		t.Fatalf("retried request = %+v", r)
	}
	f.tick(time.Hour)
	f.want(t, "settled", 0, 4, 2, 1)
}

func TestTransientFailureHoldsNobodyBack(t *testing.T) {
	for _, err := range []error{nil, errors.New("dial http://hive.internal: refused")} {
		f := newFixture(t)
		f.answer(domain.WakeStatusNexusUnavailable, err)
		f.mention(t, "a", true)
		f.want(t, "failed", 1, 1, 1, 0)
		if strings.Contains(f.notices[0].Content, "hive.internal") {
			t.Fatalf("notice names a host: %s", f.notices[0].Content)
		}
		f.q.RetryForRoom(context.Background())
		f.want(t, "worker queue pass", 1, 1, 1, 0)
		f.tick(5 * time.Second)
		f.tick(9 * time.Second) // the second wait is 10s
		f.want(t, "backing off", 1, 2, 1, 0)
		f.answer(domain.WakeStatusAlreadyRunning, nil)
		f.tick(time.Second)
		f.want(t, "running", 0, 3, 2, 0)
	}
}

func TestHoldEndsButWakeIsRetriedUntilTooOld(t *testing.T) {
	f := newFixture(t)
	f.answer(domain.WakeStatusCapacityExceeded, nil)
	f.mention(t, "a", true)
	f.tick(DefaultMaxHold)
	f.want(t, "hold ended", 1, 2, 2, 1)
	f.wantNotice(t, "flow", "after 15m, so new workers start again")
	f.tick(time.Minute)
	f.want(t, "still retried, said once", 1, 3, 2, 1)
	f.q.RetryForRoom(context.Background())
	f.want(t, "still first in a queue pass", 1, 4, 2, 1)
	f.restart(t)
	f.want(t, "the hold does not come back", 1, 4, 2, 1)

	f.tick(DefaultMaxAge)
	f.want(t, "expired", 0, 4, 3, 2)
	f.wantNotice(t, "flow", "could not wake `a` for #flow#7 within 2h (no room)")
}

func TestNewMentionExtendsTheWait(t *testing.T) {
	f := newFixture(t)
	f.answer(domain.WakeStatusCapacityExceeded, nil)
	f.mention(t, "a", true)
	f.now = f.now.Add(DefaultMaxAge - time.Minute)
	f.mention(t, "a", true)
	f.tick(2 * time.Minute)
	if list, _ := f.store.ListPendingWakes(context.Background()); len(list) != 1 {
		t.Fatal("a wake mentioned again expired")
	}
}

func TestFinalAnswersClearTheWake(t *testing.T) {
	for _, s := range []domain.WakeStatus{domain.WakeStatusHeld, domain.WakeStatusDisabled, domain.WakeStatusNotWakeable} {
		f := newFixture(t)
		f.answer(s, nil)
		f.mention(t, "a", false)
		f.want(t, "never waited", 0, 1, 0, 0)
		f.answer(domain.WakeStatusCapacityExceeded, nil)
		f.mention(t, "a", true)
		f.answer(s, nil)
		f.tick(time.Minute)
		f.want(t, string(s), 0, 3, 2, 1)
	}
}

func TestWorkWake(t *testing.T) {
	f := newFixture(t)
	f.answer(domain.WakeStatusCapacityExceeded, nil)
	wake := func(age time.Duration) domain.WakeAgentResult {
		res, _ := f.q.WakeAgent(context.Background(), domain.WakeAgentRequest{AgentID: "a", Reason: "work", RequestedAt: f.now.Add(-age)})
		return res
	}
	if !wake(time.Minute).Pending {
		t.Fatal("not stored")
	}
	f.want(t, "no channel to tell", 1, 1, 0, 0, "a")
	f.mention(t, "a", true) // now there is one
	f.want(t, "mentioned", 1, 2, 1, 0, "a")
	f.tick(DefaultMaxAge)
	f.want(t, "expired", 0, 2, 2, 1)
	// The schedules retry their own wakes for longer; that is no new wait.
	if wake(DefaultMaxAge).Pending {
		t.Fatal("an old wake holds back workers again")
	}
	f.want(t, "old wake", 0, 3, 2, 1)

	if !wake(0).Pending {
		t.Fatal("not stored")
	}
	f.tick(DefaultMaxAge)
	f.wantNotice(t, "ops", "could not wake `a` within 2h")
}

func TestFailedNoticeDoesNotStopTheWake(t *testing.T) {
	f := newFixture(t)
	f.chatErr = domain.ErrPermissionDenied
	f.answer(domain.WakeStatusCapacityExceeded, nil)
	f.mention(t, "a", true)
	f.answer(domain.WakeStatusWaking, nil)
	f.tick(time.Minute)
	f.want(t, "woken", 0, 2, 2, 1)
}

// A mention that arrives while Flow stops is not lost.
func TestCanceledCallIsStored(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	f.answer("", context.Canceled)
	cancel()
	// Either select case may win; without a running try both must be safe.
	for range 20 {
		_, _ = f.q.WakeAgent(ctx, domain.WakeAgentRequest{AgentID: "a", Channel: "flow", Seq: 1})
	}
	if list, _ := f.store.ListPendingWakes(context.Background()); len(list) != 1 {
		t.Fatalf("pending = %v", list)
	}
}

// One wake call per agent at a time: the second finds the first one's outcome.
func TestConcurrentWakesAreSerialized(t *testing.T) {
	f := newFixture(t)
	f.answer(domain.WakeStatusCapacityExceeded, nil)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() { defer wg.Done(); f.mention(t, "a", true) }()
	}
	wg.Wait()
	f.want(t, "burst", 1, 8, 1, 0, "a")
}
