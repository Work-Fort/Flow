// SPDX-License-Identifier: Apache-2.0

// Package wakecontroller wakes persistent agents when someone mentions them
// while they are offline, or when a person posts in a channel whose posts are to
// wake them. It follows Sharkfin's wake event stream and asks an AgentWaker (Hive
// in cluster mode, the local container engine in local mode) to start the agent.
// The agent reads the message from Sharkfin itself.
//
// It is deliberately separate from the ephemeral worker launcher (work-item
// workers) and from internal/schedules (timed wakes).
package wakecontroller

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/background"
	"github.com/Work-Fort/Flow/internal/domain"
)

// Defaults of Config.
const (
	DefaultCooldown         = 30 * time.Second
	DefaultReconnectMin     = time.Second
	DefaultReconnectMax     = 30 * time.Second
	DefaultDeniedBackoff    = 30 * time.Second
	DefaultFailureMin       = 5 * time.Second
	DefaultFailureMax       = 5 * time.Minute
	DefaultNegativeCooldown = 30 * time.Second
	DefaultRetryAfterMin    = 5 * time.Second
	DefaultRetryAfterMax    = 5 * time.Minute
	DefaultNoticeInterval   = 5 * time.Minute
	DefaultWakeTimeout      = 30 * time.Second
)

// WaitingEmoji is the reaction on a message whose agent is being woken.
const WaitingEmoji = "⏳"

// workerTargetPrefix starts the Sharkfin identities of ephemeral work-item
// workers, which are not persistent agents.
const workerTargetPrefix = domain.ClusterWorkerPrincipalPrefix

// maxSeen is how many handled messages the controller remembers, to act once
// per message and target.
const maxSeen = 4096

// EventStream follows Sharkfin's wake events (sharkfin.Adapter).
type EventStream interface {
	StreamWakeEvents(ctx context.Context, onEvent func(domain.WakeEvent) error) error
	// CheckWakeTarget reports whether ev, a channel message, may still start
	// its target.
	CheckWakeTarget(ctx context.Context, ev domain.WakeEvent) (bool, error)
}

// Chat gives feedback in the channel of a message (sharkfin.Adapter).
type Chat interface {
	AddReaction(ctx context.Context, channel string, seq int64, emoji string) error
	PostNotice(ctx context.Context, n domain.ChatNotice) (*domain.ChatNoticeResult, error)
}

// WorkerRestarter restarts the ephemeral worker behind a worker-wi-* target.
// Without one, such targets are skipped.
type WorkerRestarter interface {
	RestartWorker(ctx context.Context, ev domain.WakeEvent) (domain.WakeAgentResult, error)
}

// Config configures a Controller. Zero durations take the defaults.
type Config struct {
	Stream EventStream
	Waker  domain.AgentWaker
	// Chat, when set, gets reactions and notices.
	Chat Chat
	// Restarter, when set, handles worker-wi-* targets.
	Restarter WorkerRestarter
	// RunsWorkers reports whether ephemeral workers run as target, and
	// PersistentAgent returns the ID of the one active persistent agent whose
	// username is target now, or "" if there is none. A channel message starts
	// nobody without them, or when one of them fails; mentions don't use them.
	RunsWorkers     func(ctx context.Context, target string) (bool, error)
	PersistentAgent func(ctx context.Context, target string) (string, error)

	// Cooldown suppresses new wakes of a target after a successful one.
	Cooldown time.Duration
	// ReconnectMin and ReconnectMax bound the stream's reconnect backoff;
	// DeniedBackoff is the least wait after the stream was refused.
	ReconnectMin, ReconnectMax, DeniedBackoff time.Duration
	// FailureMin and FailureMax bound a target's backoff after failures.
	FailureMin, FailureMax time.Duration
	// NegativeCooldown follows disabled and not_wakeable answers.
	NegativeCooldown time.Duration
	// RetryAfterMin and RetryAfterMax clamp a capacity_exceeded retry_after.
	RetryAfterMin, RetryAfterMax time.Duration
	// NoticeInterval is the least time between two notices for one target in
	// one channel.
	NoticeInterval time.Duration
	// WakeTimeout bounds one wake call.
	WakeTimeout time.Duration

	// Now and Sleep replace the clock in tests.
	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration) error
}

// targetState is the wake state of one target.
type targetState struct {
	inFlight bool
	// until is when the next wake may be tried.
	until time.Time
	// waking is set while a successful wake's cooldown runs.
	waking   bool
	failures int
	// byPost: the wake in flight, or else the last one, is that of a channel
	// message. Nobody retries such a wake, so when it didn't start the target
	// (postRefused), it must not hold up a mention: one that comes later ignores
	// until, and the first one that came during the call is kept in mention.
	byPost, postRefused bool
	mention             *domain.WakeEvent
}

// messageKey is a message for one target, the same across both wake events and
// when the target is renamed.
type messageKey struct {
	messageID int64
	targetID  string
}

// Controller is the Wake Controller.
type Controller struct {
	cfg Config

	mu      sync.Mutex
	targets map[string]*targetState
	notices map[string]time.Time
	// seen has the last maxSeen handled messages; seenOrder is a ring of them,
	// with the oldest at seenNext once it is full.
	seen      map[messageKey]struct{}
	seenOrder []messageKey
	seenNext  int

	wg background.Group
}

// New builds a Controller.
func New(cfg Config) (*Controller, error) {
	if cfg.Stream == nil || cfg.Waker == nil {
		return nil, errors.New("wake controller needs an event stream and a waker")
	}
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	def(&cfg.Cooldown, DefaultCooldown)
	def(&cfg.ReconnectMin, DefaultReconnectMin)
	def(&cfg.ReconnectMax, DefaultReconnectMax)
	def(&cfg.DeniedBackoff, DefaultDeniedBackoff)
	def(&cfg.FailureMin, DefaultFailureMin)
	def(&cfg.FailureMax, DefaultFailureMax)
	def(&cfg.NegativeCooldown, DefaultNegativeCooldown)
	def(&cfg.RetryAfterMin, DefaultRetryAfterMin)
	def(&cfg.RetryAfterMax, DefaultRetryAfterMax)
	def(&cfg.NoticeInterval, DefaultNoticeInterval)
	def(&cfg.WakeTimeout, DefaultWakeTimeout)
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Sleep == nil {
		cfg.Sleep = sleep
	}
	return &Controller{cfg: cfg, targets: map[string]*targetState{}, notices: map[string]time.Time{}, seen: map[messageKey]struct{}{}}, nil
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Run follows the wake stream until ctx ends, reconnecting with backoff, and
// returns once every wake it started has finished.
func (c *Controller) Run(ctx context.Context) {
	defer c.wg.Wait()
	c.Follow(ctx, ctx)
}

// Follow follows the wake stream like Run until ctx ends, and then returns at
// once. The wakes it started go on until wakeCtx ends. It may be called again
// after it returned, never twice at the same time.
func (c *Controller) Follow(ctx, wakeCtx context.Context) {
	backoff := c.cfg.ReconnectMin
	for {
		connected := c.cfg.Now()
		received := false
		err := c.cfg.Stream.StreamWakeEvents(ctx, func(ev domain.WakeEvent) error {
			received = true
			c.Handle(wakeCtx, ev)
			return nil
		})
		if ctx.Err() != nil {
			return
		}
		// A stream that delivered events, or stayed up for a while, was
		// healthy: start over from the shortest wait.
		if received || c.cfg.Now().Sub(connected) >= c.cfg.ReconnectMax {
			backoff = c.cfg.ReconnectMin
		}
		delay := jitter(backoff)
		// A refused stream (closed wake policy) or a Sharkfin without wake
		// events will not change soon: do not hammer it.
		denied := errors.Is(err, domain.ErrPermissionDenied) || errors.Is(err, domain.ErrNotFound)
		if denied && delay < c.cfg.DeniedBackoff {
			delay = c.cfg.DeniedBackoff
		}
		if denied {
			log.Warn("wake controller: sharkfin refused the wake stream (wake policy or version)", "err", err, "retry_in", delay)
		} else {
			log.Info("wake controller: wake stream ended, reconnecting", "err", err, "retry_in", delay)
		}
		if c.cfg.Sleep(ctx, delay) != nil {
			return
		}
		backoff = min(backoff*2, c.cfg.ReconnectMax)
	}
}

// jitter returns a duration between d/2 and d.
func jitter(d time.Duration) time.Duration {
	if d <= 1 {
		return d
	}
	half := d / 2
	return half + rand.N(d-half+1) //nolint:gosec // backoff jitter needs no crypto
}

// WaitInflight returns once no wake call is running.
func (c *Controller) WaitInflight() { c.wg.Wait() }

// Handle acts on one event: it starts a wake of the target unless the target is
// skipped, the message was handled before, a wake is running or the target is
// cooling down.
func (c *Controller) Handle(ctx context.Context, ev domain.WakeEvent) {
	target := strings.TrimSpace(ev.Target)
	logger := eventLogger(ev)
	switch {
	case target == "":
		return
	case ev.TargetType != "" && ev.TargetType != "agent":
		logger.Debug("wake controller: skipped non-agent target", "target_type", ev.TargetType)
		return
	case strings.HasPrefix(target, workerTargetPrefix) && c.cfg.Restarter == nil:
		logger.Debug("wake controller: skipped worker target")
		return
	}
	if ev.Event == domain.WakeEventChannelMessage {
		// The checks must not hold up the event stream.
		c.wg.Go(func() {
			if agent, ok := c.confirm(ctx, ev); ok {
				c.start(ctx, agent, ev)
			}
		})
		return
	}
	c.start(ctx, target, ev)
}

// confirm returns the agent that a channel message starts, or false if it must
// start nobody. All of it has to be known for certain: that neither name of the
// target is a worker's, because a post must never run a past job again; that the
// target is a persistent agent now; and, last, that Sharkfin still stands by the
// event, whose username may belong to another agent by now.
func (c *Controller) confirm(ctx context.Context, ev domain.WakeEvent) (string, bool) {
	logger := eventLogger(ev)
	ctx, cancel := context.WithTimeout(ctx, c.cfg.WakeTimeout)
	defer cancel()
	unknown := func(what string, err error) (string, bool) {
		if ctx.Err() == nil || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			logger.Warn("wake controller: channel message wakes nobody, because Flow can't tell "+what, "err", err)
		}
		return "", false
	}
	if c.cfg.PersistentAgent == nil || c.cfg.RunsWorkers == nil {
		return unknown("persistent agents from workers", errors.New("not configured"))
	}
	if worker, err := c.isWorker(ctx, ev.Target); err != nil {
		return unknown("whether the target is a worker", err)
	} else if worker {
		logger.Debug("wake controller: skipped worker target of a channel message")
		return "", false
	}
	agent, err := c.cfg.PersistentAgent(ctx, ev.Target)
	if err != nil {
		return unknown("whether the target is a persistent agent", err)
	}
	if agent == "" {
		logger.Info("wake controller: channel message wakes nobody: the target is not exactly one active persistent agent")
		return "", false
	}
	if worker, err := c.isWorker(ctx, agent); err != nil {
		return unknown("whether the target is a worker", err)
	} else if worker {
		logger.Debug("wake controller: skipped worker target of a channel message", "agent", agent)
		return "", false
	}
	eligible, err := c.cfg.Stream.CheckWakeTarget(ctx, ev)
	if err != nil {
		return unknown("whether the event still holds", err)
	}
	if !eligible {
		logger.Info("wake controller: channel message wakes nobody: the event no longer holds")
	}
	return agent, eligible
}

// isWorker reports whether name is one that ephemeral workers run as.
func (c *Controller) isWorker(ctx context.Context, name string) (bool, error) {
	if strings.HasPrefix(name, workerTargetPrefix) || strings.HasPrefix(name, domain.LocalWorkerPrincipalPrefix) {
		return true, nil
	}
	return c.cfg.RunsWorkers(ctx, name)
}

// firstSeen records ev's message and target, and reports whether they are new.
// An event without either ID always is. c.mu is held.
func (c *Controller) firstSeen(ev domain.WakeEvent) bool {
	if ev.MessageID <= 0 || ev.TargetID == "" {
		return true
	}
	key := messageKey{ev.MessageID, ev.TargetID}
	if _, ok := c.seen[key]; ok {
		return false
	}
	c.seen[key] = struct{}{}
	if len(c.seenOrder) < maxSeen {
		c.seenOrder = append(c.seenOrder, key)
		return true
	}
	delete(c.seen, c.seenOrder[c.seenNext])
	c.seenOrder[c.seenNext] = key
	c.seenNext = (c.seenNext + 1) % maxSeen
	return true
}

// start starts a wake of target unless ev's message was handled before, a wake
// is running or the target is cooling down.
func (c *Controller) start(ctx context.Context, target string, ev domain.WakeEvent) {
	logger := eventLogger(ev)
	c.mu.Lock()
	if !c.firstSeen(ev) {
		c.mu.Unlock()
		logger.Debug("wake controller: message already handled for this target")
		return
	}
	st := c.targets[target]
	if st == nil {
		st = &targetState{}
		c.targets[target] = st
	}
	now, post := c.cfg.Now(), ev.Event == domain.WakeEventChannelMessage
	switch {
	case st.inFlight:
		if st.byPost && !post && st.mention == nil {
			st.mention = &ev
		}
		c.mu.Unlock()
		logger.Debug("wake controller: wake already in flight, coalesced")
		c.reactAsync(ctx, ev)
		return
	case now.Before(st.until) && (post || !st.postRefused):
		waking, until := st.waking, st.until
		c.mu.Unlock()
		logger.Debug("wake controller: target cooling down", "until", until)
		if waking {
			c.reactAsync(ctx, ev)
		}
		return
	}
	st.inFlight, st.byPost = true, post
	c.mu.Unlock()

	c.wg.Go(func() {
		c.wake(ctx, target, ev)
		if m := c.nextMention(target); m != nil {
			c.wake(ctx, target, *m)
		}
	})
}

// nextMention returns the mention that came during the wake call of a channel
// message, if that didn't start target, and marks its wake as in flight.
func (c *Controller) nextMention(target string) *domain.WakeEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.targets[target]
	if st.inFlight && st.byPost {
		return nil // left to the call that began in the meantime
	}
	m := st.mention
	st.mention = nil
	if m == nil || st.inFlight || !st.postRefused {
		return nil
	}
	st.inFlight, st.byPost = true, false
	return m
}

func eventLogger(ev domain.WakeEvent) *log.Logger {
	return log.With("event", ev.Event, "target", ev.Target, "channel", ev.Channel, "seq", ev.Seq, "from", ev.From)
}

// wake runs one wake call and records its outcome.
func (c *Controller) wake(ctx context.Context, target string, ev domain.WakeEvent) {
	logger := eventLogger(ev)
	wctx, cancel := context.WithTimeout(ctx, c.cfg.WakeTimeout)
	var (
		res domain.WakeAgentResult
		err error
	)
	post := ev.Event == domain.WakeEventChannelMessage
	if !post && strings.HasPrefix(target, workerTargetPrefix) {
		res, err = c.cfg.Restarter.RestartWorker(wctx, ev)
	} else {
		req := domain.WakeAgentRequest{
			AgentID:     target,
			Reason:      domain.WakeReasonMention,
			Channel:     ev.Channel,
			Seq:         ev.Seq,
			MessageID:   ev.MessageID,
			RequestedBy: ev.From,
		}
		if post {
			req.Reason = domain.WakeReasonChannelMessage
			req.Recheck = func(ctx context.Context) bool {
				agent, ok := c.confirm(ctx, ev)
				return ok && agent == target
			}
		}
		res, err = c.cfg.Waker.WakeAgent(wctx, req)
	}
	cancel()
	started := err == nil && (res.Status == domain.WakeStatusWaking || res.Status == domain.WakeStatusAlreadyRunning)
	if errors.Is(err, domain.ErrWakeWithdrawn) {
		c.finish(target, started, func(*targetState) {})
		logger.Info("wake controller: agent not woken, the event no longer holds")
		return
	}
	if res.Pending {
		// The waker tries again and posts the notices. A new mention may try
		// at once, too: only a burst of them is held back.
		c.finish(target, started, func(st *targetState) {
			st.failures, st.waking, st.until = 0, true, c.cfg.Now().Add(c.cfg.FailureMin)
		})
		logger.Info("wake controller: wake refused, tried again later", "status", res.Status, "err", err)
		c.react(ctx, ev)
		return
	}
	if ctx.Err() != nil {
		c.finish(target, started, func(st *targetState) {})
		return
	}

	again, ask := "on a mention", "mention it again"
	if post {
		again, ask = "on a new message", "try again"
	}
	now := c.cfg.Now()
	if err != nil {
		var delay time.Duration
		c.finish(target, started, func(st *targetState) { delay = c.fail(st, now) })
		logger.Warn("wake controller: wake failed", "err", err, "retry_in", delay)
		c.notice(ctx, target, ev, fmt.Sprintf("Could not wake `%s` for #%s#%d; Flow will try again %s after %s.",
			target, ev.Channel, ev.Seq, again, roundDuration(delay)))
		return
	}

	logger = logger.With("status", res.Status, "recreated", res.Recreated, "nexus_vm_id", res.NexusVMID)
	switch res.Status {
	case domain.WakeStatusWaking:
		c.finish(target, started, func(st *targetState) {
			st.failures, st.waking, st.until = 0, true, now.Add(c.cfg.Cooldown)
		})
		logger.Info("wake controller: waking agent")
		c.react(ctx, ev)
	case domain.WakeStatusAlreadyRunning:
		c.finish(target, started, func(st *targetState) {
			st.failures, st.waking, st.until = 0, false, now.Add(c.cfg.Cooldown)
		})
		logger.Info("wake controller: agent already running")
	case domain.WakeStatusHeld:
		c.finish(target, started, func(st *targetState) {
			st.failures, st.waking, st.until = 0, false, now.Add(c.cfg.NegativeCooldown)
		})
		logger.Info("wake controller: agent is held, not woken", "reason", res.Error)
	case domain.WakeStatusDisabled, domain.WakeStatusNotWakeable:
		c.finish(target, started, func(st *targetState) {
			st.failures, st.waking, st.until = 0, false, now.Add(c.cfg.NegativeCooldown)
		})
		logger.Debug("wake controller: agent not wakeable, skipped")
	case domain.WakeStatusCapacityExceeded:
		delay := min(max(res.RetryAfter, c.cfg.RetryAfterMin), c.cfg.RetryAfterMax)
		c.finish(target, started, func(st *targetState) { st.waking, st.until = false, now.Add(delay) })
		logger.Warn("wake controller: wake capacity exceeded", "retry_in", delay)
		c.notice(ctx, target, ev, fmt.Sprintf("No capacity to wake `%s` for #%s#%d right now; %s in about %s.",
			target, ev.Channel, ev.Seq, ask, roundDuration(delay)))
	default: // locked, nexus_unavailable, drive_attached and unknown statuses
		var delay time.Duration
		c.finish(target, started, func(st *targetState) { delay = c.fail(st, now) })
		logger.Warn("wake controller: wake refused", "reason", res.Error, "retry_in", delay)
		c.notice(ctx, target, ev, fmt.Sprintf("Could not wake `%s` for #%s#%d (%s); Flow will try again %s after %s.",
			target, ev.Channel, ev.Seq, strings.ReplaceAll(string(res.Status), "_", " "), again, roundDuration(delay)))
	}
}

// fail records a transient failure and returns the target's backoff.
func (c *Controller) fail(st *targetState, now time.Time) time.Duration {
	delay := c.cfg.FailureMin
	for i := 0; i < st.failures && delay < c.cfg.FailureMax; i++ {
		delay *= 2
	}
	delay = min(delay, c.cfg.FailureMax)
	st.failures++
	st.waking, st.until = false, now.Add(delay)
	return delay
}

// finish ends target's wake call after update. started tells whether the target
// runs or starts now.
func (c *Controller) finish(target string, started bool, update func(*targetState)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.targets[target]
	update(st)
	st.inFlight, st.postRefused = false, st.byPost && !started
}

// reactAsync reacts without holding up the event stream.
func (c *Controller) reactAsync(ctx context.Context, ev domain.WakeEvent) {
	if c.cfg.Chat == nil {
		return
	}
	c.wg.Go(func() { c.react(ctx, ev) })
}

// react adds the waiting reaction to the message, best effort.
func (c *Controller) react(ctx context.Context, ev domain.WakeEvent) {
	if c.cfg.Chat == nil || ev.Channel == "" || ev.Seq <= 0 {
		return
	}
	if err := c.cfg.Chat.AddReaction(ctx, ev.Channel, ev.Seq, WaitingEmoji); err != nil {
		eventLogger(ev).Warn("wake controller: reaction failed", "err", err)
	}
}

// notice posts content in the message's channel unless a notice for the same
// target was posted there within NoticeInterval. The notice mentions nobody,
// so it can never set off another wake.
func (c *Controller) notice(ctx context.Context, target string, ev domain.WakeEvent, content string) {
	if c.cfg.Chat == nil || ev.Channel == "" {
		return
	}
	key := target + "\x00" + ev.Channel
	now := c.cfg.Now()
	c.mu.Lock()
	if last, ok := c.notices[key]; ok && now.Sub(last) < c.cfg.NoticeInterval {
		c.mu.Unlock()
		return
	}
	c.notices[key] = now
	c.mu.Unlock()
	if _, err := c.cfg.Chat.PostNotice(ctx, domain.ChatNotice{Channel: ev.Channel, Content: content, Mentions: []string{}}); err != nil {
		eventLogger(ev).Warn("wake controller: notice failed", "err", err)
	}
}

// roundDuration renders d for chat, to whole seconds.
func roundDuration(d time.Duration) string {
	return d.Round(time.Second).String()
}
