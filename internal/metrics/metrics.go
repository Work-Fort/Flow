// SPDX-License-Identifier: Apache-2.0

// Package metrics serves Flow's Prometheus metrics.
//
// Labels are instance and step keys, and values from closed sets: never
// titles, people or channels. The number of series is therefore bounded by the
// workflow instances and the steps of their templates.
package metrics

import (
	"cmp"
	"context"
	"maps"
	"net/http"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/charmbracelet/log"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/liveness"
)

// scrapeTimeout bounds the database work of one scrape.
const scrapeTimeout = 5 * time.Second

// Store is what a scrape reads.
type Store interface {
	Ping(ctx context.Context) error
	ListInstances(ctx context.Context, teamID string) ([]*domain.WorkflowInstance, error)
	GetTemplate(ctx context.Context, id string) (*domain.WorkflowTemplate, error)
	CountWorkItemsByStep(ctx context.Context, instanceIDs []string) ([]domain.WorkItemStepCount, error)
	CountRunningWorkers(ctx context.Context) (map[string]int, error)
	ListPendingWakes(ctx context.Context) ([]*domain.PendingWake, error)
}

// Config configures New.
type Config struct {
	Version string
	Store   Store
	Loops   *liveness.Loops
}

// Metrics counts events (domain.MetricsRecorder) and reads the rest from the
// store on every scrape.
type Metrics struct {
	store    Store
	loops    *liveness.Loops
	registry *prometheus.Registry

	ruleRuns, scheduleRuns, notifyFailed *prometheus.CounterVec

	mu    sync.Mutex
	exits map[exitKey]int // by instance ID; labelled with its key on a scrape
}

type exitKey struct{ instanceID, reason string }

var _ domain.MetricsRecorder = (*Metrics)(nil)

func desc(name, help string, labels ...string) *prometheus.Desc {
	return prometheus.NewDesc("flow_"+name, help, labels, nil)
}

var (
	databaseUpDesc     = desc("database_up", "1 if the database answered a ping at scrape time, else 0")
	itemsDesc          = desc("items", "Work items of an active instance at each step of its template", "instance", "step")
	workersRunningDesc = desc("workers_running", "Ephemeral workers that were started and are not known to have stopped", "instance")
	workerExitsDesc    = desc("worker_exits_total", "Workers that stopped or disappeared while their work item still needed them", "instance", "reason")
	pendingWakesDesc   = desc("pending_agent_wakes", "Refused wakes of sleeping agents that are tried again, by what they wait for: room (no capacity) or retry (another failure)", "waiting_for")
	loopTickDesc       = desc("loop_last_tick_timestamp_seconds", "Unix time of a background loop's last tick, 0 before the first one; loops that are switched off are left out", "loop")
	loopIntervalDesc   = desc("loop_interval_seconds", "Configured interval of a background loop", "loop")
)

// New returns metrics with a registry of their own.
func New(cfg Config) *Metrics {
	counter := func(name, help, label string, values ...string) *prometheus.CounterVec {
		c := prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: "flow", Name: name, Help: help}, []string{label})
		for _, v := range values {
			c.WithLabelValues(v) // present from the start, so that increase() sees the first event
		}
		return c
	}
	m := &Metrics{
		store: cfg.Store, loops: cfg.Loops, registry: prometheus.NewRegistry(), exits: map[exitKey]int{},
		ruleRuns:     counter("rule_runs_total", "Runs of instance rules by result", "result", domain.RunSucceeded, domain.RunFailed, domain.RunSkipped),
		scheduleRuns: counter("schedule_runs_total", "Runs of schedules by result", "result", domain.RunSucceeded, domain.RunFailed, domain.RunSkipped),
		notifyFailed: counter("notifications_failed_total", "Failed attempts to deliver a notification", "adapter", domain.NotifySharkfin, domain.NotifyWebhook, domain.NotifyPush),
	}
	up := prometheus.NewGauge(prometheus.GaugeOpts{Namespace: "flow", Name: "up", Help: "Always 1 while Flow runs"})
	up.Set(1)
	build := prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: "flow", Name: "build_info", Help: "Always 1; labels carry the running build's version and Go version",
		ConstLabels: prometheus.Labels{"version": cmp.Or(cfg.Version, "dev"), "goversion": runtime.Version()},
	})
	build.Set(1)
	m.registry.MustRegister(up, build, m.ruleRuns, m.scheduleRuns, m.notifyFailed, m,
		collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	return m
}

// WorkerExited implements domain.MetricsRecorder.
func (m *Metrics) WorkerExited(instanceID, reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.exits[exitKey{instanceID, reason}]++
}

// RuleRun implements domain.MetricsRecorder.
func (m *Metrics) RuleRun(result string) { m.ruleRuns.WithLabelValues(result).Inc() }

// ScheduleRun implements domain.MetricsRecorder.
func (m *Metrics) ScheduleRun(result string) { m.scheduleRuns.WithLabelValues(result).Inc() }

// NotificationFailed implements domain.MetricsRecorder.
func (m *Metrics) NotificationFailed(adapter string) { m.notifyFailed.WithLabelValues(adapter).Inc() }

// Handler serves the metrics, without authentication.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{MaxRequestsInFlight: 4})
}

// Server returns the server of GET /metrics, without authentication.
func (m *Metrics) Server() *http.Server {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", m.Handler())
	return &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
}

// Describe implements prometheus.Collector.
func (m *Metrics) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{databaseUpDesc, itemsDesc, workersRunningDesc, workerExitsDesc, pendingWakesDesc, loopTickDesc, loopIntervalDesc} {
		ch <- d
	}
}

// Collect implements prometheus.Collector. What cannot be read is left out, so
// that a database outage does not fail the scrape.
func (m *Metrics) Collect(ch chan<- prometheus.Metric) {
	gauge := func(d *prometheus.Desc, v float64, labels ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, v, labels...)
	}
	for _, l := range m.loops.List() {
		if l.Interval <= 0 {
			continue
		}
		last := 0.0
		if !l.LastTick.IsZero() {
			last = float64(l.LastTick.UnixMilli()) / 1000
		}
		gauge(loopTickDesc, last, l.Name)
		gauge(loopIntervalDesc, l.Interval.Seconds(), l.Name)
	}

	ctx, cancel := context.WithTimeout(context.Background(), scrapeTimeout)
	defer cancel()
	if err := m.store.Ping(ctx); err != nil {
		gauge(databaseUpDesc, 0)
		return
	}
	gauge(databaseUpDesc, 1)

	if wakes, err := m.store.ListPendingWakes(ctx); err != nil {
		log.Warn("metrics: pending wakes not counted", "err", err)
	} else {
		room := 0
		for _, w := range wakes {
			if w.WaitsForRoom() {
				room++
			}
		}
		gauge(pendingWakesDesc, float64(room), "room")
		gauge(pendingWakesDesc, float64(len(wakes)-room), "retry")
	}

	instances, err := m.store.ListInstances(ctx, "")
	if err != nil {
		log.Warn("metrics: instances not read", "err", err)
		return
	}
	items, err := m.items(ctx, instances)
	if err != nil {
		log.Warn("metrics: work items not counted", "err", err)
	}
	for k, n := range items {
		gauge(itemsDesc, float64(n), k.instance, k.step)
	}
	if running, err := m.store.CountRunningWorkers(ctx); err != nil {
		log.Warn("metrics: workers not counted", "err", err)
	} else {
		for label, n := range perInstance(instances, running) {
			gauge(workersRunningDesc, float64(n), label)
		}
	}
	for _, reason := range domain.WorkerExitReasons {
		for label, n := range perInstance(instances, m.exitsOf(reason)) {
			ch <- prometheus.MustNewConstMetric(workerExitsDesc, prometheus.CounterValue, float64(n), label, reason)
		}
	}
}

// exitsOf returns the counted exits for reason by instance ID.
func (m *Metrics) exitsOf(reason string) map[string]int {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]int{}
	for k, n := range m.exits {
		if k.reason == reason {
			out[k.instanceID] = n
		}
	}
	return out
}

func instanceLabel(i *domain.WorkflowInstance) string { return cmp.Or(i.Key, i.ID) }

// perInstance turns counts by instance ID into counts by instance label, with
// a zero for every other active instance.
func perInstance(instances []*domain.WorkflowInstance, counts map[string]int) map[string]int {
	out := map[string]int{}
	for _, i := range instances {
		if n := counts[i.ID]; n > 0 || i.Status == domain.InstanceStatusActive {
			out[instanceLabel(i)] += n
		}
	}
	return out
}

type itemKey struct{ instance, step string }

// items counts the items of every active instance by step, with a zero for
// each step without items.
func (m *Metrics) items(ctx context.Context, instances []*domain.WorkflowInstance) (map[itemKey]int, error) {
	active := map[string]*domain.WorkflowInstance{}
	for _, i := range instances {
		if i.Status == domain.InstanceStatusActive {
			active[i.ID] = i
		}
	}
	counts, err := m.store.CountWorkItemsByStep(ctx, slices.Sorted(maps.Keys(active)))
	if err != nil {
		return nil, err
	}
	stepKeys := map[string]map[string]string{} // template ID -> step ID -> key
	out := map[itemKey]int{}
	for _, i := range active {
		steps, ok := stepKeys[i.TemplateID]
		if !ok {
			tmpl, err := m.store.GetTemplate(ctx, i.TemplateID)
			if err != nil {
				return nil, err
			}
			steps = make(map[string]string, len(tmpl.Steps))
			for _, st := range tmpl.Steps {
				steps[st.ID] = cmp.Or(st.Key, st.ID)
			}
			stepKeys[i.TemplateID] = steps
		}
		for _, key := range steps {
			out[itemKey{instanceLabel(i), key}] += 0
		}
	}
	for _, c := range counts {
		i := active[c.InstanceID]
		out[itemKey{instanceLabel(i), cmp.Or(stepKeys[i.TemplateID][c.StepID], c.StepID)}] += c.Count
	}
	return out, nil
}
