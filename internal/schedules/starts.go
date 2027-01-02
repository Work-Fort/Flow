// SPDX-License-Identifier: Apache-2.0
package schedules

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/background"
	"github.com/Work-Fort/Flow/internal/domain"
)

// An agent whose runner is stopped has no open wake stream, so a queued wake
// would wait until something else starts it. Flow then asks the AgentWaker to
// start the agent; its runner replays the unacknowledged wakes. One accepted
// call serves every wake waiting at that time. Only answers that can change by
// themselves (a hold, no capacity, an error) are tried again, while a wake
// still waits.
//
// The state is in memory: after a restart recoverStarts picks up the agents
// that still have wakes waiting.
const (
	// startTimeout bounds one start.
	startTimeout = 30 * time.Second
	// startCooldown is the least time between two starts of one agent that
	// Flow does not retry: a burst of wakes makes one call.
	startCooldown = 30 * time.Second
	// startRecheck is when an agent with an open stream is looked at again: its
	// machine may have stopped without closing the stream. It is longer than
	// a dead stream takes to notice (the keepalive interval).
	startRecheck = time.Minute
	// startRetryMin and startRetryMax bound the backoff after a failed start.
	startRetryMin = 5 * time.Second
	startRetryMax = 5 * time.Minute
	// maxRunningChecks is how often an agent that runs without opening its
	// stream is looked at again. It may be about to stop, or have no runner.
	maxRunningChecks = 5
)

// agentStart is what Flow knows of starting one agent.
type agentStart struct {
	inFlight bool
	// pending is set while a wake may wait for an agent that has to be started.
	pending bool
	// next is the earliest time of the next start or look.
	next time.Time
	// look is set while next only looks again at an agent believed to be
	// connected: a wake that finds it gone need not wait for next.
	look     bool
	failures int
	running  int
}

type agentStarts struct {
	mu     sync.Mutex
	agents map[string]*agentStart
	// off is set while nothing may be started; see SetStarts.
	off bool
	// served is the newest wake, by agent, that an accepted start covered.
	served map[string]int64
	// since is when the service was made.
	since time.Time
	wg    background.Group
}

// WaitStarts waits for the starts under way.
func (s *Service) WaitStarts() { s.starts.wg.Wait() }

// requestStart starts agentID, which has a new wake, unless its wake stream is
// open, it was just started, or an earlier start is being retried.
func (s *Service) requestStart(ctx context.Context, agentID string) {
	if s.cfg.Waker == nil {
		return
	}
	now := s.now()
	connected := s.cfg.Hub.Subscribers(agentID) > 0
	s.starts.mu.Lock()
	defer s.starts.mu.Unlock()
	if s.starts.off {
		return // SetStarts finds the wake
	}
	st := s.startOf(agentID)
	st.pending = true
	switch {
	case st.inFlight:
	case connected:
		if st.next.Before(now) {
			st.next, st.look = now.Add(startRecheck), true
		}
	case st.look || !now.Before(st.next):
		s.launchStart(ctx, agentID, st)
	}
}

// SetStarts switches the starts of agents on or off. While they are off, wakes
// are still queued, delivered, acknowledged and expired as usual. Switching them
// on looks at the wakes that wait then: an agent is started for those that no
// earlier start covered. A start under way may finish.
func (s *Service) SetStarts(ctx context.Context, on bool) error {
	s.starts.mu.Lock()
	was := !s.starts.off
	s.starts.mu.Unlock()
	if s.cfg.Waker == nil || on == was {
		return nil
	}
	if !on {
		s.starts.mu.Lock()
		s.starts.off = true
		s.starts.mu.Unlock()
		return nil
	}
	// On before the wakes are read: one that is queued meanwhile starts its agent
	// itself. If reading fails they stay off, so that the caller tries again.
	s.starts.mu.Lock()
	s.starts.off = false
	s.starts.mu.Unlock()
	if err := s.resumeStarts(ctx); err != nil {
		s.starts.mu.Lock()
		s.starts.off = true
		s.starts.mu.Unlock()
		return err
	}
	s.CheckStarts(ctx)
	return nil
}

// resumeStarts notes the agents that wait for a start.
func (s *Service) resumeStarts(ctx context.Context) error {
	now := s.now()
	agents, err := s.cfg.Store.ListAgentsWithPendingWakes(ctx, now)
	if err != nil {
		return fmt.Errorf("read the agents with waiting wakes: %w", err)
	}
	for _, id := range agents {
		s.starts.mu.Lock()
		after := s.starts.served[id]
		s.starts.mu.Unlock()
		wakes, err := s.startingWakes(ctx, id, after, now)
		if err != nil {
			return fmt.Errorf("read waiting wakes: %w", err)
		}
		if len(wakes) == 0 {
			continue
		}
		// Runners get startRecheck after a start of Flow to open their streams
		// again, unless a wake is newer than that start.
		next, look := now, false
		if up := s.starts.since.Add(startRecheck); up.After(now) && !wakes[len(wakes)-1].CreatedAt.After(s.starts.since) {
			next, look = up, true
		}
		s.starts.mu.Lock()
		st := s.startOf(id)
		switch {
		case st.inFlight:
		case st.pending && (st.failures > 0 || st.look):
			// What refused it may be over; the backoff goes on if not.
			st.next, st.look = next, look
		case !st.pending && !now.Before(st.next):
			st.next, st.look = next, look
		}
		st.pending = true
		s.starts.mu.Unlock()
	}
	return nil
}

// startOf returns the state of agentID; starts.mu must be held.
func (s *Service) startOf(agentID string) *agentStart {
	if s.starts.agents == nil {
		s.starts.agents = map[string]*agentStart{}
	}
	st := s.starts.agents[agentID]
	if st == nil {
		st = &agentStart{}
		s.starts.agents[agentID] = st
	}
	return st
}

// launchStart runs a start in the background; starts.mu must be held.
func (s *Service) launchStart(ctx context.Context, agentID string, st *agentStart) {
	st.inFlight, st.look = true, false
	s.starts.wg.Go(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), startTimeout)
		defer cancel()
		s.start(ctx, agentID, st)
	})
}

// recoverStarts notes the agents with waiting wakes after a restart. Their
// runners get startRecheck to open their streams again.
func (s *Service) recoverStarts(ctx context.Context) {
	if s.cfg.Waker == nil {
		return
	}
	now := s.now()
	agents, err := s.cfg.Store.ListAgentsWithPendingWakes(ctx, now)
	if err != nil {
		log.Warn("schedules: agents with waiting wakes not read; they are started on their next wake", "err", err)
		return
	}
	s.starts.mu.Lock()
	defer s.starts.mu.Unlock()
	if s.starts.off {
		return
	}
	for _, id := range agents {
		if st := s.startOf(id); !st.pending {
			st.pending, st.next, st.look = true, now.Add(startRecheck), true
		}
	}
}

// CheckStarts starts the agents whose start is due again and forgets the ones
// that are settled. Run calls it on every tick.
func (s *Service) CheckStarts(ctx context.Context) {
	now := s.now()
	s.starts.mu.Lock()
	defer s.starts.mu.Unlock()
	if s.starts.off {
		return
	}
	for id, st := range s.starts.agents {
		switch {
		case st.inFlight || now.Before(st.next):
		case st.pending:
			s.launchStart(ctx, id, st)
		default:
			delete(s.starts.agents, id)
		}
	}
}

// start asks the waker to start agentID if a wake still waits for it.
func (s *Service) start(ctx context.Context, agentID string, st *agentStart) {
	covered := func(wakes []*domain.AgentWake) {
		s.starts.mu.Lock()
		defer s.starts.mu.Unlock()
		if s.starts.served == nil {
			s.starts.served = map[string]int64{}
		}
		s.starts.served[agentID] = max(s.starts.served[agentID], wakes[len(wakes)-1].Seq)
	}
	settled := func(cooldown time.Duration) {
		s.finishStart(func(now time.Time) {
			*st = agentStart{next: now.Add(cooldown)}
		})
	}
	retry := func(least time.Duration) (delay time.Duration) {
		s.finishStart(func(now time.Time) {
			delay = startRetryMin
			for i := 0; i < st.failures && delay < startRetryMax; i++ {
				delay *= 2
			}
			delay = min(max(delay, least), startRetryMax)
			st.failures++
			st.inFlight, st.next = false, now.Add(delay)
		})
		return delay
	}

	if s.cfg.Hub.Subscribers(agentID) > 0 {
		settled(0)
		return
	}
	wakes, err := s.startingWakes(ctx, agentID, 0, s.now())
	if err != nil {
		log.Warn("schedules: waiting wakes not read", "agent", agentID, "err", err, "retry_in", retry(0))
		return
	}
	if len(wakes) == 0 {
		settled(0)
		return
	}
	switch decision, why := s.switchState(ctx, agentID); decision {
	case switchSuppress:
		// Hive starts the agent when it is switched on again.
		log.Info("schedules: agent not started", "agent", agentID, "reason", why)
		settled(0)
		return
	case switchDefer:
		log.Debug("schedules: agent start deferred", "agent", agentID, "reason", why, "retry_in", retry(0))
		return
	}

	res, err := s.cfg.Waker.WakeAgent(ctx, domain.WakeAgentRequest{
		AgentID: agentID, Reason: wakes[len(wakes)-1].Reason, RequestedBy: Source,
		RequestedAt: wakes[len(wakes)-1].CreatedAt,
	})
	if err != nil {
		log.Warn("schedules: agent start failed", "agent", agentID, "err", err, "retry_in", retry(0))
		return
	}
	logger := log.With("agent", agentID, "status", res.Status, "wakes", len(wakes))
	switch res.Status {
	case domain.WakeStatusWaking:
		logger.Info("schedules: starting agent for its waiting wakes")
		covered(wakes)
		settled(startCooldown)
	case domain.WakeStatusNotWakeable, domain.WakeStatusDisabled:
		logger.Info("schedules: agent can't be started; its wakes wait until it connects", "reason", res.Error)
		settled(startCooldown)
	case domain.WakeStatusAlreadyRunning:
		// Its runner may be connecting, or stopping: then nothing else would
		// start it for this wake.
		again := false
		s.finishStart(func(now time.Time) {
			st.running++
			again = st.running < maxRunningChecks
			st.inFlight, st.pending, st.next = false, again, now.Add(startCooldown)
			if !again {
				st.running = 0
			}
		})
		logger.Debug("schedules: agent runs but has no open wake stream", "look_again", again)
	default: // held, locked, no capacity, Nexus unavailable and unknown statuses
		logger.Info("schedules: agent not started yet", "reason", res.Error, "retry_in", retry(res.RetryAfter))
	}
}

// startingWakes is PendingWakes without the wakes that start no agent.
func (s *Service) startingWakes(ctx context.Context, agentID string, afterSeq int64, now time.Time) ([]*domain.AgentWake, error) {
	wakes, err := s.PendingWakes(ctx, agentID, afterSeq, now)
	return slices.DeleteFunc(wakes, func(w *domain.AgentWake) bool { return w.OnlineOnly }), err
}

// StartNeeded reports whether agentID still has to be started for a wake that
// waits here, and whether that may happen now: not while Hive is switching the
// agent on or off. An agent that is switched off needs no start; Hive starts it
// when it is switched on again. It is a pendingwakes.Needed.
func (s *Service) StartNeeded(ctx context.Context, agentID string) (needed, now bool, err error) {
	wakes, err := s.startingWakes(ctx, agentID, 0, s.now())
	if err != nil {
		return true, false, err
	}
	if len(wakes) == 0 {
		return false, false, nil
	}
	decision, _ := s.switchState(ctx, agentID)
	return decision != switchSuppress, decision == "", nil
}

// finishStart applies update to an agent's state.
func (s *Service) finishStart(update func(now time.Time)) {
	now := s.now()
	s.starts.mu.Lock()
	defer s.starts.mu.Unlock()
	update(now)
}
