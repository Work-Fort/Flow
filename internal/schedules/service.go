// SPDX-License-Identifier: Apache-2.0
package schedules

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/charmbracelet/log"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/liveness"
	"github.com/Work-Fort/Flow/internal/stdwebhook"
)

// Defaults of Config.
const (
	DefaultTickInterval   = 2 * time.Second
	DefaultPurgeInterval  = time.Minute
	DefaultAckedRetention = 24 * time.Hour
	// DefaultBatch bounds the schedules one tick fires.
	DefaultBatch = 200
	// deliveryTimeout bounds one webhook delivery.
	deliveryTimeout = 10 * time.Second
)

// Store is what the service needs from Flow's store.
type Store interface {
	domain.ScheduleStore
	domain.AuditEventStore
}

// Config configures a Service. Only Store is required.
type Config struct {
	Store Store
	// Switches reads the agents' switches from Hive; nil fires schedules
	// without asking (Hive not configured).
	Switches domain.AgentSwitchReader
	// Waker starts agents that have a wake waiting and no open wake stream
	// (see starts.go); nil starts none.
	Waker domain.AgentWaker
	// Hub is told about new wakes; nil makes a new one.
	Hub *Hub
	// WakeTTL is how long a wake waits to be acknowledged (default 24h).
	WakeTTL time.Duration
	// AckedRetention is how long acknowledged wakes are kept (default 24h).
	AckedRetention time.Duration
	// TickInterval is how often due schedules are looked for (default 2s).
	TickInterval time.Duration
	// PurgeInterval is how often old wakes are deleted (default 1m).
	PurgeInterval time.Duration
	// WebhookSigner signs the schedule.fired webhooks sent to http(s)
	// targets. Without it, schedules cannot have such targets.
	WebhookSigner *stdwebhook.Verifier
	HTTPClient    *http.Client
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// Items lets schedules create work items and be bound to one; nil
	// refuses such schedules.
	Items WorkItems
	// Metrics counts runs and failed webhook deliveries; nil counts nothing.
	Metrics domain.MetricsRecorder
	// Loops, when set, tracks the ticks of Run.
	Loops *liveness.Loops
}

// Service manages schedules and agent wakes.
type Service struct {
	cfg       Config
	deliverWG sync.WaitGroup
	hooksMu   sync.Mutex
	onFired   []func(context.Context, FiredRun)
	starts    agentStarts
}

// New returns a Service for cfg.
func New(cfg Config) *Service {
	if cfg.Hub == nil {
		cfg.Hub = NewHub()
	}
	if cfg.WakeTTL <= 0 {
		cfg.WakeTTL = domain.DefaultWakeTTL
	}
	if cfg.AckedRetention <= 0 {
		cfg.AckedRetention = DefaultAckedRetention
	}
	if cfg.TickInterval <= 0 {
		cfg.TickInterval = DefaultTickInterval
	}
	if cfg.PurgeInterval <= 0 {
		cfg.PurgeInterval = DefaultPurgeInterval
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: deliveryTimeout}
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Metrics == nil {
		cfg.Metrics = domain.NopMetrics{}
	}
	return &Service{cfg: cfg}
}

// Hub returns the hub the service tells about new wakes.
func (s *Service) Hub() *Hub { return s.cfg.Hub }

// Store returns the service's store.
func (s *Service) Store() Store { return s.cfg.Store }

func (s *Service) now() time.Time { return domain.NormalizeTimestamp(s.cfg.Now()) }

// newID returns prefix_ and 8 hex digits.
func newID(prefix string) string {
	return prefix + "_" + strings.ReplaceAll(uuid.New().String(), "-", "")[:8]
}

// IsWebhookTarget reports whether target is an http(s) URL, which receives
// signed schedule.fired webhooks.
func IsWebhookTarget(target string) bool {
	return strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://")
}

// check validates sc for storing.
func (s *Service) check(ctx context.Context, sc *domain.Schedule) error {
	sc.Name = strings.TrimSpace(sc.Name)
	sc.CronExpr = strings.TrimSpace(sc.CronExpr)
	sc.Target = strings.TrimSpace(sc.Target)
	if err := Validate(sc); err != nil {
		return err
	}
	if sc.AgentID == "" && !IsWebhookTarget(sc.Target) {
		return fmt.Errorf("%w: agent_id is required unless target is an http(s) URL", domain.ErrValidation)
	}
	if IsWebhookTarget(sc.Target) {
		u, err := url.Parse(sc.Target)
		if err != nil || u.Host == "" {
			return fmt.Errorf("%w: target is not a valid URL", domain.ErrValidation)
		}
		if s.cfg.WebhookSigner == nil {
			return fmt.Errorf("%w: http(s) targets need a schedule webhook secret (--schedule-webhook-secret-file)", domain.ErrValidation)
		}
	}
	for _, raw := range []json.RawMessage{sc.Payload, sc.Metadata} {
		if _, err := structOf(raw); err != nil {
			return err
		}
	}
	return s.checkWorkItems(ctx, sc)
}

// Create validates sc, sets its ID (when empty) and first run, and stores it.
func (s *Service) Create(ctx context.Context, sc *domain.Schedule) error {
	if sc.ID == "" {
		sc.ID = newID("sch")
	}
	if err := s.check(ctx, sc); err != nil {
		return err
	}
	sc.LastFiredAt = nil
	sc.NextRunAt = FirstRun(sc, s.now())
	return s.cfg.Store.CreateSchedule(ctx, sc)
}

// Update validates the changed sc, works out its next run again, and stores
// it. A one-shot that fired is only scheduled again when its run_at changed.
func (s *Service) Update(ctx context.Context, before, sc *domain.Schedule) error {
	if err := s.check(ctx, sc); err != nil {
		return err
	}
	if sc.RunAt != nil && (before.RunAt == nil || !before.RunAt.Equal(*sc.RunAt)) {
		sc.LastFiredAt = nil
	}
	sc.NextRunAt = FirstRun(sc, s.now())
	return s.cfg.Store.UpdateSchedule(ctx, sc)
}

// EnqueueWake stores a wake and tells the agent's open streams. It is the one
// way into the wake queue, for schedules and for other sources (mentions,
// manual wakes). WakeID, Reason and FiredAt are filled in when empty. A wake
// of a schedule replaces the agent's pending wake of the same schedule, so
// that an agent that was away finds one wake, not a storm. An agent without an
// open wake stream is started (see starts.go).
func (s *Service) EnqueueWake(ctx context.Context, m *flowv1.AgentWake) (*domain.AgentWake, error) {
	w := WakeFromProto(m)
	if w.AgentID == "" {
		return nil, fmt.Errorf("%w: agent_id is required", domain.ErrValidation)
	}
	if w.Reason == "" {
		w.Reason = domain.WakeReasonManual
		if w.ScheduleID != "" {
			w.Reason = domain.WakeReasonSchedule
		}
	}
	if w.Reason == domain.WakeReasonMention {
		w.Prompt = "" // the chat replay carries the message
	}
	now := s.now()
	if w.FiredAt.IsZero() {
		w.FiredAt = now
	}
	w.ExpiresAt = now.Add(s.cfg.WakeTTL)
	supersede := w.ScheduleID != ""
	givenID := w.WakeID != ""
	var err error
	for range 3 {
		if !givenID {
			w.WakeID = newID("wak")
		}
		if err = s.cfg.Store.EnqueueAgentWake(ctx, w, supersede); !errors.Is(err, domain.ErrAlreadyExists) || givenID {
			break
		}
	}
	if err != nil {
		return nil, err
	}
	s.cfg.Hub.Notify(w.AgentID)
	s.requestStart(ctx, w.AgentID)
	return w, nil
}

// EnqueueWorkWake queues a wake about waiting work. Like a schedule's run, it
// is skipped (nil) when the agent is switched off in Hive.
func (s *Service) EnqueueWorkWake(ctx context.Context, m *flowv1.AgentWake) (*domain.AgentWake, error) {
	if decision, why := s.switchState(ctx, m.GetAgentId()); decision == switchSuppress {
		log.Info("work wake skipped", "agent", m.GetAgentId(), "reason", why)
		return nil, nil
	}
	m.Reason = domain.WakeReasonWork
	return s.EnqueueWake(ctx, m)
}

// Run fires due schedules and deletes old wakes until ctx ends.
func (s *Service) Run(ctx context.Context) {
	tick := time.NewTicker(s.cfg.TickInterval)
	defer tick.Stop()
	s.cfg.Loops.Add(liveness.Schedules, s.cfg.TickInterval, 2*liveness.DefaultGrace)
	s.recoverStarts(ctx)
	var lastPurge time.Time
	for {
		s.Tick(ctx)
		s.CheckStarts(ctx)
		s.cfg.Loops.Beat(liveness.Schedules)
		if now := s.cfg.Now(); now.Sub(lastPurge) >= s.cfg.PurgeInterval {
			lastPurge = now
			s.Purge(ctx)
		}
		select {
		case <-ctx.Done():
			s.deliverWG.Wait()
			return
		case <-tick.C:
		}
	}
}

// Purge deletes the expired wakes and the old acknowledged ones.
func (s *Service) Purge(ctx context.Context) {
	now := s.now()
	n, err := s.cfg.Store.PurgeAgentWakes(ctx, now, now.Add(-s.cfg.AckedRetention))
	if err != nil {
		log.Warn("schedules: purge wakes", "err", err)
	} else if n > 0 {
		log.Debug("schedules: purged wakes", "count", n)
	}
}

// Tick fires the schedules that are due and returns how many fired.
func (s *Service) Tick(ctx context.Context) int {
	now := s.now()
	due, err := s.cfg.Store.ListDueSchedules(ctx, now, DefaultBatch)
	if err != nil {
		if ctx.Err() == nil {
			log.Warn("schedules: list due", "err", err)
		}
		return 0
	}
	fired := 0
	for _, sc := range due {
		ok, err := s.fire(ctx, sc, now)
		if err != nil {
			s.cfg.Metrics.ScheduleRun(domain.RunFailed)
			log.Warn("schedules: fire", "schedule", sc.ID, "err", err)
			continue
		}
		if ok {
			fired++
		}
	}
	return fired
}

// Decisions of switchState.
const (
	switchSuppress = "suppress"
	switchDefer    = "defer"
)

// switchState decides whether sc's agent may be woken: "" fires, "suppress"
// skips this run and "defer" tries again on the next tick.
func (s *Service) switchState(ctx context.Context, agentID string) (string, string) {
	if s.cfg.Switches == nil || agentID == "" {
		return "", ""
	}
	sw, err := s.cfg.Switches.GetAgentSwitch(ctx, agentID)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return "", "" // not a Hive agent
	case err != nil:
		log.Warn("schedules: hive switch lookup failed; firing anyway", "agent", agentID, "err", err)
		return "", ""
	case sw == nil:
		return "", ""
	case !sw.Enabled:
		return switchSuppress, "agent is switched off"
	case !sw.Settled():
		return switchDefer, "agent is " + sw.Step
	}
	return "", ""
}

// fire fires sc at now, unless its agent is switched off (the run is
// skipped) or in the middle of a switch (the run waits). The run is claimed
// before the wake is queued, so that a schedule changed meanwhile, or a run
// another Flow took, does not fire.
func (s *Service) fire(ctx context.Context, sc *domain.Schedule, now time.Time) (bool, error) {
	decision, why := s.switchState(ctx, sc.AgentID)
	if decision == switchDefer {
		log.Debug("schedules: deferred", "schedule", sc.ID, "agent", sc.AgentID, "reason", why)
		return false, nil
	}
	if sc.NextRunAt == nil {
		return false, nil
	}
	dueAt := *sc.NextRunAt
	enabled, next := sc.Enabled, NextRun(sc, now)
	if sc.RunAt != nil {
		enabled, next = false, nil
	}
	var run itemRun
	if decision == "" {
		var err error
		if run, err = s.prepareItemRun(ctx, sc); err != nil {
			return false, err
		}
		if run.skip != "" {
			decision, why = switchSuppress, run.skip
		}
		if run.cancel {
			enabled, next = false, nil
		}
	}
	fireIt := decision == ""
	var fired *time.Time
	if fireIt {
		fired = &now
	}
	claimed, err := s.cfg.Store.ClaimScheduleRun(ctx, sc.ID, dueAt, next, fired, enabled)
	if err != nil || !claimed {
		return false, err
	}
	sc.Enabled, sc.NextRunAt = enabled, next
	if fired != nil {
		sc.LastFiredAt = fired
	}

	if run.failed {
		// The target instance is gone: this run fails, the schedule stays.
		s.cfg.Metrics.ScheduleRun(domain.RunFailed)
		log.Warn("schedules: run failed", "schedule", sc.ID, "instance", run.instanceID, "reason", why)
		s.audit(ctx, domain.AuditEventScheduleDeliveryFailed, sc, run, map[string]string{"error": why})
		return false, nil
	}
	if fireIt && sc.WorkItem != nil {
		item, err := s.createItem(ctx, sc, run.instanceID, dueAt, now)
		if err != nil {
			s.cfg.Metrics.ScheduleRun(domain.RunFailed)
			log.Warn("schedules: work item not created", "schedule", sc.ID, "instance", run.instanceID, "err", err)
			s.audit(ctx, domain.AuditEventScheduleDeliveryFailed, sc, run, map[string]string{"error": "create work item: " + err.Error()})
			return false, nil
		}
		run.item = item
	}

	var wake *domain.AgentWake
	if fireIt && sc.AgentID != "" {
		itemID := ""
		if run.item != nil {
			itemID = run.item.ID
		}
		var err error
		if wake, err = s.EnqueueWake(ctx, &flowv1.AgentWake{
			AgentId: sc.AgentID, ScheduleId: sc.ID, Name: sc.Name, Reason: domain.WakeReasonSchedule,
			Prompt: WakePrompt(sc.Prompt, itemID), Labels: sc.Labels, FiredAt: ts(&now),
			Context: mustStruct(wakeContext(sc, run, now)),
		}); err != nil {
			return false, err
		}
	}

	ty, result := domain.AuditEventScheduleFired, domain.RunSucceeded
	if !fireIt {
		ty, result = domain.AuditEventScheduleSuppressed, domain.RunSkipped
	}
	s.cfg.Metrics.ScheduleRun(result)
	s.audit(ctx, ty, sc, run, map[string]string{"reason": why})
	if fireIt && IsWebhookTarget(sc.Target) {
		s.deliver(ctx, sc, now)
	}
	if fireIt {
		s.runFiredHooks(ctx, FiredRun{Schedule: sc, DueAt: dueAt, FiredAt: now, InstanceID: run.instanceID, WorkItem: run.item, Wake: wake})
	}
	return fireIt, nil
}

// audit records an event of a run of sc. The event names the run's workflow
// instance and work item, so that it shows in the item's timeline.
func (s *Service) audit(ctx context.Context, ty domain.AuditEventType, sc *domain.Schedule, run itemRun, extra map[string]string) {
	p := map[string]string{"schedule_id": sc.ID, "name": sc.Name}
	for k, v := range extra {
		p[k] = v
	}
	if run.item != nil {
		p["work_item_id"] = run.item.ID
	} else if sc.WorkItemID != "" {
		p["work_item_id"] = sc.WorkItemID
	}
	if run.instanceID != "" {
		p["instance_id"] = run.instanceID
	}
	payload, _ := json.Marshal(p)
	ev := &domain.AuditEvent{Type: ty, AgentID: sc.AgentID, WorkflowID: run.instanceID, Payload: payload}
	if err := s.cfg.Store.RecordAuditEvent(ctx, ev); err != nil {
		log.Warn("schedules: audit", "schedule", sc.ID, "err", err)
	}
}

func mustStruct(raw json.RawMessage) *structpb.Struct {
	st, _ := structOf(raw)
	return st
}

// deliver sends the signed schedule.fired webhook of sc in the background.
func (s *Service) deliver(ctx context.Context, sc *domain.Schedule, firedAt time.Time) {
	signer := s.cfg.WebhookSigner
	if signer == nil {
		return
	}
	body, err := wire.MarshalStandardWebhook(EventScheduleFired, firedAt, ScheduleFiredEvent(sc, firedAt, 1))
	if err != nil {
		log.Warn("schedules: encode webhook", "schedule", sc.ID, "err", err)
		return
	}
	target, schedID, agentID := sc.Target, sc.ID, sc.AgentID
	s.deliverWG.Add(1)
	go func() {
		defer s.deliverWG.Done()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deliveryTimeout)
		defer cancel()
		if err := s.post(ctx, signer, target, body, time.Now()); err != nil {
			s.cfg.Metrics.NotificationFailed(domain.NotifyWebhook)
			log.Warn("schedules: webhook delivery failed", "schedule", schedID, "err", err)
			payload, _ := json.Marshal(map[string]string{"schedule_id": schedID, "error": err.Error()})
			_ = s.cfg.Store.RecordAuditEvent(ctx, &domain.AuditEvent{
				Type: domain.AuditEventScheduleDeliveryFailed, AgentID: agentID, Payload: payload,
			})
		}
	}()
}

// WaitDeliveries waits for the webhook deliveries under way.
func (s *Service) WaitDeliveries() { s.deliverWG.Wait() }

func (s *Service) post(ctx context.Context, signer *stdwebhook.Verifier, target string, body []byte, at time.Time) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return err
	}
	id := newID("msg")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(stdwebhook.HeaderID, id)
	req.Header.Set(stdwebhook.HeaderTimestamp, fmt.Sprint(at.Unix()))
	req.Header.Set(stdwebhook.HeaderSignature, signer.Sign(id, at, body))
	resp, err := s.cfg.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("target answered %s", resp.Status)
	}
	return nil
}
