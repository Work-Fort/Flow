// SPDX-License-Identifier: Apache-2.0

// Package pendingwakes keeps the wakes of sleeping agents that were refused and
// tries them again, also after a restart of Flow, so that nobody has to mention
// an agent twice.
//
// While a wake waits for room, new workers wait too: otherwise they would take
// every slot that frees up before the agent does. That hold covers every node,
// because Hive does not say which node an agent runs on, and so it is limited
// (Config.MaxHold).
package pendingwakes

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/log"
	"github.com/google/uuid"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/liveness"
)

// Defaults of Config.
const (
	DefaultMaxAge  = 2 * time.Hour
	DefaultMaxHold = 15 * time.Minute

	maxTick       = 5 * time.Second
	minTick       = 100 * time.Millisecond
	retryMin      = 5 * time.Second
	retryMax      = 5 * time.Minute
	wakeTimeout   = 30 * time.Second
	noticeTimeout = 10 * time.Second
)

// Chat posts notices (sharkfin.Adapter).
type Chat interface {
	PostNotice(ctx context.Context, n domain.ChatNotice) (*domain.ChatNoticeResult, error)
}

// Config configures a Queue. Store and Waker are required.
type Config struct {
	Store domain.PendingWakeStore
	// Waker starts the agents.
	Waker domain.AgentWaker
	// Chat, when set, gets notices in the channel of the message that asked
	// for the wake.
	Chat Chat
	// DefaultChannel gets the notices about wakes that no message asked for,
	// when Flow gives up on them. Empty posts none.
	DefaultChannel string
	// MaxAge is how long a wake is tried (default 2h).
	MaxAge time.Duration
	// MaxHold is how long a wake without room holds back new workers
	// (default 15m).
	MaxHold time.Duration
	Loops   *liveness.Loops
	// OnRelease is called when a wake stops holding back new workers. It must
	// not block.
	OnRelease func()
	// Now replaces the clock in tests.
	Now func() time.Time
}

// Queue is a domain.AgentWaker that stores refused wakes and retries them.
type Queue struct {
	cfg Config

	mu    sync.Mutex
	locks map[string]chan struct{} // by agent ID; one wake call at a time

	wg sync.WaitGroup
}

var _ domain.AgentWaker = (*Queue)(nil)

// New builds a Queue.
func New(cfg Config) (*Queue, error) {
	if cfg.Store == nil || cfg.Waker == nil {
		return nil, errors.New("pending wakes need a store and a waker")
	}
	if cfg.MaxAge <= 0 {
		cfg.MaxAge = DefaultMaxAge
	}
	if cfg.MaxHold <= 0 {
		cfg.MaxHold = DefaultMaxHold
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.OnRelease == nil {
		cfg.OnRelease = func() {}
	}
	return &Queue{cfg: cfg, locks: map[string]chan struct{}{}}, nil
}

func (q *Queue) now() time.Time { return q.cfg.Now().UTC() }

// lockOf returns the lock of agentID: whoever sends to it holds it.
func (q *Queue) lockOf(agentID string) chan struct{} {
	q.mu.Lock()
	defer q.mu.Unlock()
	l := q.locks[agentID]
	if l == nil {
		l = make(chan struct{}, 1)
		q.locks[agentID] = l
	}
	return l
}

// WakeAgent asks the waker to start an agent. A refusal that can pass is stored
// and tried again; the result then has Pending set.
func (q *Queue) WakeAgent(ctx context.Context, req domain.WakeAgentRequest) (domain.WakeAgentResult, error) {
	if req.RequestedAt.IsZero() {
		req.RequestedAt = q.now()
	}
	l := q.lockOf(req.AgentID)
	select {
	case l <- struct{}{}:
	case <-ctx.Done():
		_, err := q.cfg.Store.GetPendingWake(context.WithoutCancel(ctx), req.AgentID)
		return domain.WakeAgentResult{AgentID: req.AgentID, Pending: err == nil}, ctx.Err()
	}
	defer func() { <-l }()
	prev, err := q.get(ctx, req.AgentID)
	if err != nil {
		log.Warn("pending wake not read", "agent", req.AgentID, "err", err)
	}
	return q.attempt(ctx, prev, req)
}

// get returns the agent's pending wake, or nil when it has none.
func (q *Queue) get(ctx context.Context, agentID string) (*domain.PendingWake, error) {
	w, err := q.cfg.Store.GetPendingWake(context.WithoutCancel(ctx), agentID)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, nil
	}
	return w, err
}

// attempt makes one wake call and stores its outcome. prev is the agent's
// pending wake, if any; the caller holds the agent's lock.
func (q *Queue) attempt(ctx context.Context, prev *domain.PendingWake, req domain.WakeAgentRequest) (domain.WakeAgentResult, error) {
	res, err := q.cfg.Waker.WakeAgent(ctx, req)
	// The outcome counts even if the call used up ctx, or Flow is stopping.
	ctx = context.WithoutCancel(ctx)
	if err == nil {
		switch res.Status {
		case domain.WakeStatusWaking, domain.WakeStatusAlreadyRunning:
			q.settle(ctx, prev, "agent woken", fmt.Sprintf("`%s` is waking up", req.AgentID))
			return res, nil
		case domain.WakeStatusHeld:
			q.settle(ctx, prev, "agent is held", fmt.Sprintf("`%s` is on hold, so Flow does not wake it", req.AgentID))
			return res, nil
		case domain.WakeStatusDisabled, domain.WakeStatusNotWakeable:
			q.settle(ctx, prev, "agent cannot be woken", fmt.Sprintf("`%s` is switched off or cannot be woken, so Flow stopped trying", req.AgentID))
			return res, nil
		}
	}
	res.Pending = q.keep(ctx, prev, req, res, err)
	return res, err
}

// settle ends a wait. prev may be nil: then there was none.
func (q *Queue) settle(ctx context.Context, prev *domain.PendingWake, outcome, notice string) {
	if prev == nil {
		return
	}
	if err := q.cfg.Store.DeletePendingWake(ctx, prev.AgentID); err != nil {
		log.Warn("pending wake not removed; it is tried again", "agent", prev.AgentID, "err", err)
		return
	}
	log.Info("pending wake settled", "agent", prev.AgentID, "outcome", outcome, "waited", q.now().Sub(prev.FirstSeen).Round(time.Second))
	if prev.Channel != "" {
		q.notice(ctx, prev, prev.Channel, "settled", notice+message(prev, " (", ")")+".")
	}
	if q.holds(prev) {
		q.cfg.OnRelease()
	}
}

// keep stores a refused wake for another try, and reports whether it did.
func (q *Queue) keep(ctx context.Context, prev *domain.PendingWake, req domain.WakeAgentRequest, res domain.WakeAgentResult, cause error) bool {
	now := q.now()
	w := domain.PendingWake{AgentID: req.AgentID, ID: uuid.NewString(), Reason: req.Reason, FirstSeen: now}
	if prev != nil {
		w = *prev
	}
	if req.RequestedAt.After(w.RequestedAt) {
		w.RequestedAt = req.RequestedAt
	}
	if prev == nil && q.expired(&w) {
		return false // whoever asked keeps trying by itself (schedules)
	}
	if w.Channel == "" && req.Channel != "" {
		w.Reason, w.Channel, w.Seq, w.MessageID, w.RequestedBy = req.Reason, req.Channel, req.Seq, req.MessageID, req.RequestedBy
	}
	if cause != nil {
		w.Status, w.LastError = "", cause.Error()
	} else {
		w.Status, w.LastError = res.Status, res.Error
	}
	var delay time.Duration
	if w.WaitsForRoom() {
		w.Failures = 0
		if w.HoldSince.IsZero() {
			w.HoldSince = now
		}
		delay = min(max(res.RetryAfter, retryMin), retryMax)
	} else {
		delay = retryMin
		for i := 0; i < w.Failures && delay < retryMax; i++ {
			delay *= 2
		}
		delay = min(delay, retryMax)
		w.Failures++
	}
	w.NextRetryAt = now.Add(delay)
	// Stored first, so a crash loses the notice rather than repeating it.
	announce := !w.Announced && w.Channel != ""
	w.Announced = w.Announced || announce
	if err := q.cfg.Store.PutPendingWake(ctx, &w); err != nil {
		log.Warn("refused wake not stored; it is not tried again", "agent", w.AgentID, "err", err)
		return false
	}
	log.Warn("agent not woken yet", "agent", w.AgentID, "status", w.Status, "err", w.LastError, "retry_in", delay)
	if announce {
		why := "waiting for room"
		if !w.WaitsForRoom() {
			why = "the last try failed (" + waitCause(&w) + ")"
		}
		q.notice(ctx, &w, w.Channel, "waiting", fmt.Sprintf("⏳ Waking `%s`%s: %s. Flow keeps trying; no need to mention it again.",
			w.AgentID, message(&w, " for ", ""), why))
	}
	if prev != nil && q.holds(prev) && !q.holds(&w) {
		q.cfg.OnRelease()
	}
	return true
}

func (q *Queue) expired(w *domain.PendingWake) bool {
	return q.now().Sub(w.RequestedAt) >= q.cfg.MaxAge
}

// holds reports whether w holds back new workers now.
func (q *Queue) holds(w *domain.PendingWake) bool {
	return w.WaitsForRoom() && !w.HoldEnded && q.now().Sub(w.HoldSince) < q.cfg.MaxHold
}

// Holding returns the agents whose wakes hold back new workers, oldest first.
func (q *Queue) Holding(ctx context.Context) []string {
	list, err := q.cfg.Store.ListPendingWakes(ctx)
	if err != nil {
		log.Warn("pending wakes not read; workers start without waiting for them", "err", err)
		return nil
	}
	var out []string
	for _, w := range list {
		if q.holds(w) {
			out = append(out, w.AgentID)
		}
	}
	return out
}

// RetryForRoom tries the wakes that wait for room, oldest first. The worker
// queue calls it before it starts workers.
func (q *Queue) RetryForRoom(ctx context.Context) {
	list, err := q.cfg.Store.ListPendingWakes(ctx)
	if err != nil {
		log.Warn("pending wakes not read", "err", err)
		return
	}
	for _, w := range list {
		if !w.WaitsForRoom() {
			continue
		}
		l := q.lockOf(w.AgentID)
		l <- struct{}{} // wait for a running try: its outcome decides who goes first
		err := q.retry(ctx, w.AgentID, func(w *domain.PendingWake) bool { return w.WaitsForRoom() })
		<-l
		if err != nil {
			return // no answer; asking for the others would only delay the workers
		}
	}
}

// retry tries the agent's pending wake again if it still exists and due
// agrees. The caller holds the agent's lock.
func (q *Queue) retry(ctx context.Context, agentID string, due func(*domain.PendingWake) bool) error {
	w, err := q.get(ctx, agentID)
	if err != nil || w == nil || q.expired(w) || !due(w) {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, wakeTimeout)
	defer cancel()
	_, err = q.attempt(ctx, w, domain.WakeAgentRequest{AgentID: w.AgentID, Reason: w.Reason, Channel: w.Channel,
		Seq: w.Seq, MessageID: w.MessageID, RequestedBy: w.RequestedBy, RequestedAt: w.RequestedAt})
	return err
}

// Run retries wakes when they are due, and gives up on old ones, until ctx ends.
func (q *Queue) Run(ctx context.Context) {
	tick := max(min(maxTick, q.cfg.MaxAge/4, q.cfg.MaxHold/4), minTick)
	q.cfg.Loops.Add(liveness.PendingWakes, tick, liveness.DefaultGrace)
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		q.Tick(ctx)
		q.cfg.Loops.Beat(liveness.PendingWakes)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Wait waits for the tries that Tick started.
func (q *Queue) Wait() { q.wg.Wait() }

// Tick looks at every pending wake once. Agents that a try is running for are
// left alone.
func (q *Queue) Tick(ctx context.Context) {
	list, err := q.cfg.Store.ListPendingWakes(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.Warn("pending wakes not read", "err", err)
		}
		return
	}
	for _, w := range list {
		l := q.lockOf(w.AgentID)
		select {
		case l <- struct{}{}:
		default:
			continue
		}
		q.wg.Add(1)
		go func() {
			defer q.wg.Done()
			defer func() { <-l }()
			q.check(ctx, w.AgentID)
		}()
	}
}

// check gives up on an old wake, ends a long hold and retries what is due.
func (q *Queue) check(ctx context.Context, agentID string) {
	w, err := q.get(ctx, agentID)
	if err != nil {
		log.Warn("pending wake not read", "agent", agentID, "err", err)
		return
	}
	if w == nil {
		return
	}
	sctx := context.WithoutCancel(ctx)
	if q.expired(w) {
		q.expire(sctx, w)
		return
	}
	if w.WaitsForRoom() && !w.HoldEnded && !q.holds(w) {
		w.HoldEnded = true
		if err := q.cfg.Store.PutPendingWake(sctx, w); err != nil {
			log.Warn("pending wake not updated", "agent", agentID, "err", err)
			return
		}
		log.Warn("agent still waits for room; workers start again", "agent", agentID, "held_for", q.cfg.MaxHold)
		q.notice(sctx, w, q.channel(w), "hold-ended", fmt.Sprintf("⏳ `%s`%s still waits for room after %s, so new workers start again. Flow keeps trying to wake it.",
			w.AgentID, message(w, " (", ")"), short(q.cfg.MaxHold)))
		q.cfg.OnRelease()
	}
	_ = q.retry(ctx, agentID, func(w *domain.PendingWake) bool { return !w.NextRetryAt.After(q.now()) })
}

// expire gives up on w.
func (q *Queue) expire(ctx context.Context, w *domain.PendingWake) {
	if err := q.cfg.Store.DeletePendingWake(ctx, w.AgentID); err != nil {
		log.Warn("pending wake not removed", "agent", w.AgentID, "err", err)
		return
	}
	log.Warn("gave up waking agent", "agent", w.AgentID, "status", w.Status, "err", w.LastError, "after", q.cfg.MaxAge)
	q.notice(ctx, w, q.channel(w), "expired", fmt.Sprintf("⚠️ Flow could not wake `%s`%s within %s (%s) and stopped trying. Mention it again to start over.",
		w.AgentID, message(w, " for ", ""), short(q.cfg.MaxAge), waitCause(w)))
	q.cfg.OnRelease()
}

// channel is where to report a problem with w.
func (q *Queue) channel(w *domain.PendingWake) string {
	if w.Channel != "" {
		return w.Channel
	}
	return q.cfg.DefaultChannel
}

// notice posts content, best effort. It mentions nobody, so it cannot set off
// another wake.
func (q *Queue) notice(ctx context.Context, w *domain.PendingWake, channel, kind, content string) {
	if q.cfg.Chat == nil || channel == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, noticeTimeout)
	defer cancel()
	if _, err := q.cfg.Chat.PostNotice(ctx, domain.ChatNotice{Channel: channel, Content: content, Mentions: []string{},
		IdempotencyKey: "flow-wake-" + w.ID + "-" + kind}); err != nil {
		log.Warn("wake notice not posted", "agent", w.AgentID, "channel", channel, "notice", kind, "err", err)
	}
}

// message names the message that asked for w, between before and after; it is
// empty when there is none.
func message(w *domain.PendingWake, before, after string) string {
	if w.Channel == "" || w.Seq <= 0 {
		return ""
	}
	return fmt.Sprintf("%s#%s#%d%s", before, w.Channel, w.Seq, after)
}

// waitCause says in chat why w waits. Error texts may name hosts, so they are only
// logged.
func waitCause(w *domain.PendingWake) string {
	switch w.Status {
	case "":
		return "no usable answer"
	case domain.WakeStatusCapacityExceeded:
		return "no room"
	}
	return strings.ReplaceAll(string(w.Status), "_", " ")
}

// short renders a duration without zero units: 2h, not 2h0m0s.
func short(d time.Duration) string {
	s := d.Round(time.Second).String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}
