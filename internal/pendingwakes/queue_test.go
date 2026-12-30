// SPDX-License-Identifier: Apache-2.0
package pendingwakes

import (
	"context"
	"errors"
	"reflect"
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
	onCall   func() // runs during a wake call
}

func (f *fixture) WakeAgent(_ context.Context, req domain.WakeAgentRequest) (domain.WakeAgentResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, req)
	if f.onCall != nil {
		f.onCall()
	}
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
	f.wantNotice(t, "flow", "for 15m, so new workers start again")
	f.tick(time.Minute)
	f.want(t, "still retried, said once", 1, 3, 2, 1)
	f.q.RetryForRoom(context.Background())
	f.want(t, "still first in a queue pass", 1, 4, 2, 1)
	f.restart(t)
	f.want(t, "the hold does not come back", 1, 4, 2, 1)

	f.tick(DefaultMaxAge)
	f.want(t, "expired", 0, 4, 3, 1)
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

// The limit counts from the first refusal, however many follow, and there is no
// new hold until the wakes of the old one are gone.
func TestHoldLimitIsForAllAgents(t *testing.T) {
	f := newFixture(t)
	f.answer(domain.WakeStatusCapacityExceeded, nil)
	f.mention(t, "a", true)
	f.now = f.now.Add(14 * time.Minute)
	f.mention(t, "b", true)
	f.want(t, "both hold", 2, 2, 2, 0, "a", "b")

	f.now = f.now.Add(time.Minute)
	f.want(t, "at the limit, before the tick", 2, 2, 2, 0)
	f.tick(0)
	f.want(t, "ended for both, said once each", 2, 4, 4, 1)
	told := []string{f.notices[2].IdempotencyKey, f.notices[3].IdempotencyKey}
	if told[0] == told[1] || !strings.HasSuffix(told[0], "-hold-ended") || !strings.HasSuffix(told[1], "-hold-ended") {
		t.Fatalf("notices = %v", told)
	}

	f.mention(t, "c", true)
	f.restart(t)
	f.tick(time.Second)
	f.want(t, "no new hold for a later one", 3, 5, 5, 1)

	f.answer(domain.WakeStatusWaking, nil)
	f.mention(t, "a", false)
	f.mention(t, "b", false)
	f.answer(domain.WakeStatusCapacityExceeded, nil)
	f.mention(t, "d", true)
	f.want(t, "c is left of the old hold", 2, 8, 8, 1)

	f.answer(domain.WakeStatusWaking, nil)
	f.mention(t, "c", false)
	f.mention(t, "d", false)
	f.answer(domain.WakeStatusCapacityExceeded, nil)
	f.mention(t, "e", true)
	f.want(t, "all gone: a new hold", 1, 11, 11, 1, "e")
}

// A hold does not start over when the agent that began it is woken.
func TestHoldLimitOutlivesItsFirstAgent(t *testing.T) {
	f := newFixture(t)
	f.answer(domain.WakeStatusCapacityExceeded, nil)
	f.mention(t, "a", true)
	f.now = f.now.Add(14 * time.Minute)
	f.mention(t, "b", true)
	f.answer(domain.WakeStatusWaking, nil)
	f.mention(t, "a", false)
	f.want(t, "b holds on", 1, 3, 3, 1, "b")
	f.answer(domain.WakeStatusCapacityExceeded, nil)
	f.tick(time.Minute)
	f.want(t, "15m after a was refused", 1, 4, 4, 2)
}

// Queued starts are told even if the limit passed before the queue looked.
func TestReleaseAfterTheLimit(t *testing.T) {
	for _, s := range []domain.WakeStatus{domain.WakeStatusWaking, domain.WakeStatusNexusUnavailable} {
		f := newFixture(t)
		f.answer(domain.WakeStatusCapacityExceeded, nil)
		f.mention(t, "a", true)
		f.now = f.now.Add(DefaultMaxHold)
		f.answer(s, nil)
		f.q.RetryForRoom(context.Background())
		if f.released != 1 {
			t.Fatalf("%s: released %d times, want once", s, f.released)
		}
	}
}

func (f *fixture) pending(t *testing.T, agent string) domain.PendingWake {
	t.Helper()
	w, err := f.store.GetPendingWake(context.Background(), agent)
	if err != nil {
		t.Fatal(err)
	}
	return *w
}

// A try that a shutdown cuts off changes nothing: the wake still waits for room.
func TestShutdownDuringRetryKeepsTheOutcome(t *testing.T) {
	f := newFixture(t)
	f.answer(domain.WakeStatusCapacityExceeded, nil)
	f.mention(t, "a", true)
	before := f.pending(t, "a")

	ctx, cancel := context.WithCancel(context.Background())
	f.answer("", context.Canceled)
	f.onCall = cancel
	f.now = f.now.Add(time.Minute)
	f.q.Tick(ctx)
	f.q.Wait()
	f.want(t, "cut off", 1, 2, 1, 0, "a")
	if after := f.pending(t, "a"); after != before {
		t.Fatalf("changed:\n%+v\n%+v", before, after)
	}

	// A new mention that is cut off is noted, and keeps the outcome too.
	res, _ := f.q.WakeAgent(ctx, domain.WakeAgentRequest{AgentID: "a", Channel: "flow", Seq: 9})
	after := f.pending(t, "a")
	if !res.Pending || !after.RequestedAt.Equal(f.now) || !after.WaitsForRoom() || after.Failures != 0 {
		t.Fatalf("pending = %v, wake = %+v", res.Pending, after)
	}
}

// An unanswered try is a failure, unlike one that a shutdown cut off.
func TestTimeoutIsAFailure(t *testing.T) {
	f := newFixture(t)
	f.answer("", context.DeadlineExceeded)
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	_, _ = f.q.WakeAgent(ctx, domain.WakeAgentRequest{AgentID: "a", Channel: "flow", Seq: 1})
	if w := f.pending(t, "a"); w.Failures != 1 {
		t.Fatalf("wake = %+v", w)
	}
}

func TestWakeNoLongerNeededIsDropped(t *testing.T) {
	f := newFixture(t)
	needed, now, err := true, true, error(nil)
	f.q.SetNeeded(func(context.Context, string) (bool, bool, error) { return needed, now, err })
	work := func() {
		t.Helper()
		if res, _ := f.q.WakeAgent(context.Background(), domain.WakeAgentRequest{AgentID: "a", Reason: domain.WakeReasonWork}); !res.Pending {
			t.Fatal("not stored")
		}
	}
	f.answer(domain.WakeStatusCapacityExceeded, nil)
	work()
	f.tick(time.Minute)
	f.want(t, "needed", 1, 2, 0, 0, "a")

	now = false // Hive is switching the agent
	f.tick(time.Minute)
	f.q.RetryForRoom(context.Background())
	f.want(t, "deferred", 1, 2, 0, 0, "a")
	now, err = true, errors.New("database is locked")
	f.tick(time.Minute)
	f.want(t, "not known", 1, 2, 0, 0, "a")
	err = nil
	f.tick(0)
	f.want(t, "tried again", 1, 3, 0, 0, "a")

	needed = false
	f.tick(time.Second) // long before the next try
	f.want(t, "dropped", 0, 3, 0, 1)

	needed = true
	work()
	needed = false
	f.q.RetryForRoom(context.Background())
	f.want(t, "dropped by a queue pass", 0, 4, 0, 2)

	// A mention needs the agent whatever the schedules say.
	needed = true
	work()
	f.mention(t, "a", true)
	needed = false
	f.tick(time.Minute)
	f.want(t, "mentioned", 1, 7, 1, 2, "a")
}

type brokenReads struct{ domain.Store }

func (brokenReads) GetPendingWake(context.Context, string) (*domain.PendingWake, error) {
	return nil, errors.New("database is locked")
}

func TestUnreadableWakeIsNotReplaced(t *testing.T) {
	f := newFixture(t)
	f.answer(domain.WakeStatusCapacityExceeded, nil)
	f.mention(t, "a", true)
	before := f.pending(t, "a")
	f.q.cfg.Store = brokenReads{f.store}
	f.now = f.now.Add(time.Minute)
	f.mention(t, "a", true)
	if after := f.pending(t, "a"); after.ID != before.ID || !after.HoldSince.Equal(before.HoldSince) {
		t.Fatalf("replaced:\n%+v\n%+v", before, after)
	}
}

// Paused, the queue tries nothing and holds back no workers; its wakes stay and
// are tried when it goes on.
func TestPausedQueueKeepsItsWakes(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.answer(domain.WakeStatusCapacityExceeded, nil)
	f.mention(t, "a", true)
	f.want(t, "refused", 1, 1, 1, 0, "a")
	f.q.SetPaused(ctx, true)
	f.want(t, "paused", 1, 1, 1, 1)
	f.tick(5 * time.Minute)
	f.q.RetryForRoom(ctx)
	f.q.Wait()
	f.want(t, "tick while paused", 1, 1, 1, 1)
	f.answer(domain.WakeStatusWaking, nil)
	f.q.SetPaused(ctx, false)
	f.q.SetPaused(ctx, false)
	f.q.Wait()
	f.want(t, "resumed", 0, 2, 2, f.released)
}

func TestPausedQueueStillExpiresWakes(t *testing.T) {
	f := newFixture(t)
	f.answer(domain.WakeStatusCapacityExceeded, nil)
	f.mention(t, "a", true)
	f.q.SetPaused(context.Background(), true)
	f.tick(3 * time.Hour)
	if list, err := f.store.ListPendingWakes(context.Background()); err != nil || len(list) != 0 || len(f.calls) != 1 {
		t.Fatalf("pending %v, %v, %d calls", list, err, len(f.calls))
	}
}

func channelMessage(recheck func(context.Context) bool) domain.WakeAgentRequest {
	return domain.WakeAgentRequest{AgentID: "a", Reason: domain.WakeReasonChannelMessage, Channel: "home", Seq: 3, Recheck: recheck}
}

func TestRefusedChannelMessageIsNotStored(t *testing.T) {
	for _, err := range []error{nil, errors.New("down")} {
		f := newFixture(t)
		f.answer(domain.WakeStatusCapacityExceeded, err)
		if res, got := f.q.WakeAgent(t.Context(), channelMessage(nil)); res.Pending || !errors.Is(got, err) {
			t.Fatalf("res %+v, %v", res, got)
		}
		f.want(t, "refused", 0, 1, 0, 0)
		f.tick(time.Hour)
		f.want(t, "later", 0, 1, 0, 0)
	}
}

// A mention that waits goes on unchanged, and is settled by a post that starts
// the agent.
func TestChannelMessageDuringAWait(t *testing.T) {
	f := newFixture(t)
	f.answer(domain.WakeStatusCapacityExceeded, nil)
	f.mention(t, "a", true)
	before, _ := f.store.GetPendingWake(t.Context(), "a")
	f.now = f.now.Add(time.Second)
	if res, err := f.q.WakeAgent(t.Context(), channelMessage(nil)); err != nil || !res.Pending {
		t.Fatalf("res %+v, %v", res, err)
	}
	if after, _ := f.store.GetPendingWake(t.Context(), "a"); !reflect.DeepEqual(before, after) {
		t.Fatalf("the wait changed: %+v, was %+v", after, before)
	}
	f.answer(domain.WakeStatusWaking, nil)
	if res, err := f.q.WakeAgent(t.Context(), channelMessage(nil)); err != nil || res.Pending {
		t.Fatalf("res %+v, %v", res, err)
	}
	f.want(t, "woken", 0, 3, 2, 1)
}

// A request that waited for another try is checked again before the start.
func TestWaitingWakeIsRechecked(t *testing.T) {
	for _, holds := range []bool{true, false} {
		f := newFixture(t)
		f.answer(domain.WakeStatusWaking, nil)
		l := f.q.lockOf("a")
		l <- struct{}{}
		type answer struct {
			res domain.WakeAgentResult
			err error
		}
		done := make(chan answer)
		go func() {
			res, err := f.q.WakeAgent(context.Background(), channelMessage(func(context.Context) bool { return holds }))
			done <- answer{res, err}
		}()
		select {
		case a := <-done:
			t.Fatalf("did not wait: %+v", a)
		case <-time.After(50 * time.Millisecond):
		}
		<-l
		a := <-done
		if holds && (a.err != nil || len(f.calls) != 1) || !holds && (!errors.Is(a.err, domain.ErrWakeWithdrawn) || len(f.calls) != 0) {
			t.Errorf("holds %v: %+v after %d calls", holds, a, len(f.calls))
		}
		f.mention(t, "a", false) // the lock is free again
	}
}
