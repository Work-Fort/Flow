// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// accountCooldown is how long no worker of any item starts on an account after
// a worker used up its quota there. Allot may go on offering such an account,
// and each start on it costs a VM that stops within seconds. It is short
// because the exit code does not say when the quota returns.
const accountCooldown = 15 * time.Minute

// quotaAccount is an account as Allot knows it. Its candidates share a cooldown.
type quotaAccount struct{ provider, account string }

func newQuotaAccount(provider, account string) quotaAccount {
	return quotaAccount{strings.TrimSpace(provider), strings.TrimSpace(account)}
}

// accountCooldowns says until when accounts are left alone.
type accountCooldowns map[quotaAccount]time.Time

// of returns the end of the cooldown of c's account, or zero if it has none.
func (a accountCooldowns) of(c domain.RoutingCandidate) time.Time {
	return a[newQuotaAccount(c.Allot.Provider, c.Allot.Account)]
}

// accountCooldowns reads the current cooldowns from the recorded worker deaths,
// so that they hold for every item and outlast a restart of Flow. When someone
// restarts item's worker, which means "start now", those that began before no
// longer count for it. If they cannot be read there are none: that must not
// stop the work.
func (s *Service) accountCooldowns(ctx context.Context, item *domain.WorkItem) accountCooldowns {
	now := s.workers.now()
	restarted := s.lastRestart(ctx, item, now.Add(-accountCooldown-time.Minute))
	out := accountCooldowns{}
	for _, typ := range []domain.AuditEventType{domain.AuditEventWorkerExited, domain.AuditEventWorkerReaped} {
		// The extra minute allows for the time between a death and its record.
		evs, err := s.store.ListAuditEventsFiltered(ctx, domain.AuditFilter{EventType: string(typ), Since: now.Add(-accountCooldown - time.Minute)})
		if err != nil {
			log.Warn("routing: account cooldowns not read; accounts without quota may be tried again", "err", err)
			continue
		}
		for _, ev := range evs {
			var p deathPayload
			if json.Unmarshal(ev.Payload, &p) != nil || p.CooldownUntil == nil || !p.CooldownUntil.After(now) ||
				restarted.After(p.CooldownUntil.Add(-accountCooldown)) {
				continue
			}
			key := newQuotaAccount(p.ExhaustedProvider, p.ExhaustedAccount)
			if p.CooldownUntil.After(out[key]) {
				out[key] = *p.CooldownUntil
			}
		}
	}
	return out
}

// lastRestart returns when someone last asked to restart item's worker, or zero
// if nobody did since the given time. Flow's own restarts do not count.
func (s *Service) lastRestart(ctx context.Context, item *domain.WorkItem, since time.Time) time.Time {
	evs, err := s.store.ListAuditEventsFiltered(ctx, domain.AuditFilter{WorkflowID: item.InstanceID, EventType: string(domain.AuditEventWorkerRestarted), Since: since})
	if err != nil {
		log.Warn("routing: worker restarts not read; account cooldowns count for the item", "work_item", item.ID, "err", err)
		return time.Time{}
	}
	for _, ev := range slices.Backward(evs) {
		var p struct {
			WorkItemID string `json:"work_item_id"`
		}
		if !restartedByFlow(ev.AgentID) && json.Unmarshal(ev.Payload, &p) == nil && p.WorkItemID == item.ID {
			return ev.OccurredAt
		}
	}
	return time.Time{}
}

// restartedByFlow reports whether actor is the auto start or a rule.
func restartedByFlow(actor string) bool {
	return actor == autoStartActor || strings.HasPrefix(actor, ruleActorPrefix)
}

// noteExhaustedAccount adds to p, the death of a worker that used up its quota,
// the cooldown of the account it ran on.
func (s *Service) noteExhaustedAccount(p *deathPayload, route spawnedRoute) {
	key := newQuotaAccount(route.Provider, route.Account)
	if key.account == "" {
		return
	}
	p.ExhaustedProvider, p.ExhaustedAccount = key.provider, key.account
	p.CooldownUntil = timePtr(s.workers.now().Add(accountCooldown))
}

// earliest returns the earlier of two times, of which zero means unknown.
func earliest(a, b time.Time) time.Time {
	if a.IsZero() || !b.IsZero() && b.Before(a) {
		return b
	}
	return a
}
