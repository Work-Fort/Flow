// SPDX-License-Identifier: Apache-2.0

// Package autoswitch moves agents that allow it to the first account on their
// list that has quota, and wakes them once the switch is done (#hive#852),
// unless nothing waits for them (#true-king#703).
//
// Allot says how much each account has left and when it resets; Hive lists
// the agents with auto switch on and switches one agent at a time with its
// account rollout. Allot sends no events, so the rule reads the state again on
// every pass. An account counts as usable when its reading is fresh and has at
// least MinPercent left, or when its window has reset since that reading: a
// paused account is not read again until someone uses it (#hive#848).
//
// An agent that a person moved to an account outside its list (Hive's
// off_list) stays there, unless that account is exhausted or refused and
// doesn't come back soon (#workfort#2983).
package autoswitch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/log"
)

// Modes of the rule.
const (
	ModeOff    = "off"
	ModeDryRun = "dry-run"
	ModeOn     = "on"
)

// ParseMode checks a --auto-switch value; empty is off.
func ParseMode(s string) (string, error) {
	switch m := strings.TrimSpace(s); m {
	case "", ModeOff:
		return ModeOff, nil
	case ModeDryRun, ModeOn:
		return m, nil
	default:
		return "", fmt.Errorf("auto switch: %q is not off, dry-run or on", s)
	}
}

// EmptyBelow is the percent left under which a window counts as used up.
const EmptyBelow = 1.0

// Pool is what Allot says of one account.
type Pool struct {
	Provider string
	Account  string
	Fresh    bool
	// Remaining is the percent left in the account's tightest window.
	Remaining float64
	// Known is false when Allot can't tell how much is left. Remaining is 0
	// then, which doesn't mean the account is exhausted.
	Known bool
	// Refused is true while the provider refuses the account's requests.
	Refused bool
	// BackAt is when a refused or exhausted account works again, if known.
	BackAt *time.Time
	// ReadAt is when the reading was taken.
	ReadAt time.Time
	// ResetsAt is the reset of the primary window, if it is running.
	ResetsAt *time.Time
}

// PoolReader reads Allot's pools.
type PoolReader interface {
	Pools(ctx context.Context) ([]Pool, error)
}

// Agent is an agent with auto switch on, as Hive lists it.
type Agent struct {
	ID   string
	Name string
	// Account and Model are what the agent runs on now.
	Account string
	Model   string
	// Accounts are the accounts it may run on, best first.
	Accounts []Choice
	// Switching is true while a rollout is switching the agent.
	Switching bool
	// OffList is true when Account isn't one of Accounts: a person moved the
	// agent there.
	OffList bool
}

// Choice is one listed account. Usable is false when Hive can't switch the
// agent to it, for example because its credential isn't mounted.
type Choice struct {
	Account string
	Model   string
	Usable  bool
}

// ErrBusy means another rollout is running; Flow tries again later.
var ErrBusy = errors.New("another rollout is running")

// Switcher is Hive.
type Switcher interface {
	ListAutoSwitchAgents(ctx context.Context) ([]Agent, error)
	// StartSwitch starts one rollout that switches agents to account and
	// model (empty: Hive's choice). It returns the rollout's ID, or ErrBusy.
	StartSwitch(ctx context.Context, account, model string, agents []string) (string, error)
	// SwitchFinished reports whether the rollout has ended, however it ended.
	// Flow then reads each agent's account to see whether it moved.
	SwitchFinished(ctx context.Context, rolloutID string) (bool, error)
}

// Waker queues a wake with a prompt for an agent.
type Waker interface {
	Wake(ctx context.Context, agentID, name, prompt string) error
}

// Poster posts one line in a chat channel.
type Poster interface {
	Post(ctx context.Context, channel, content string) error
}

// Config of the Service.
type Config struct {
	Mode       string
	Pools      PoolReader
	Switcher   Switcher
	Waker      Waker
	Poster     Poster
	Channel    string
	MinPercent float64
	// MaxTries is how often one switch is tried per reset.
	MaxTries int
	// ResetSoon is how close the reset of a dead account must be for an agent
	// outside its list to wait for it.
	ResetSoon time.Duration
	Interval  time.Duration
	// RetryAfter is how long a pass waits before it asks Hive for the agents
	// a second time, when the first call failed.
	RetryAfter time.Duration
	Now        func() time.Time
	// Held reports whether an agent has an open hold. A held agent is
	// neither switched nor woken. Optional.
	Held func(ctx context.Context, agentID string) bool
	// WakeWaits reports whether an unacknowledged wake waits for an agent. It
	// reaches the agent by itself, so Flow adds none. Optional.
	WakeWaits func(ctx context.Context, agentID string) (bool, error)
	// HasWork reports whether an agent has work under way in Flow or items
	// that wait for its review. Optional; without it every agent counts as
	// having work.
	HasWork func(ctx context.Context, agentID string) (bool, error)
	// OnPools gets the pools of every successful read of Allot, also while a
	// rollout runs or Hive can't be read. Optional.
	OnPools func(ctx context.Context, pools []Pool)
}

func (s *Service) held(ctx context.Context, agentID string) bool {
	return s.cfg.Held != nil && s.cfg.Held(ctx, agentID)
}

// Service runs the rule.
type Service struct {
	cfg Config

	mu   sync.Mutex
	mode string
	// run is the rollout Flow started and is waiting for.
	run *rollout
	// tries counts failed switches by agent and reset.
	tries map[string]int
	// told are the decisions already posted (dry run, give-ups).
	told map[string]bool
}

type rollout struct {
	id      string
	account string
	// agents are the switched agents with their try keys.
	agents map[string]string
	// off says, for the agents that were outside their list, what they were
	// moved off and why.
	off map[string]string
	// blocked says why the agents that couldn't work on their old account
	// couldn't. The others were moved off a working account.
	blocked map[string]string
}

// New builds a Service; it fills in defaults.
func New(cfg Config) *Service {
	if cfg.MinPercent <= 0 {
		cfg.MinPercent = 10
	}
	if cfg.MaxTries <= 0 {
		cfg.MaxTries = 3
	}
	if cfg.ResetSoon <= 0 {
		cfg.ResetSoon = 30 * time.Minute
	}
	if cfg.Interval <= 0 {
		cfg.Interval = 2 * time.Minute
	}
	if cfg.RetryAfter <= 0 {
		cfg.RetryAfter = 5 * time.Second
	}
	if cfg.Channel == "" {
		cfg.Channel = "workfort"
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Service{cfg: cfg, mode: cfg.Mode, tries: map[string]int{}, told: map[string]bool{}}
}

// finishTimeout bounds what a pass still finishes after its ctx ended.
const finishTimeout = 10 * time.Second

// detached returns a context for a step that must not be cut off: a rollout
// whose ID gets lost, or a wake that isn't queued, would leave an agent asleep.
func detached(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
}

// SetMode changes the mode of the passes that start after it.
func (s *Service) SetMode(mode string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mode = mode
}

func (s *Service) currentMode() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mode
}

// Run passes every Interval until ctx ends. It may be called again after it
// returned: a rollout that was still running is then finished.
func (s *Service) Run(ctx context.Context) {
	log.Info("auto switch enabled", "mode", s.currentMode(), "interval", s.cfg.Interval, "min_percent", s.cfg.MinPercent)
	t := time.NewTicker(s.cfg.Interval)
	defer t.Stop()
	for {
		s.Pass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// usable reports whether p may take agents, and the key of its current reset
// period, which tells resets apart.
func (s *Service) usable(p Pool, now time.Time) (bool, string) {
	key := p.Account
	if p.ResetsAt != nil {
		key += "@" + p.ResetsAt.UTC().Format(time.RFC3339)
	}
	if p.ResetsAt != nil && !p.ResetsAt.After(now) && p.ReadAt.Before(*p.ResetsAt) {
		return true, key
	}
	return p.Fresh && p.Remaining >= s.cfg.MinPercent, key
}

// Target returns the choice a should run on, the key of its reset period
// and whether there is one.
func (s *Service) Target(a Agent, pools map[string]Pool, now time.Time) (Choice, string, bool) {
	for _, c := range a.Accounts {
		p, ok := pools[c.Account]
		if !ok || !c.Usable {
			continue
		}
		if ok, key := s.usable(p, now); ok {
			return c, key, true
		}
	}
	return Choice{}, "", false
}

// dead returns why nobody can work on p, or "" when they can, when Allot can't
// tell, or when p is back within ResetSoon.
func (s *Service) dead(p Pool, now time.Time) string {
	return blocked(p, now.Add(s.cfg.ResetSoon))
}

// blocked returns why nobody can work on p, or "" when they can, when Allot
// can't tell, or when p is back by backBy.
func blocked(p Pool, backBy time.Time) string {
	if p.BackAt != nil && !p.BackAt.After(backBy) {
		return ""
	}
	switch {
	case p.Refused:
		return "its requests are refused"
	// An old reading still counts while the reset is ahead: quota doesn't come
	// back before it.
	case p.Known && p.Remaining < EmptyBelow && (p.Fresh || p.BackAt != nil):
		return "it is exhausted"
	default:
		return ""
	}
}

// listAgents reads the agents from Hive and retries once after RetryAfter, so
// that one failed call, as when Hive is slow at start, doesn't lose the pass.
func (s *Service) listAgents(ctx context.Context) ([]Agent, error) {
	agents, err := s.cfg.Switcher.ListAutoSwitchAgents(ctx)
	if err == nil || ctx.Err() != nil {
		return agents, err
	}
	log.Info("auto switch: can't list agents in Hive; retrying once", "after", s.cfg.RetryAfter, "err", err)
	t := time.NewTimer(s.cfg.RetryAfter)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-t.C:
	}
	return s.cfg.Switcher.ListAutoSwitchAgents(ctx)
}

type group struct{ account, model string }

// Pass finishes the running rollout, then starts the next one if any agent
// should move. Only one rollout runs at a time, for the agents of one account
// and model.
func (s *Service) Pass(ctx context.Context) {
	mode := s.currentMode()
	if mode != ModeOn && mode != ModeDryRun {
		return
	}
	list, poolsErr := s.cfg.Pools.Pools(ctx)
	if poolsErr == nil && s.cfg.OnPools != nil {
		s.cfg.OnPools(ctx, list)
	}
	s.mu.Lock()
	run := s.run
	s.mu.Unlock()
	if run != nil {
		done, err := s.cfg.Switcher.SwitchFinished(ctx, run.id)
		if err != nil {
			log.Warn("auto switch: can't read the rollout", "rollout", run.id, "err", err)
			return
		}
		if !done {
			return
		}
	}
	agents, err := s.listAgents(ctx)
	if ctx.Err() != nil {
		return // Flow is stopping
	}
	if err != nil {
		log.Warn("auto switch: can't list agents in Hive; nothing is switched", "err", err)
		return
	}
	if run != nil {
		sctx, cancel := detached(ctx)
		s.settle(sctx, run, agents)
		cancel()
	}
	if poolsErr != nil {
		log.Warn("auto switch: can't read Allot; nothing is switched", "err", poolsErr)
		return
	}
	pools := make(map[string]Pool, len(list))
	for _, p := range list {
		pools[p.Account] = p
	}
	now := s.cfg.Now()
	groups := map[group][]string{}
	keys := map[string]string{}
	off := map[string]string{}
	stuck := map[string]string{}
	var order []group
	for _, a := range agents {
		c, key, ok := s.Target(a, pools, now)
		var why string
		if a.OffList {
			why = s.dead(pools[a.Account], now)
			if why == "" || !ok {
				log.Info("auto switch: off list, left in place", "agent", agentName(a), "account", a.Account, "unusable", why)
				continue
			}
			why = fmt.Sprintf("moved off `%s`, which a person chose, because %s", a.Account, why)
		}
		if !ok || c.Account == a.Account || a.Switching || s.held(ctx, a.ID) {
			continue
		}
		tk := a.ID + "|" + key
		s.mu.Lock()
		tries := s.tries[tk]
		s.mu.Unlock()
		if tries >= s.cfg.MaxTries {
			continue
		}
		if mode == ModeDryRun {
			line := fmt.Sprintf("Auto switch (dry run): would switch %s from `%s` to `%s`", agentName(a), a.Account, c.Account)
			if why != "" {
				line += " (" + why + ")"
			}
			s.tellOnce(ctx, "dry|"+tk, line+".")
			continue
		}
		g := group{c.Account, c.Model}
		if _, seen := groups[g]; !seen {
			order = append(order, g)
		}
		groups[g] = append(groups[g], a.ID)
		keys[a.ID] = tk
		// Also when the account is back soon: the agent is cut off until then.
		stuck[a.ID] = blocked(pools[a.Account], now)
		if why != "" {
			off[a.ID] = why
		}
	}
	if len(order) == 0 {
		return
	}
	g := order[0]
	ids := groups[g]
	if ctx.Err() != nil {
		return // switched off meanwhile
	}
	sctx, cancel := detached(ctx)
	defer cancel()
	id, err := s.cfg.Switcher.StartSwitch(sctx, g.account, g.model, ids)
	if errors.Is(err, ErrBusy) {
		log.Info("auto switch: another rollout is running; trying again later", "account", g.account)
		return
	}
	if err != nil {
		for _, a := range ids {
			s.failed(ctx, a, g.account, keys[a], err.Error())
		}
		return
	}
	log.Info("auto switch: rollout started", "rollout", id, "account", g.account, "model", g.model, "agents", ids)
	r := &rollout{id: id, account: g.account, agents: map[string]string{}, off: map[string]string{}, blocked: map[string]string{}}
	for _, a := range ids {
		r.agents[a] = keys[a]
		if why := stuck[a]; why != "" {
			r.blocked[a] = why
		}
		if why := off[a]; why != "" {
			r.off[a] = why
		}
	}
	s.mu.Lock()
	s.run = r
	s.mu.Unlock()
}

// needsWake reports whether a switched agent needs a wake, and why or why not.
// An agent that couldn't work on its old account may have been cut off in the
// middle of something Flow can't see, such as a chat request, so it is woken
// even without work in Flow. When Flow can't tell, it wakes the agent: a wake
// too many costs less than work that stays undone.
func (s *Service) needsWake(ctx context.Context, run *rollout, id string) (bool, string) {
	if s.cfg.WakeWaits != nil {
		waits, err := s.cfg.WakeWaits(ctx, id)
		if err != nil {
			log.Warn("auto switch: can't read the agent's waiting wakes", "agent", id, "err", err)
		} else if waits {
			return false, "a wake already waits for it"
		}
	}
	if why := run.blocked[id]; why != "" {
		return true, "its old account didn't work: " + why
	}
	if s.cfg.HasWork == nil {
		return true, "its work is unknown"
	}
	work, err := s.cfg.HasWork(ctx, id)
	if err != nil {
		log.Warn("auto switch: can't read the agent's work", "agent", id, "err", err)
		return true, "its work is unknown"
	}
	if work {
		return true, "it has work"
	}
	return false, "its old account worked and it has no work"
}

// settle wakes the agents the finished rollout moved, if they need it, and
// counts a failed try for the others.
func (s *Service) settle(ctx context.Context, run *rollout, agents []Agent) {
	s.mu.Lock()
	s.run = nil
	s.mu.Unlock()
	now, names := map[string]string{}, map[string]string{}
	for _, a := range agents {
		now[a.ID], names[a.ID] = a.Account, agentName(a)
	}
	for id, tk := range run.agents {
		if now[id] != run.account {
			s.failed(ctx, id, run.account, tk, "rollout "+run.id+" didn't move it")
			continue
		}
		because := "it has quota again"
		if why := run.off[id]; why != "" {
			because = "you were " + why
			s.post(ctx, fmt.Sprintf("Auto switch: switched %s to `%s`: %s.", names[id], run.account, why))
		}
		if s.held(ctx, id) {
			log.Info("auto switch: switched, but the agent is held; not woken", "agent", id)
			continue
		}
		wake, why := s.needsWake(ctx, run, id)
		if !wake {
			log.Info("auto switch: switched silently (idle)", "agent", id, "to", run.account, "rollout", run.id, "reason", why)
			continue
		}
		prompt := fmt.Sprintf("Flow switched your account to %s because %s (%s). Read your Hive handoff and continue with your work.",
			run.account, because, s.cfg.Now().UTC().Format(time.RFC3339))
		if err := s.cfg.Waker.Wake(ctx, id, "auto-switch", prompt); err != nil {
			log.Warn("auto switch: switched, but the wake failed", "agent", id, "err", err)
			continue
		}
		log.Info("auto switch: switched and woken", "agent", id, "to", run.account, "rollout", run.id, "reason", why)
	}
}

// failed counts a failed try and posts once when the tries are used up.
func (s *Service) failed(ctx context.Context, agentID, account, tk, reason string) {
	s.mu.Lock()
	s.tries[tk]++
	n := s.tries[tk]
	s.mu.Unlock()
	log.Warn("auto switch: switch failed", "agent", agentID, "to", account, "try", n, "reason", reason)
	if n >= s.cfg.MaxTries {
		s.tellOnce(ctx, "fail|"+tk, fmt.Sprintf("Auto switch: couldn't switch %s to `%s` after %d tries; it stays on its old account until the next reset. Last error: %s",
			agentID, account, n, reason))
	}
}

func (s *Service) tellOnce(ctx context.Context, key, content string) {
	s.mu.Lock()
	if s.told[key] {
		s.mu.Unlock()
		return
	}
	s.told[key] = true
	s.mu.Unlock()
	s.post(ctx, content)
}

func (s *Service) post(ctx context.Context, content string) {
	log.Info(content)
	if s.cfg.Poster == nil {
		return
	}
	if err := s.cfg.Poster.Post(ctx, s.cfg.Channel, content); err != nil {
		log.Warn("auto switch: can't post", "channel", s.cfg.Channel, "err", err)
	}
}

func agentName(a Agent) string {
	if a.Name != "" {
		return a.Name
	}
	return a.ID
}
