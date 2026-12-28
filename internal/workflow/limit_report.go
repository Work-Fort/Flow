// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"slices"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

const (
	// limitReportCode is the code of a limit that Flow reports: the worker's
	// exit code is all it knows.
	limitReportCode = "worker_exit_80"
	// limitReportTimeout bounds one report.
	limitReportTimeout = 5 * time.Second
)

// reportLimit tells the quota service that the worker whose death is p used up
// its account, which leaves it alone for as long as Flow does, counted from the
// exit. It is best effort and in the background: neither the item's next worker
// nor Flow's own cooldown waits for it. Call it once the death is recorded, so
// that it is not handled, and reported, again.
func (s *Service) reportLimit(ctx context.Context, item *domain.WorkItem, p deathPayload, route spawnedRoute) {
	w := s.workers
	key := newQuotaAccount(route.Provider, route.Account)
	if w.defaults.Routing == nil || w.defaults.Routing.Limits == nil || key.provider == "" || key.account == "" {
		return
	}
	now := w.now()
	at := w.exitTime(item.ID, p, now)
	r := domain.QuotaLimitReport{
		Provider: key.provider, Account: key.account, Model: route.Model,
		At: at, RetryAt: at.Add(accountCooldown), Code: limitReportCode,
		InstanceID: item.InstanceID, WorkItemID: item.ID, WorkerRunID: route.WorkerRunID,
	}
	if !r.RetryAt.After(now) {
		log.Info("used-up account not reported to the quota service; the worker stopped too long ago", "work_item", item.ID, "account", r.Account, "exited_at", at)
		return
	}
	if !w.firstLimitReport(item.ID, p.SpawnEventID) {
		return
	}
	// The run has the team and project that the worker started with; the
	// instance may have moved since.
	runs, err := s.store.ListWorkerRuns(ctx, item.ID)
	if err != nil {
		log.Warn("worker runs not read; the used-up account is reported without team and project", "work_item", item.ID, "err", err)
	}
	if i := slices.IndexFunc(runs, func(run *domain.WorkerRun) bool { return run.ID == r.WorkerRunID }); i >= 0 {
		r.TeamID, r.ProjectID = runs[i].TeamID, runs[i].ProjectID
	}

	limits := w.defaults.Routing.Limits
	send := func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limitReportTimeout)
		defer cancel()
		if err := limits.ReportLimit(ctx, r); err != nil {
			log.Warn("used-up account not reported to the quota service; only Flow leaves it alone", "work_item", item.ID, "provider", r.Provider, "account", r.Account, "err", err)
		}
	}
	if w.sync {
		send()
		return
	}
	w.wg.Go(send)
}

// exitTime returns when the worker whose death is p stopped, as the runtime
// says, or now if it does not say or its clock is ahead.
func (w *workerState) exitTime(itemID string, p deathPayload, now time.Time) time.Time {
	var at time.Time
	if p.StoppedAt != nil {
		at = *p.StoppedAt
	} else if ev := w.knownEvent(itemID, p.SpawnEventID); ev != nil {
		at = ev.Timestamp
	}
	if at.IsZero() || at.After(now) {
		return now
	}
	return at
}
