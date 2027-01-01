// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/autoswitch"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/pendingwakes"
	"github.com/Work-Fort/Flow/internal/schedules"
	"github.com/Work-Fort/Flow/internal/wakecontroller"
	"github.com/Work-Fort/Flow/internal/wiremap"
)

const (
	// runtimeSettingsCheck is the name of the health check.
	runtimeSettingsCheck = "runtime_settings"
	// settingsRetryInterval is how often saved settings that are not in effect
	// are applied again.
	settingsRetryInterval = 30 * time.Second
)

// runtimeParts are what the runtime settings switch on and off.
type runtimeParts struct {
	// autoSwitch builds the auto switch, or says what it misses.
	autoSwitch func() (sw *autoswitch.Service, missing string)
	// starts, pending and mentions make up the wake controller: the starts for
	// queued wakes, the retries of refused starts, and Sharkfin's mentions.
	// pending is nil without a waker, and mentions also without Sharkfin.
	// wakeMissing says what they miss to start agents.
	wakeMissing func() string
	starts      *schedules.Service
	pending     *pendingwakes.Queue
	mentions    *wakecontroller.Controller
}

// runtimeSettings keeps the running parts of Flow in line with the saved runtime
// settings. Saving and applying are separate: what can't be applied stays saved.
type runtimeSettings struct {
	store  domain.RuntimeSettingsStore
	nexus  *nexusSettings
	health *HealthService
	// ctx is the parent of the loops; nil runs none (tests).
	ctx context.Context
	// spawn runs a loop of ctx.
	spawn func(func())
	parts runtimeParts
	now   func() time.Time
	// workerTimeout reads the startup flag for the worker timeout; nil: the default.
	workerTimeout func() (uint32, error)

	advertise atomic.Bool

	// applyMu lets one revision be applied at a time. It covers the fields
	// below it.
	applyMu        sync.Mutex
	sw             *autoswitch.Service
	swMode         domain.AutoSwitchMode
	swLoop, wkLoop backgroundLoop

	// mu covers how far the settings are applied.
	mu      sync.Mutex
	applied uint64
	tried   uint64
	failure string // of the try for revision tried
}

// backgroundLoop runs a function at most once at a time.
type backgroundLoop struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func (l *backgroundLoop) running() bool { return l.cancel != nil }

func (l *backgroundLoop) start(ctx context.Context, spawn func(func()), run func(context.Context)) {
	if l.running() {
		return
	}
	ctx, l.cancel = context.WithCancel(ctx)
	done := make(chan struct{})
	l.done = done
	spawn(func() {
		defer close(done)
		run(ctx)
	})
}

// stop returns when the function has returned.
func (l *backgroundLoop) stop() {
	if l.running() {
		l.cancel()
		<-l.done
		l.cancel = nil
	}
}

// openRuntimeSettings seeds the settings at the first start, and applies those for
// Nexus, which must be in effect before anything uses Nexus. start does the rest.
func openRuntimeSettings(cfg ServerConfig) (*runtimeSettings, error) {
	c := &runtimeSettings{store: cfg.Store, health: cfg.Health, ctx: cfg.BackgroundCtx, spawn: cfg.spawn, now: time.Now, nexus: newNexusSettings(cfg.Store, cfg.NexusRuntime),
		workerTimeout: cfg.WorkerTimeoutSeed}
	if cfg.Store == nil {
		return c, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	return c, c.seed(ctx, cfg.RuntimeSeed)
}

// start applies the saved settings. One that can't be applied doesn't stop the start.
func (c *runtimeSettings) start(parts runtimeParts) {
	c.parts = parts
	if c.store == nil {
		return
	}
	c.apply(0)
	if c.ctx != nil {
		c.spawn(func() { c.run(c.ctx) })
	}
}

// seed stores the settings of the startup flags, once per database, and the ones
// for Nexus and the worker timeout also in a database from before them. Later starts
// don't even read them. Then it puts the saved ones for workers and Nexus and the
// approvals into effect.
func (c *runtimeSettings) seed(ctx context.Context, from func() (domain.RuntimeSettings, error)) error {
	if err := c.seedOnce(ctx, from); err != nil {
		return err
	}
	if err := c.nexus.load(ctx); err != nil {
		return err
	}
	st, err := c.store.GetRuntimeSettings(ctx)
	if err != nil {
		return err
	}
	c.applyWorkerTimeout(st.Settings.WorkerTimeoutSeconds)
	c.nexus.configure(st.Revision, st.Settings.Nexus) // apply reports what failed
	return nil
}

func (c *runtimeSettings) seedOnce(ctx context.Context, from func() (domain.RuntimeSettings, error)) error {
	st, err := c.store.GetRuntimeSettings(ctx)
	switch {
	case err == nil:
		return c.importLater(ctx, st)
	case !errors.Is(err, domain.ErrNotFound):
		return err
	}
	s := domain.RuntimeSettings{AutoSwitch: domain.AutoSwitchOff}
	if from != nil {
		if s, err = from(); err != nil {
			return fmt.Errorf("initial runtime settings: %w", err)
		}
	}
	seed, err := c.nexus.seed()
	if err != nil {
		return err
	}
	s.Nexus = seed.Settings
	if s.WorkerTimeoutSeconds, err = c.workerTimeoutSeed(); err != nil {
		return err
	}
	seeded, err := c.store.SeedRuntimeSettings(ctx, s, seed.Origins, c.now())
	if err == nil && seeded {
		log.Info("runtime settings stored from the startup flags, which are ignored from now on",
			"auto_switch", s.AutoSwitch, "wake_controller", s.WakeController, "advertise_notification_path", s.AdvertiseNotificationPath,
			"worker_timeout_seconds", s.WorkerTimeoutSeconds)
	}
	return err
}

// importLater stores the settings that the database is from before.
func (c *runtimeSettings) importLater(ctx context.Context, st *domain.RuntimeSettingsState) error {
	if !st.NexusSeeded {
		seed, err := c.nexus.seed()
		if err != nil {
			return err
		}
		done, err := c.store.ImportNexusSettings(ctx, seed, c.now())
		if err != nil {
			return err
		}
		if done {
			log.Info("nexus settings stored from the startup flags, which are ignored from now on")
		}
	}
	if !st.WorkerTimeoutSeeded {
		seconds, err := c.workerTimeoutSeed()
		if err != nil {
			return err
		}
		done, err := c.store.ImportWorkerTimeout(ctx, seconds, c.now())
		if err != nil {
			return err
		}
		if done {
			log.Info("worker timeout stored from the startup flag, which is ignored from now on", "worker_timeout_seconds", seconds)
		}
	}
	return nil
}

func (c *runtimeSettings) workerTimeoutSeed() (uint32, error) {
	if c.workerTimeout == nil {
		return domain.DefaultWorkerTimeoutSeconds, nil
	}
	seconds, err := c.workerTimeout()
	if err != nil {
		return 0, fmt.Errorf("initial runtime settings: %w", err)
	}
	return seconds, nil
}

// applyWorkerTimeout sets the timeout of the workers that start from now on.
func (c *runtimeSettings) applyWorkerTimeout(seconds uint32) {
	if live := c.nexus.rt.Live; live != nil {
		live.SetWorkerTimeout(seconds)
	}
}

// run applies again what isn't in effect yet.
func (c *runtimeSettings) run(ctx context.Context) {
	t := time.NewTicker(settingsRetryInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.nexus.changeMu.Lock()
			c.nexus.reloadOrigins()
			c.nexus.changeMu.Unlock()
			c.apply(0)
		}
	}
}

// advertises reports whether the manifest names the notification stream.
func (c *runtimeSettings) advertises() bool { return c.advertise.Load() }

// apply brings the latest saved revision into effect, unless it is already. A
// try for a revision (0: any) that isn't the latest any more does nothing.
func (c *runtimeSettings) apply(revision uint64) {
	c.applyMu.Lock()
	defer c.applyMu.Unlock()
	ctx := c.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return // Flow is stopping
	}
	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	st, err := c.store.GetRuntimeSettings(rctx)
	if err != nil {
		log.Warn("runtime settings: saved settings not read; trying again later", "err", err)
		if revision != 0 {
			c.record(revision, "the saved settings can't be read")
		}
		return
	}
	c.mu.Lock()
	applied := c.applied
	c.mu.Unlock()
	if applied == st.Revision || revision != 0 && revision < st.Revision {
		return
	}
	var failed []string
	fail := func(setting, why string) { failed = append(failed, setting+": "+why) }
	if why := c.applyAutoSwitch(st.Settings.AutoSwitch); why != "" {
		fail("auto_switch", why)
	}
	if why := c.applyWakeController(rctx, st.Settings.WakeController); why != "" {
		fail("wake_controller", why)
	}
	c.advertise.Store(st.Settings.AdvertiseNotificationPath)
	c.applyWorkerTimeout(st.Settings.WorkerTimeoutSeconds)
	failed = append(failed, c.nexus.configure(st.Revision, st.Settings.Nexus)...)
	c.record(st.Revision, strings.Join(failed, "; "))
}

// record notes the outcome of a try.
func (c *runtimeSettings) record(revision uint64, failure string) {
	c.mu.Lock()
	news := revision != c.tried || failure != c.failure
	c.tried, c.failure = revision, failure
	if failure == "" {
		c.applied = revision
	}
	c.mu.Unlock()
	if !news {
		return
	}
	// The health is public, so it says no more than that.
	res := CheckResult{Severity: SeverityOK}
	if failure != "" {
		res = CheckResult{Severity: SeverityWarning, Message: "the runtime settings are not fully in effect"}
		log.Warn("runtime settings saved but not fully in effect", "revision", revision, "reason", failure)
	} else {
		log.Info("runtime settings in effect", "revision", revision)
	}
	if c.health != nil {
		c.health.Set(runtimeSettingsCheck, res)
	}
}

// applyAutoSwitch returns why mode isn't in effect, if so. The service outlives
// its loop, so that a rollout it started is still finished after an off and on.
func (c *runtimeSettings) applyAutoSwitch(mode domain.AutoSwitchMode) string {
	if c.ctx == nil || mode == c.swMode && c.swLoop.running() {
		return ""
	}
	c.swLoop.stop()
	c.swMode = mode
	if mode == domain.AutoSwitchOff {
		return ""
	}
	if c.sw == nil {
		sw, missing := c.parts.autoSwitch()
		if missing != "" {
			return missing
		}
		c.sw = sw
	}
	c.sw.SetMode(string(mode))
	c.swLoop.start(c.ctx, c.spawn, c.sw.Run)
	return ""
}

// applyWakeController returns why the wake controller isn't as wanted, if so.
func (c *runtimeSettings) applyWakeController(ctx context.Context, on bool) string {
	if !on {
		c.wkLoop.stop()
		if err := c.parts.starts.SetStarts(ctx, false); err != nil {
			return "agent starts can't be switched off"
		}
		if c.parts.pending != nil {
			c.parts.pending.SetPaused(ctx, true)
		}
		return ""
	}
	if missing := c.parts.wakeMissing(); c.ctx != nil && missing != "" {
		return missing
	}
	if err := c.parts.starts.SetStarts(ctx, true); err != nil {
		log.Warn("wake controller: not switched on", "err", err)
		return "the waiting wakes can't be read"
	}
	if c.parts.pending != nil {
		c.parts.pending.SetPaused(c.ctx, false)
	}
	if c.ctx != nil && c.parts.mentions != nil {
		c.wkLoop.start(c.ctx, c.spawn, func(ctx context.Context) { c.parts.mentions.Follow(ctx, c.ctx) })
	}
	return ""
}

// snapshot returns the saved settings and how far they are applied.
func (c *runtimeSettings) snapshot(ctx context.Context) (*flowv1.GetRuntimeSettingsResponse, error) {
	// Before the saved revision is read: applied is never above it.
	c.mu.Lock()
	applied, tried, failure := c.applied, c.tried, c.failure
	c.mu.Unlock()
	st, err := c.store.GetRuntimeSettings(ctx)
	if err != nil {
		return nil, err
	}
	out := wiremap.RuntimeSettingsToProto(st)
	out.AppliedRevision = applied
	if applied != st.Revision {
		if out.ApplyError = failure; failure == "" || tried != st.Revision {
			out.ApplyError = fmt.Sprintf("revision %d is being applied", st.Revision)
		}
	}
	return out, nil
}

// change saves p for actor, applies it and returns the state after that.
func (c *runtimeSettings) change(ctx context.Context, actor string, p domain.RuntimeSettingsPatch) (*flowv1.GetRuntimeSettingsResponse, error) {
	revision, err := c.save(ctx, actor, p)
	if err != nil {
		return nil, err
	}
	// Not with ctx: the change is saved, so a caller who left doesn't matter.
	c.apply(revision)
	return c.snapshot(ctx)
}

// save stores the settings after p, unless they are the same, and returns the
// saved revision.
func (c *runtimeSettings) save(ctx context.Context, actor string, p domain.RuntimeSettingsPatch) (uint64, error) {
	check, release, err := c.nexus.prepare(ctx, p)
	if err != nil {
		return 0, err
	}
	defer release()
	st, _, err := c.store.ChangeRuntimeSettings(ctx, func(cur domain.RuntimeSettingsState) (*domain.RuntimeSettingsUpdate, error) {
		next, err := p.Apply(cur)
		if err != nil {
			return nil, err
		}
		if err := c.nexus.check(check, cur.Settings.Nexus, next.Nexus); err != nil || next.Equal(cur.Settings) {
			return nil, err
		}
		payload, err := json.Marshal(map[string]any{
			"actor": actor, "revision": strconv.FormatUint(cur.Revision+1, 10), "changes": settingsDiff(cur.Settings, next),
		})
		if err != nil {
			return nil, fmt.Errorf("encode the audit event: %w", err)
		}
		at := c.now()
		return &domain.RuntimeSettingsUpdate{Settings: next, UpdatedAt: at, UpdatedBy: actor,
			Audit: &domain.AuditEvent{Type: domain.AuditEventRuntimeSettingsUpdated, OccurredAt: at, AgentID: actor, AgentName: actor, Payload: payload}}, nil
	})
	if err != nil {
		return 0, err
	}
	if touchesNexus(p) {
		// Before anything new can refer to what the change removed.
		c.nexus.configure(st.Revision, st.Settings.Nexus)
	}
	return st.Revision, nil
}

type settingChange struct {
	Setting string `json:"setting"`
	From    any    `json:"from"`
	To      any    `json:"to"`
}

// settingsDiff lists the changed settings for the audit trail. None of them can
// hold a secret; one that can must be listed without its values.
func settingsDiff(from, to domain.RuntimeSettings) []settingChange {
	var out []settingChange
	if from.AutoSwitch != to.AutoSwitch {
		out = append(out, settingChange{"auto_switch", wiremap.AutoSwitchModeToProto(from.AutoSwitch).String(), wiremap.AutoSwitchModeToProto(to.AutoSwitch).String()})
	}
	if from.WakeController != to.WakeController {
		out = append(out, settingChange{"wake_controller", from.WakeController, to.WakeController})
	}
	if from.AdvertiseNotificationPath != to.AdvertiseNotificationPath {
		out = append(out, settingChange{"advertise_notification_path", from.AdvertiseNotificationPath, to.AdvertiseNotificationPath})
	}
	if from.WorkerTimeoutSeconds != to.WorkerTimeoutSeconds {
		out = append(out, settingChange{"worker_timeout_seconds", from.WorkerTimeoutSeconds, to.WorkerTimeoutSeconds})
	}
	was, will := wiremap.NexusSettingsJSON(from.Nexus), wiremap.NexusSettingsJSON(to.Nexus)
	for i, w := range was {
		if string(w.Value) != string(will[i].Value) {
			out = append(out, settingChange{w.Name, w.Value, will[i].Value})
		}
	}
	return out
}
