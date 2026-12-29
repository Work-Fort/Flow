// SPDX-License-Identifier: Apache-2.0
package pushwake_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/notifications"
	"github.com/Work-Fort/Flow/internal/pushwake"
)

type sent struct {
	id, key string
}

// env runs a Dispatcher over a real store. Everyone may see everything that
// names them, unless they are blocked.
type env struct {
	t     *testing.T
	store domain.Store
	hub   *notifications.Hub
	wakes chan sent

	mu      sync.Mutex
	answer  func(r domain.PushRegistration, attempt int) error
	tries   map[string]int
	blocked bool
	stop    func()
}

func newEnv(t *testing.T) *env {
	t.Helper()
	store, err := sqlite.Open(filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	e := &env{t: t, store: store, hub: notifications.NewHub(), wakes: make(chan sent, 64), tries: map[string]int{}, stop: func() {}}
	t.Cleanup(func() { e.stop() })
	return e
}

// Wake implements domain.PushSender.
func (e *env) Wake(_ context.Context, r domain.PushRegistration, key string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.wakes <- sent{r.ID, key}
	e.tries[r.ID]++
	if e.answer == nil {
		return nil
	}
	return e.answer(r, e.tries[r.ID])
}

func (e *env) set(f func()) { e.mu.Lock(); defer e.mu.Unlock(); f() }

func (e *env) start() {
	d := pushwake.New(pushwake.Config{
		Store: e.store, Hub: e.hub,
		Sender: func(domain.PushTransport) domain.PushSender { return e },
		Eligible: func(_ context.Context, o domain.PushOwner) (pushwake.Pending, error) {
			e.mu.Lock()
			defer e.mu.Unlock()
			if e.blocked {
				return nil, nil
			}
			return func(_ context.Context, n *domain.Notification) (bool, error) {
				return n.RecipientPrincipal == o.Subject, nil
			}, nil
		},
		Timing: pushwake.Timing{Poll: 20 * time.Millisecond, Coalesce: 5 * time.Millisecond, Interval: 5 * time.Millisecond, Backoff: 5 * time.Millisecond, MaxBackoff: 20 * time.Millisecond},
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); d.Run(ctx) }()
	e.stop = func() { cancel(); <-done; e.stop = func() {} }
}

func (e *env) register(who, id string) domain.PushRegistration {
	e.t.Helper()
	exp := time.Now().Add(time.Hour)
	r, err := e.store.SavePushRegistration(context.Background(), domain.PushRegistration{Owner: domain.PushOwner{Issuer: "i", Subject: who}, ID: id,
		Generation: 1, Transport: domain.PushTransportRelay, Target: domain.Secret("tok-" + id), ExpiresAt: &exp}, time.Now())
	if err != nil {
		e.t.Fatal(err)
	}
	return *r
}

func (e *env) add(who, item string) int64 {
	e.t.Helper()
	n := &domain.Notification{Kind: domain.NotificationKindNotification, RecipientPrincipal: who, WorkItemID: item, Channel: item}
	if err := e.store.CreateNotification(context.Background(), n); err != nil {
		e.t.Fatal(err)
	}
	return n.ID
}

func (e *env) next() sent {
	e.t.Helper()
	select {
	case w := <-e.wakes:
		return w
	case <-time.After(5 * time.Second):
		e.t.Fatal("no wake")
		return sent{}
	}
}

func (e *env) none() {
	e.t.Helper()
	select {
	case w := <-e.wakes:
		e.t.Fatalf("unexpected wake %v", w)
	case <-time.After(150 * time.Millisecond):
	}
}

func (e *env) target(who, id string) *domain.PushRegistration {
	r, err := e.store.GetPushTarget(context.Background(), domain.PushOwner{Issuer: "i", Subject: who}, id, time.Now())
	if err != nil {
		return nil
	}
	return r
}

func (e *env) eventually(what string, ok func() bool) {
	e.t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			e.t.Fatal("never: " + what)
		}
	}
}

// Rows alone cause a wake: nothing is published here and nobody is connected.
// Several of them share one.
func TestWakesFromStoredRows(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.add("ann", "wi_before") // older than the registration
	e.register("ann", "a1")
	e.register("ann", "a2")
	e.register("bob", "b1")
	e.add("ann", "wi_1")
	last := e.add("ann", "wi_2")
	e.start()
	got := map[string]bool{e.next().id: true, e.next().id: true}
	if !got["a1"] || !got["a2"] {
		t.Fatalf("woke %v", got)
	}
	e.none()
	if r := e.target("ann", "a1"); r.WokenID != last || r.WakeKey != "" {
		t.Fatalf("after the wake: %+v", r)
	}
	e.add("bob", "wi_3")
	if w := e.next(); w.id != "b1" {
		t.Fatalf("woke %v", w)
	}
	e.none()
}

// A retry has the same key, also after a restart, and what came after the wake
// was begun gets another one: the relay drops a key that it already had.
func TestRetryKeepsKeyAndLosesNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.answer = func(domain.PushRegistration, int) error { return errors.New("status 503") }
	e.register("ann", "a1")
	first := e.add("ann", "wi_1")
	e.start()
	w1 := e.next()
	later := e.add("ann", "wi_2")
	if w := e.next(); w != w1 || w.key == "" {
		t.Fatalf("retry %v after %v", w, w1)
	}
	e.stop()
	if r := e.target("ann", "a1"); r.WakeKey != w1.key || r.WakeUpTo != first {
		t.Fatalf("stored wake: %+v", r)
	}
	for len(e.wakes) > 0 {
		<-e.wakes
	}
	e.answer = nil
	e.start()
	if w := e.next(); w != w1 {
		t.Fatalf("after a restart %v, want %v", w, w1)
	}
	if w := e.next(); w.key == w1.key {
		t.Fatal("the later notification has no wake of its own")
	}
	e.none()
	if r := e.target("ann", "a1"); r.WokenID != later {
		t.Fatalf("woken up to %d, want %d", r.WokenID, later)
	}
}

func TestAnswers(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		err     error
		listed  bool
		usable  bool
		retried bool
	}{
		"gone":       {err: domain.ErrPushGone},
		"refused":    {err: domain.ErrPushGrantRefused, listed: true},
		"rejected":   {err: domain.ErrPushRejected, listed: true, usable: true},
		"rate limit": {err: &domain.PushRetryLaterError{Status: 429, After: 30 * time.Millisecond}, listed: true, usable: true, retried: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.answer = func(r domain.PushRegistration, attempt int) error {
				if r.ID == "a1" && attempt == 1 {
					return c.err
				}
				return nil
			}
			e.register("ann", "a1")
			e.register("ann", "a2") // never affected
			e.add("ann", "wi_1")
			e.start()
			n := map[string]int{e.next().id: 1}
			n[e.next().id]++
			if c.retried {
				n[e.next().id]++
			}
			if want := map[bool]int{false: 1, true: 2}[c.retried]; n["a1"] != want || n["a2"] != 1 {
				t.Fatalf("wakes %v", n)
			}
			e.none()
			e.add("ann", "wi_2")
			woken := map[string]bool{e.next().id: true}
			if c.usable {
				woken[e.next().id] = true
			}
			e.none()
			if !woken["a2"] || woken["a1"] != c.usable {
				t.Fatalf("later woke %v", woken)
			}
			list, err := e.store.ListPushRegistrations(context.Background(), domain.PushOwner{Issuer: "i", Subject: "ann"}, time.Now())
			if err != nil || (len(list) == 2) != c.listed {
				t.Fatalf("%d registrations left, %v", len(list), err)
			}
		})
	}
}

// An answer for a grant that was replaced meanwhile doesn't touch the new one.
func TestLateGoneKeepsNewGeneration(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	r := e.register("ann", "a1")
	e.answer = func(domain.PushRegistration, int) error {
		r.Generation, r.Target = 2, "tok-new"
		if _, err := e.store.SavePushRegistration(context.Background(), r, time.Now()); err != nil {
			t.Error(err)
		}
		e.answer = nil
		return domain.ErrPushGone
	}
	e.add("ann", "wi_1")
	e.start()
	e.next()
	e.next() // with the new grant
	if got := e.target("ann", "a1"); got == nil || got.Generation != 2 {
		t.Fatalf("new grant: %+v", got)
	}
}

// Nobody is woken for what is done, nor while they are blocked.
func TestRechecksBeforeEveryAttempt(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.answer = func(domain.PushRegistration, int) error { return errors.New("status 500") }
	e.register("ann", "a1")
	e.add("ann", "wi_1")
	e.start()
	e.next()
	if _, err := e.store.DismissNotifications(context.Background(), domain.NotificationDismissFilter{WorkItemID: "wi_1"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	e.eventually("the wake is withdrawn", func() bool { return e.target("ann", "a1").WakeKey == "" })
	for len(e.wakes) > 0 {
		<-e.wakes
	}
	e.none()

	e.set(func() { e.blocked, e.answer = true, nil })
	e.add("ann", "wi_2")
	e.none()
	e.set(func() { e.blocked = false })
	e.next()
	e.none()
}
