// SPDX-License-Identifier: Apache-2.0

// Package pushwake wakes the registered devices of people who have new
// notifications. What it works from are the stored notifications and how far
// each registration was woken, never an event in memory: the hub only makes it
// look sooner. So a wake is still due after a restart, and nobody has to be
// connected.
//
// A wake says nothing but that there may be something new, and stands for every
// pending notification up to the latest one when it was begun. The device reads
// them all with GET /v1/me/notifications.
package pushwake

import (
	"context"
	"errors"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/charmbracelet/log"
	"github.com/google/uuid"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/liveness"
	"github.com/Work-Fort/Flow/internal/notifications"
)

// Pending reports whether a notification is for one person and still waits for
// them.
type Pending func(ctx context.Context, n *domain.Notification) (bool, error)

// Store is what the dispatcher needs of domain.Store.
type Store interface {
	domain.PushStore
	ListNotifications(ctx context.Context, q domain.NotificationQuery) ([]*domain.Notification, error)
}

// Config wires a Dispatcher.
type Config struct {
	Store Store
	Hub   *notifications.Hub
	// Sender returns how to send with a transport, or nil when it is off.
	Sender func(domain.PushTransport) domain.PushSender
	// Eligible returns what decides for one person, with their rights at this
	// moment, or nil when they may not be woken at all.
	Eligible func(ctx context.Context, o domain.PushOwner) (Pending, error)
	Metrics  domain.MetricsRecorder
	Loops    *liveness.Loops
	Timing   Timing
}

// Timing has the waits of a Dispatcher; zero ones get their default.
type Timing struct {
	Poll       time.Duration // between two looks without an event
	Coalesce   time.Duration // from an event to the look
	Interval   time.Duration // between two wakes of one device
	Backoff    time.Duration // after the first failure; doubles
	MaxBackoff time.Duration
	Timeout    time.Duration // of one attempt
	Sweep      time.Duration // between removals of expired registrations
}

func (t Timing) withDefaults() Timing {
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	def(&t.Poll, 30*time.Second)
	def(&t.Coalesce, 500*time.Millisecond)
	def(&t.Interval, 3*time.Second)
	def(&t.Backoff, time.Second)
	def(&t.MaxBackoff, 5*time.Minute)
	def(&t.Timeout, 15*time.Second)
	def(&t.Sweep, time.Hour)
	return t
}

// firstSweepDelay is how long after the start the first sweep runs, unless Sweep
// is shorter.
const firstSweepDelay = 90 * time.Second

// parallel is how many attempts run at the same time.
const parallel = 16

// Dispatcher sends the wakes.
type Dispatcher struct {
	cfg   Config
	look  chan struct{} // there may be something to do
	slots chan struct{}
	wg    sync.WaitGroup

	mu   sync.Mutex
	busy map[key]bool
	// seen is the last notification that was found not to concern a
	// registration, so that it isn't looked at again.
	seen map[key]int64
}

type key struct{ issuer, subject, id string }

func keyOf(r domain.PushRegistration) key { return key{r.Owner.Issuer, r.Owner.Subject, r.ID} }

// New returns a Dispatcher; Run starts it.
func New(cfg Config) *Dispatcher {
	cfg.Timing = cfg.Timing.withDefaults()
	if cfg.Metrics == nil {
		cfg.Metrics = domain.NopMetrics{}
	}
	return &Dispatcher{cfg: cfg, look: make(chan struct{}, 1), slots: make(chan struct{}, parallel), busy: map[key]bool{}, seen: map[key]int64{}}
}

// Run sends wakes until ctx ends, and returns when none is being sent.
func (d *Dispatcher) Run(ctx context.Context) {
	t := d.cfg.Timing
	d.cfg.Loops.Add(liveness.PushWakes, t.Poll, liveness.DefaultGrace)
	defer d.wg.Wait()
	d.wg.Go(func() { d.listen(ctx) })
	poll := time.NewTicker(t.Poll)
	defer poll.Stop()
	// The first sweep waits: many loops write while the daemon starts. Nothing
	// depends on it, because expired registrations are never woken.
	swept := time.Now().Add(min(t.Sweep, firstSweepDelay) - t.Sweep)
	for {
		if now := time.Now(); now.Sub(swept) >= t.Sweep {
			swept = now
			if err := d.cfg.Store.PruneExpiredPushRegistrations(ctx, now); err != nil && ctx.Err() == nil {
				log.Warn("push: remove expired registrations", "err", err)
			}
		}
		if err := d.pass(ctx); err != nil && ctx.Err() == nil {
			log.Warn("push: look for devices to wake", "err", err)
		}
		d.cfg.Loops.Beat(liveness.PushWakes)
		select {
		case <-ctx.Done():
			return
		case <-poll.C:
		case <-d.look:
			if !sleep(ctx, t.Coalesce) {
				return
			}
			select { // what came meanwhile is covered too
			case <-d.look:
			default:
			}
		}
	}
}

func (d *Dispatcher) lookSoon() {
	select {
	case d.look <- struct{}{}:
	default:
	}
}

// listen looks as soon as a notification is stored. What it misses is found by
// the next poll.
func (d *Dispatcher) listen(ctx context.Context) {
	for ctx.Err() == nil {
		sub := d.cfg.Hub.Subscribe()
		for lost := false; !lost; {
			select {
			case <-ctx.Done():
				sub.Close()
				return
			case <-d.cfg.Hub.Done():
				return
			case <-sub.Lost():
				lost = true
			case n := <-sub.Events():
				if n.Kind == domain.NotificationKindNotification {
					d.lookSoon()
				}
			}
		}
		d.lookSoon()
	}
}

// pass starts a wake for every registration whose owner has a pending
// notification that it wasn't woken for.
func (d *Dispatcher) pass(ctx context.Context) error {
	targets, err := d.cfg.Store.ListPushTargets(ctx, time.Now())
	if err != nil {
		return err
	}
	from := d.idle(targets)
	if len(from) == 0 {
		return nil
	}
	oldest := int64(-1)
	for _, id := range from {
		if oldest < 0 || id < oldest {
			oldest = id
		}
	}
	rows, err := d.cfg.Store.ListNotifications(ctx, domain.NotificationQuery{AfterID: oldest, ActiveOnly: true})
	if err != nil {
		return err
	}
	for len(targets) > 0 { // they are ordered by owner
		o := targets[0].Owner
		n := slices.IndexFunc(targets, func(r domain.PushRegistration) bool {
			return r.Owner.Issuer != o.Issuer || r.Owner.Subject != o.Subject
		})
		if n < 0 {
			n = len(targets)
		}
		var owned []domain.PushRegistration
		owned, targets = targets[:n], targets[n:]
		var pending Pending
		known := map[int64]bool{} // the answer is the same for all of their devices
		for _, r := range owned {
			after, idle := from[keyOf(r)]
			if !idle || r.WakeKey == "" && (len(rows) == 0 || rows[len(rows)-1].ID <= after) {
				continue
			}
			if pending == nil {
				if pending, err = d.cfg.Eligible(ctx, r.Owner); err != nil {
					log.Warn("push: check who may be woken", "registration_id", r.ID, "err", err)
				}
				if err != nil || pending == nil {
					break
				}
			}
			if r.WakeKey != "" { // cut off by a restart
				d.start(ctx, r, r.WakeUpTo)
				continue
			}
			wanted, complete := false, true
			for _, n := range rows {
				if n.ID <= after {
					continue
				}
				ok, asked := known[n.ID]
				if !asked {
					if ok, err = pending(ctx, n); err != nil {
						log.Warn("push: check a notification", "notification_id", n.ID, "err", err)
						complete = false
						continue
					}
					known[n.ID] = ok
				}
				if wanted = ok; wanted {
					break
				}
			}
			switch latest := rows[len(rows)-1].ID; {
			case wanted:
				d.start(ctx, r, latest)
			case complete:
				d.mu.Lock()
				d.seen[keyOf(r)] = latest
				d.mu.Unlock()
			}
		}
	}
	return nil
}

// idle returns, for the targets with no wake under way, the last notification
// that was dealt with. It forgets registrations that are no target any more.
func (d *Dispatcher) idle(targets []domain.PushRegistration) map[key]int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	seen, out := make(map[key]int64, len(targets)), make(map[key]int64, len(targets))
	for _, r := range targets {
		k := keyOf(r)
		if id, ok := d.seen[k]; ok {
			seen[k] = id
		}
		if !d.busy[k] && d.cfg.Sender(r.Transport) != nil {
			out[k] = max(r.WokenID, seen[k])
		}
	}
	d.seen = seen
	return out
}

// start wakes a device in the background. Until the wake is over and Interval
// has passed the device isn't looked at again.
func (d *Dispatcher) start(ctx context.Context, r domain.PushRegistration, upTo int64) {
	k := keyOf(r)
	d.mu.Lock()
	d.busy[k] = true
	d.mu.Unlock()
	d.wg.Go(func() {
		d.deliver(ctx, r, upTo)
		sleep(ctx, d.cfg.Timing.Interval)
		d.mu.Lock()
		delete(d.busy, k)
		d.mu.Unlock()
		d.lookSoon()
	})
}

// deliver tries one wake until it is accepted, there is no use in trying, or
// nothing waits for the owner any more. Every attempt has the same key.
func (d *Dispatcher) deliver(ctx context.Context, r domain.PushRegistration, upTo int64) {
	st, t := d.cfg.Store, d.cfg.Timing
	if r.WakeKey == "" {
		if err := st.BeginPushWake(ctx, r, uuid.NewString(), upTo); err != nil {
			d.failed(ctx, "push: begin wake", r, err)
			return
		}
	}
	finish := func(r domain.PushRegistration) {
		if err := st.FinishPushWake(ctx, r, r.WakeKey); err != nil {
			// The next pass sends it again, with the same key.
			d.failed(ctx, "push: finish wake", r, err)
		}
	}
	for wait := t.Backoff; ; wait = min(2*wait, t.MaxBackoff) {
		// Read again every time: the owner may have signed out or lost their
		// rights, or the device may have a new grant.
		reg, err := st.GetPushTarget(ctx, r.Owner, r.ID, time.Now())
		if errors.Is(err, domain.ErrPushRegistrationNotFound) {
			return
		}
		if err == nil {
			if reg.WakeKey == "" {
				return // replaced meanwhile
			}
			var allowed, wanted bool
			allowed, wanted, err = d.wanted(ctx, *reg)
			switch {
			case err != nil:
			case !allowed:
				return // still due if they may be woken again
			case !wanted:
				finish(*reg)
				return
			default:
				err = d.send(ctx, *reg)
			}
		}
		switch {
		case ctx.Err() != nil:
			return
		case err == nil:
			finish(*reg)
			return
		case errors.Is(err, domain.ErrPushGone):
			removed, err := st.DeletePushGrant(ctx, *reg)
			log.Info("push: device is gone", "registration_id", reg.ID, "generation", reg.Generation, "removed", removed, "err", err)
			return
		case errors.Is(err, domain.ErrPushGrantRefused):
			d.failed(ctx, "push: grant refused, not using it any more", *reg, err)
			if err := st.SuspendPushGrant(ctx, *reg, time.Now()); err != nil {
				d.failed(ctx, "push: suspend grant", *reg, err)
			}
			return
		case errors.Is(err, domain.ErrPushRejected):
			d.failed(ctx, "push: wake rejected", *reg, err)
			finish(*reg)
			return
		}
		d.failed(ctx, "push: wake failed", r, err)
		pause := wait + rand.N(wait/2+1)
		if later := (*domain.PushRetryLaterError)(nil); errors.As(err, &later) {
			pause = max(pause, later.After)
		}
		if !sleep(ctx, pause) {
			return
		}
	}
}

// wanted reports whether r's owner may be woken, and whether something that the
// wake stands for still waits for them.
func (d *Dispatcher) wanted(ctx context.Context, r domain.PushRegistration) (allowed, wanted bool, err error) {
	pending, err := d.cfg.Eligible(ctx, r.Owner)
	if err != nil || pending == nil {
		return false, false, err
	}
	rows, err := d.cfg.Store.ListNotifications(ctx, domain.NotificationQuery{AfterID: r.WokenID, ActiveOnly: true})
	if err != nil {
		return true, false, err
	}
	for _, n := range rows {
		if n.ID > r.WakeUpTo {
			break
		}
		if ok, err := pending(ctx, n); err != nil || ok {
			return true, ok, err
		}
	}
	return true, false, nil
}

func (d *Dispatcher) send(ctx context.Context, r domain.PushRegistration) error {
	sender := d.cfg.Sender(r.Transport)
	if sender == nil {
		return domain.ErrPushRejected
	}
	select {
	case d.slots <- struct{}{}:
		defer func() { <-d.slots }()
	case <-ctx.Done():
		return ctx.Err()
	}
	ctx, cancel := context.WithTimeout(ctx, d.cfg.Timing.Timeout)
	defer cancel()
	return sender.Wake(ctx, r, r.WakeKey)
}

func (d *Dispatcher) failed(ctx context.Context, what string, r domain.PushRegistration, err error) {
	if ctx.Err() != nil {
		return
	}
	d.cfg.Metrics.NotificationFailed(domain.NotifyPush)
	log.Warn(what, "registration_id", r.ID, "generation", r.Generation, "err", err)
}

// sleep waits for d; false when ctx ended.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return ctx.Err() == nil
	case <-ctx.Done():
		return false
	}
}
