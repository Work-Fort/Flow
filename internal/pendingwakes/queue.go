// SPDX-License-Identifier: Apache-2.0

// Package pendingwakes keeps the wakes of sleeping agents that were refused and
// tries them again, also after a restart of Flow, so that nobody has to mention
// an agent twice.
//
// While a wake waits for room, new workers wait too: otherwise they would take
// every slot that frees up before the agent does. That hold covers every node,
// because Hive does not say which node an agent runs on, and so it is limited
// (Config.MaxHold). The limit is for all agents together: a wake refused during a
// hold joins it, and once a hold has reached the limit there is no new one until
// every wake it ended for is gone.
package pendingwakes

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/log"
	"github.com/google/uuid"

	"github.com/Work-Fort/Flow/internal/background"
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
	// MaxHold is how long wakes without room hold back new workers, however
	// many there are (default 15m).
	MaxHold time.Duration
	Loops   *liveness.Loops
	// OnRelease is called when a wake stops holding back new workers. It must
	// not block.
	OnRelease func()
	// Paused makes the queue begin paused; see SetPaused.
	Paused bool
	// Now replaces the clock in tests.
	Now func() time.Time
}

// Queue is a domain.AgentWaker that stores refused wakes and retries them.
type Queue struct {
	cfg Config

	mu     sync.Mutex
	locks  map[string]chan struct{} // by agent ID; one wake call at a time
	needed Needed
	paused bool

	// storeMu covers every change of the stored wakes, because the hold of one
	// depends on the others. It is taken after an agent's lock and never held
	// during a call to the waker or the chat.
	storeMu sync.Mutex

	wg background.Group
}

var _ domain.AgentWaker = (*Queue)(nil)

// Needed reports whether an agent still has to be started for a wake that no
// message asked for, and whether that may happen now. After an error the wake
// is kept and looked at again later.
type Needed func(ctx context.Context, agentID string) (needed, now bool, err error)

// SetNeeded makes the queue ask needed about the wakes that no message asked
// for, and drop those that nothing waits for any more.
func (q *Queue) SetNeeded(needed Needed) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.needed = needed
}

// SetPaused stops or resumes the retries. While the queue is paused, its wakes
// hold back no workers, but still expire, or go when nothing needs them any more.
// Resuming looks at every wake at once.
func (q *Queue) SetPaused(ctx context.Context, paused bool) {
	q.mu.Lock()
	was := q.paused
	q.paused = paused
	q.mu.Unlock()
	switch {
	case was == paused:
	case paused:
		q.cfg.OnRelease()
	default:
		q.Tick(ctx)
	}
}

func (q *Queue) isPaused() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.paused
}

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
	return &Queue{cfg: cfg, locks: map[string]chan struct{}{}, paused: cfg.Paused}, nil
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
// and tried again; the result then has Pending set. That of a channel message
// (domain.WakeReasonChannelMessage) is not: the next message tries again.
func (q *Queue) WakeAgent(ctx context.Context, req domain.WakeAgentRequest) (domain.WakeAgentResult, error) {
	if req.RequestedAt.IsZero() {
		req.RequestedAt = q.now()
	}
	l := q.lockOf(req.AgentID)
	select {
	case l <- struct{}{}: // also when ctx has ended, so that the request is stored
	default:
		select {
		case l <- struct{}{}:
			if req.Recheck != nil && !req.Recheck(ctx) {
				<-l
				return domain.WakeAgentResult{AgentID: req.AgentID}, domain.ErrWakeWithdrawn
			}
		case <-ctx.Done():
			_, err := q.cfg.Store.GetPendingWake(context.WithoutCancel(ctx), req.AgentID)
			return domain.WakeAgentResult{AgentID: req.AgentID, Pending: err == nil}, ctx.Err()
		}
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
	// A call that Flow's shutdown cut off says nothing about the agent.
	interrupted := err != nil && errors.Is(ctx.Err(), context.Canceled)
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
	if req.Reason == domain.WakeReasonChannelMessage {
		// Not stored: a later try would have to check the target again, for
		// which a stored wake has too little. A wait for other reasons goes on.
		res.Pending = prev != nil
		return res, err
	}
	res.Pending = q.keep(ctx, req, res, err, interrupted)
	return res, err
}

// settle ends a wait. prev may be nil: then there was none.
func (q *Queue) settle(ctx context.Context, prev *domain.PendingWake, outcome, notice string) {
	if prev == nil {
		return
	}
	if err := q.remove(ctx, prev.AgentID); err != nil {
		log.Warn("pending wake not removed; it is tried again", "agent", prev.AgentID, "err", err)
		return
	}
	if heldWorkers(prev) {
		q.cfg.OnRelease()
	}
	log.Info("pending wake settled", "agent", prev.AgentID, "outcome", outcome, "waited", q.now().Sub(prev.FirstSeen).Round(time.Second))
	if prev.Channel != "" {
		q.notice(ctx, prev, prev.Channel, "settled", notice+message(prev, " (", ")")+".")
	}
}

func (q *Queue) remove(ctx context.Context, agentID string) error {
	q.storeMu.Lock()
	defer q.storeMu.Unlock()
	return q.cfg.Store.DeletePendingWake(ctx, agentID)
}

// keep stores a refused wake for another try, and reports whether it did. An
// interrupted call leaves the last outcome of a wake that was already stored.
func (q *Queue) keep(ctx context.Context, req domain.WakeAgentRequest, res domain.WakeAgentResult, cause error, interrupted bool) bool {
	w, prev, err := q.put(ctx, req, res, cause, interrupted)
	if err != nil {
		log.Warn("refused wake not stored", "agent", req.AgentID, "err", err)
		return false
	}
	if w == nil {
		return false // whoever asked keeps trying by itself (schedules)
	}
	if prev != nil && heldWorkers(prev) && !heldWorkers(w) {
		q.cfg.OnRelease()
	}
	if !interrupted {
		log.Warn("agent not woken yet", "agent", w.AgentID, "status", w.Status, "err", w.LastError, "retry_at", w.NextRetryAt)
	}
	if w.Announced && (prev == nil || !prev.Announced) {
		why := "waiting for room"
		if !w.WaitsForRoom() {
			why = "the last try failed (" + waitCause(w) + ")"
		}
		q.notice(ctx, w, w.Channel, "waiting", fmt.Sprintf("⏳ Waking `%s`%s: %s. Flow keeps trying; no need to mention it again.",
			w.AgentID, message(w, " for ", ""), why))
	}
	return true
}

// put stores the outcome of a refused wake and returns it with the wake it
// replaces, if any. It returns no wake when req is too old to start a wait.
func (q *Queue) put(ctx context.Context, req domain.WakeAgentRequest, res domain.WakeAgentResult, cause error, interrupted bool) (w, prev *domain.PendingWake, err error) {
	q.storeMu.Lock()
	defer q.storeMu.Unlock()
	// Read again: a hold may have ended during the call. Without the list, an
	// existing wake is left as it is.
	list, err := q.cfg.Store.ListPendingWakes(ctx)
	if err != nil {
		return nil, nil, err
	}
	now := q.now()
	w = &domain.PendingWake{AgentID: req.AgentID, ID: uuid.NewString(), Reason: req.Reason, FirstSeen: now}
	if i := slices.IndexFunc(list, func(o *domain.PendingWake) bool { return o.AgentID == req.AgentID }); i >= 0 {
		prev = list[i]
		*w = *prev
		list = slices.Delete(list, i, i+1)
	}
	if req.RequestedAt.After(w.RequestedAt) {
		w.RequestedAt = req.RequestedAt
	}
	if prev == nil && q.expired(w) {
		return nil, nil, nil
	}
	if w.Channel == "" && req.Channel != "" {
		w.Reason, w.Channel, w.Seq, w.MessageID, w.RequestedBy = req.Reason, req.Channel, req.Seq, req.MessageID, req.RequestedBy
	}
	if prev == nil || !interrupted {
		q.record(w, list, res, cause)
	}
	// Stored before the notice is posted, so a crash loses the notice rather
	// than repeating it.
	w.Announced = w.Announced || w.Channel != ""
	return w, prev, q.cfg.Store.PutPendingWake(ctx, w)
}

// record notes the outcome of a try in w. others are the other pending wakes.
func (q *Queue) record(w *domain.PendingWake, others []*domain.PendingWake, res domain.WakeAgentResult, cause error) {
	waited := w.WaitsForRoom()
	if cause != nil {
		w.Status, w.LastError = "", cause.Error()
	} else {
		w.Status, w.LastError = res.Status, res.Error
	}
	now := q.now()
	var delay time.Duration
	if w.WaitsForRoom() {
		w.Failures = 0
		if !waited {
			joinHold(w, others, now)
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
}

// joinHold makes w, which now waits for room, part of the hold that others
// began, so that wakes refused one after the other cannot make it longer. A
// hold that reached its limit is over for w too.
func joinHold(w *domain.PendingWake, others []*domain.PendingWake, now time.Time) {
	var since time.Time
	for _, o := range others {
		if o.HoldEnded {
			w.HoldEnded = true
		}
		if heldWorkers(o) && (since.IsZero() || o.HoldSince.Before(since)) {
			since = o.HoldSince
		}
	}
	switch {
	case !since.IsZero():
		w.HoldSince = since
	case w.HoldSince.IsZero():
		w.HoldSince = now
	}
}

func (q *Queue) expired(w *domain.PendingWake) bool {
	return q.now().Sub(w.RequestedAt) >= q.cfg.MaxAge
}

// heldWorkers reports whether w holds back new workers, or did until its hold
// reached the limit a moment ago: queued starts then still have to be told.
func heldWorkers(w *domain.PendingWake) bool { return w.WaitsForRoom() && !w.HoldEnded }

// holds reports whether w holds back new workers now.
func (q *Queue) holds(w *domain.PendingWake) bool {
	return heldWorkers(w) && q.now().Sub(w.HoldSince) < q.cfg.MaxHold
}

// endHold ends the hold once it has lasted MaxHold, for every agent at once,
// and returns the agents it ended for.
func (q *Queue) endHold(ctx context.Context) map[string]bool {
	q.storeMu.Lock()
	defer q.storeMu.Unlock()
	list, err := q.cfg.Store.ListPendingWakes(ctx)
	if err != nil {
		log.Warn("pending wakes not read", "err", err)
		return nil
	}
	if !slices.ContainsFunc(list, func(w *domain.PendingWake) bool { return heldWorkers(w) && !q.holds(w) }) {
		return nil
	}
	ended := map[string]bool{}
	for _, w := range list {
		if !heldWorkers(w) {
			continue
		}
		w.HoldEnded = true
		if err := q.cfg.Store.PutPendingWake(ctx, w); err != nil {
			log.Warn("pending wake not updated", "agent", w.AgentID, "err", err)
			continue
		}
		log.Warn("agent still waits for room; workers start again", "agent", w.AgentID, "held_for", q.cfg.MaxHold)
		ended[w.AgentID] = true
	}
	return ended
}

// Holding returns the agents whose wakes hold back new workers, oldest first.
func (q *Queue) Holding(ctx context.Context) []string {
	if q.isPaused() {
		return nil
	}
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
	if q.isPaused() {
		return
	}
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

// stillNeeded reports whether w may be tried now. It drops a wake that no
// message asked for once nothing waits for the agent any more. The caller holds
// the agent's lock.
func (q *Queue) stillNeeded(ctx context.Context, w *domain.PendingWake) bool {
	q.mu.Lock()
	ask := q.needed
	q.mu.Unlock()
	if ask == nil || w.Channel != "" {
		return true
	}
	needed, now, err := ask(ctx, w.AgentID)
	switch {
	case err != nil:
		if ctx.Err() == nil {
			log.Warn("not known whether a pending wake is still needed; looked at again later", "agent", w.AgentID, "err", err)
		}
		return false
	case !needed:
		q.settle(context.WithoutCancel(ctx), w, "no longer needed", "")
		return false
	}
	return now
}

// retry tries the agent's pending wake again if it still exists, is still
// needed and due agrees. The caller holds the agent's lock.
func (q *Queue) retry(ctx context.Context, agentID string, due func(*domain.PendingWake) bool) error {
	w, err := q.get(ctx, agentID)
	if err != nil || w == nil || q.expired(w) || !due(w) {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, wakeTimeout)
	defer cancel()
	if !q.stillNeeded(ctx, w) {
		return nil
	}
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

// Tick ends a hold that lasted too long and looks at every pending wake once.
// Agents that a try is running for are left alone.
func (q *Queue) Tick(ctx context.Context) {
	ended := q.endHold(context.WithoutCancel(ctx))
	if len(ended) > 0 {
		q.cfg.OnRelease()
	}
	list, err := q.cfg.Store.ListPendingWakes(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.Warn("pending wakes not read", "err", err)
		}
		return
	}
	for _, w := range list {
		l, told := q.lockOf(w.AgentID), !ended[w.AgentID]
		select {
		case l <- struct{}{}:
		default:
			if told {
				continue
			}
			l = nil // the notice is due: wait for the try
		}
		q.wg.Go(func() {
			if l == nil {
				l = q.lockOf(w.AgentID)
				l <- struct{}{}
			}
			defer func() { <-l }()
			q.check(ctx, w.AgentID, !told)
		})
	}
}

// check gives up on an old wake, drops one that is no longer needed and retries
// what is due. holdEnded says that the agent's hold just ended, which is
// reported if the agent still waits.
func (q *Queue) check(ctx context.Context, agentID string, holdEnded bool) {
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
	if holdEnded && w.WaitsForRoom() && !q.isPaused() {
		q.notice(sctx, w, q.channel(w), "hold-ended", fmt.Sprintf("⏳ `%s`%s still waits for room. New workers have waited for sleeping agents for %s, so new workers start again. Flow keeps trying to wake it.",
			w.AgentID, message(w, " (", ")"), short(q.cfg.MaxHold)))
	}
	if w.NextRetryAt.After(q.now()) || q.isPaused() {
		q.stillNeeded(ctx, w) // drops it, so that it holds back no workers
		return
	}
	_ = q.retry(ctx, agentID, func(*domain.PendingWake) bool { return true })
}

// expire gives up on w.
func (q *Queue) expire(ctx context.Context, w *domain.PendingWake) {
	if err := q.remove(ctx, w.AgentID); err != nil {
		log.Warn("pending wake not removed", "agent", w.AgentID, "err", err)
		return
	}
	if heldWorkers(w) {
		q.cfg.OnRelease()
	}
	log.Warn("gave up waking agent", "agent", w.AgentID, "status", w.Status, "err", w.LastError, "after", q.cfg.MaxAge)
	q.notice(ctx, w, q.channel(w), "expired", fmt.Sprintf("⚠️ Flow could not wake `%s`%s within %s (%s) and stopped trying. Mention it again to start over.",
		w.AgentID, message(w, " for ", ""), short(q.cfg.MaxAge), waitCause(w)))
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
