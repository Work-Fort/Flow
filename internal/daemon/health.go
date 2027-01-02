// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/liveness"
)

const (
	// DefaultHealthCheckInterval is how often the periodic checks run.
	DefaultHealthCheckInterval = 30 * time.Second
	// healthCheckTimeout bounds one run of a periodic check.
	healthCheckTimeout = 5 * time.Second
)

// HealthStatus represents the overall system health.
type HealthStatus string

const (
	StatusHealthy   HealthStatus = "healthy"
	StatusDegraded  HealthStatus = "degraded"
	StatusUnhealthy HealthStatus = "unhealthy"
)

// CheckSeverity classifies a check result.
type CheckSeverity string

const (
	SeverityOK      CheckSeverity = "ok"
	SeverityWarning CheckSeverity = "warning"
	SeverityError   CheckSeverity = "error"
)

// CheckResult holds the outcome of a single health check. The health endpoint
// needs no sign-in, so Message must not carry addresses, credentials or error
// text of other systems.
type CheckResult struct {
	Name     string        `json:"name"`
	Severity CheckSeverity `json:"severity"`
	Message  string        `json:"message,omitempty"`
	// AgeSeconds is how old the cached result of a periodic check is; nil for
	// other checks, and before the first run.
	AgeSeconds *int64 `json:"age_seconds,omitempty"`
	// Err is the cause of a failure. It is logged, never served.
	Err error `json:"-"`

	checkedAt time.Time
}

// HealthReport is returned by the health endpoint.
type HealthReport struct {
	Status string        `json:"status"`
	Checks []CheckResult `json:"checks"`
}

// CheckFunc is a health check function. It returns a CheckResult.
type CheckFunc func(ctx context.Context) CheckResult

// registeredCheck pairs a name and function for a single health check.
type registeredCheck struct {
	name    string
	fn      CheckFunc
	running *atomic.Bool
}

// HealthService is a registry for named health checks.
type HealthService struct {
	mu       sync.RWMutex
	results  map[string]CheckResult
	periodic []registeredCheck
	loops    *liveness.Loops
	now      func() time.Time
}

// NewHealthService creates a new HealthService.
func NewHealthService() *HealthService {
	return &HealthService{
		results: make(map[string]CheckResult),
		now:     time.Now,
	}
}

// RegisterBootCheck runs fn immediately and records the result under name.
func (h *HealthService) RegisterBootCheck(name string, fn CheckFunc) {
	result := fn(context.Background())
	result.Name = name
	h.mu.Lock()
	h.results[name] = result
	h.mu.Unlock()
}

// RegisterPeriodicCheck records a check that will be run by StartPeriodic.
// It also runs the check immediately so the result is available before the first tick.
func (h *HealthService) RegisterPeriodicCheck(name string, fn CheckFunc) {
	c := registeredCheck{name: name, fn: fn, running: new(atomic.Bool)}
	h.run(context.Background(), c)
	h.mu.Lock()
	h.periodic = append(h.periodic, c)
	h.mu.Unlock()
}

// RegisterBackgroundCheck is RegisterPeriodicCheck for a dependency that may be
// slow or down: the first run waits for StartPeriodic, so it does not hold up
// the start of Flow.
func (h *HealthService) RegisterBackgroundCheck(name string, fn CheckFunc) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.results[name] = CheckResult{Name: name, Severity: SeverityOK, Message: "not checked yet"}
	h.periodic = append(h.periodic, registeredCheck{name: name, fn: fn, running: new(atomic.Bool)})
}

// WatchLoops adds a "loop:<name>" check for each background loop in l. A stale
// loop is a warning; one that is switched off is fine.
func (h *HealthService) WatchLoops(l *liveness.Loops) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.loops = l
}

// StartPeriodic runs the periodic checks at once and then on the given interval
// until ctx is cancelled. The checks run side by side, each with a timeout, and
// a check that is still running is not started again, so one slow dependency
// delays no other result. It returns after the last check has ended: until then
// a check may use the database, which the caller closes next.
func (h *HealthService) StartPeriodic(ctx context.Context, interval time.Duration) {
	var running sync.WaitGroup
	defer running.Wait()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		h.mu.RLock()
		checks := append([]registeredCheck(nil), h.periodic...)
		h.mu.RUnlock()
		for _, c := range checks {
			running.Go(func() { h.run(ctx, c) })
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// run runs a check once and caches its result. A change of its severity is
// logged with the cause.
func (h *HealthService) run(ctx context.Context, c registeredCheck) {
	if !c.running.CompareAndSwap(false, true) {
		return
	}
	defer c.running.Store(false)
	cctx, cancel := context.WithTimeout(ctx, healthCheckTimeout)
	defer cancel()
	result := c.fn(cctx)
	if ctx.Err() != nil {
		return // Flow is stopping; the failure says nothing about the dependency
	}
	result.Name, result.checkedAt = c.name, h.now()
	h.mu.Lock()
	before, known := h.results[c.name]
	h.results[c.name] = result
	h.mu.Unlock()
	switch {
	case result.Severity == before.Severity || (!known && result.Severity == SeverityOK):
	case result.Severity == SeverityOK:
		log.Info("health check recovered", "check", c.name)
	default:
		log.Warn("health check failed", "check", c.name, "severity", result.Severity, "message", result.Message, "err", result.Err)
	}
}

// Set records the result of a check that something else runs.
func (h *HealthService) Set(name string, result CheckResult) {
	result.Name = name
	h.mu.Lock()
	h.results[name] = result
	h.mu.Unlock()
}

// AddWarning records a warning check result.
func (h *HealthService) AddWarning(msg string) {
	name := fmt.Sprintf("warning:%s", msg)
	result := CheckResult{Name: name, Severity: SeverityWarning, Message: msg}
	h.mu.Lock()
	h.results[name] = result
	h.mu.Unlock()
}

// AddError records an error check result.
func (h *HealthService) AddError(msg string) {
	name := fmt.Sprintf("error:%s", msg)
	result := CheckResult{Name: name, Severity: SeverityError, Message: msg}
	h.mu.Lock()
	h.results[name] = result
	h.mu.Unlock()
}

// Report computes and returns the current health report.
func (h *HealthService) Report() HealthReport {
	h.mu.RLock()
	defer h.mu.RUnlock()

	now := h.now()
	checks := make([]CheckResult, 0, len(h.results))
	for _, r := range h.results {
		if !r.checkedAt.IsZero() {
			age := int64(max(now.Sub(r.checkedAt), 0) / time.Second)
			r.AgeSeconds = &age
		}
		checks = append(checks, r)
	}
	for _, l := range h.loops.List() {
		checks = append(checks, loopCheck(l))
	}

	overall := StatusHealthy
	for _, r := range checks {
		switch r.Severity {
		case SeverityError:
			overall = StatusUnhealthy
		case SeverityWarning:
			if overall == StatusHealthy {
				overall = StatusDegraded
			}
		}
	}

	sort.Slice(checks, func(i, j int) bool {
		return checks[i].Name < checks[j].Name
	})

	return HealthReport{
		Status: string(overall),
		Checks: checks,
	}
}

func loopCheck(l liveness.Loop) CheckResult {
	r := CheckResult{Name: "loop:" + l.Name, Severity: SeverityOK}
	age := l.Age.Truncate(time.Second)
	switch {
	case l.Interval <= 0:
		r.Message = "switched off"
		return r
	case l.LastTick.IsZero():
		r.Message = fmt.Sprintf("no tick yet, started %s ago, runs every %s", age, l.Interval)
	default:
		r.Message = fmt.Sprintf("last tick %s ago, runs every %s", age, l.Interval)
	}
	if l.Stale {
		r.Severity = SeverityWarning
	}
	return r
}

// databaseCheck pings the store. Flow cannot work without it, so a failure is
// an error.
func databaseCheck(store interface{ Ping(context.Context) error }) CheckFunc {
	return func(ctx context.Context) CheckResult {
		if err := store.Ping(ctx); err != nil {
			return CheckResult{Severity: SeverityError, Message: "the database does not answer", Err: err}
		}
		return CheckResult{Severity: SeverityOK}
	}
}

// RegisterDatabaseCheck adds the "db" check.
func (h *HealthService) RegisterDatabaseCheck(store domain.Store) {
	h.RegisterPeriodicCheck("db", databaseCheck(store))
}

// sharkfinCheck reports an unreachable Sharkfin as a warning: its outage must
// not make Flow look down.
func sharkfinCheck(probe func(context.Context) error) CheckFunc {
	return func(ctx context.Context) CheckResult {
		if err := probe(ctx); err != nil {
			return CheckResult{Severity: SeverityWarning, Message: "Sharkfin does not answer", Err: err}
		}
		return CheckResult{Severity: SeverityOK}
	}
}

// nexusCheck is sharkfinCheck for the nodes of the worker runtime.
func nexusCheck(p domain.RuntimeProber) CheckFunc {
	return func(ctx context.Context) CheckResult {
		up, total, err := p.ProbeNodes(ctx)
		r := CheckResult{Severity: SeverityOK, Message: fmt.Sprintf("%d of %d nodes answer", up, total)}
		if up < total {
			r.Severity, r.Err = SeverityWarning, err
		}
		return r
	}
}

// policyCheck reports a missing policy that Flow requires. Flow runs, but
// refuses everyone except bootstrap admins.
func policyCheck(authz *AuthzService) CheckFunc {
	return func(context.Context) CheckResult {
		if authz.PolicyMissing() {
			return CheckResult{Severity: SeverityWarning, Message: "no authorization policy is active; everything is denied except to bootstrap admins"}
		}
		return CheckResult{Severity: SeverityOK}
	}
}

// HandleHealth returns an http.HandlerFunc for the GET /v1/health endpoint.
func HandleHealth(health *HealthService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		report := health.Report()

		var statusCode int
		switch report.Status {
		case string(StatusHealthy):
			statusCode = http.StatusOK
		case string(StatusDegraded):
			statusCode = 218
		default:
			statusCode = http.StatusServiceUnavailable
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(statusCode)
		json.NewEncoder(w).Encode(report) //nolint:errcheck
	}
}

// registerProbeRoutes adds the probes of a supervisor: GET /healthz answers while
// Flow serves requests, and GET /readyz while the database answers too.
// The status code is the whole answer.
func registerProbeRoutes(mux *http.ServeMux, store domain.Store) {
	answer := func(w http.ResponseWriter, code int) {
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(code)
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, http.StatusOK)
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), healthCheckTimeout)
		defer cancel()
		if store == nil || store.Ping(ctx) != nil {
			answer(w, http.StatusServiceUnavailable)
			return
		}
		answer(w, http.StatusOK)
	})
}
