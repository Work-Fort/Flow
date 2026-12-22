// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// poolResetEvent is the rule event of a reset. Its ID names the account and the
// reset, so the claim in rule_runs fires a rule once per reset, also across
// restarts. The time is rounded to the minute because a provider may report the
// same reset a moment apart.
func poolResetEvent(r domain.PoolReset) ruleEvent {
	at := r.ResetAt.UTC().Round(time.Minute).Format(time.RFC3339)
	return ruleEvent{
		ID: "allot.pool_reset:" + r.Provider + ":" + r.Account + "@" + at, Trigger: domain.TriggerPoolReset,
		Subject: r.Provider + "/" + r.Account,
		Fields:  map[string]any{"account": inertName(r.Account, 100), "reset_at": at},
	}
}

// FirePoolResets fires the allot.pool_reset rules of every active instance for
// the resets. Allot keeps listing a reset until the account is used again, so
// callers may pass the same one any number of times.
func (s *Service) FirePoolResets(ctx context.Context, resets []domain.PoolReset) {
	if len(resets) == 0 {
		return
	}
	list, err := s.store.ListInstances(ctx, "")
	if err != nil {
		log.Warn("rules: quota resets not checked", "err", err)
		return
	}
	for _, li := range list {
		if li.Status != domain.InstanceStatusActive || len(rulesOn(li, domain.TriggerPoolReset)) == 0 {
			continue
		}
		// ListInstances leaves out IntegrationConfigs; the actions need them.
		inst, err := s.store.GetInstance(ctx, li.ID)
		if err != nil {
			log.Warn("rules: quota resets not checked for instance", "instance", li.ID, "err", err)
			continue
		}
		for _, r := range resets {
			s.emitRuleEvent(ctx, inst, poolResetEvent(r))
		}
	}
}
