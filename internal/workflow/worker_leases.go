// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// grantLease stores the lease of an attempt whose worker is about to start at
// the place at. Hive issues certificates only for an attempt with a lease, so
// without a node, a drive or a registered agent there is none. The start doesn't
// depend on it.
func (s *Service) grantLease(ctx context.Context, spec domain.WorkerSpec, attempt string, at domain.WorkerPlacement) {
	if at.NodeID == "" || at.SecretsDriveID == "" {
		return // this runtime has no node-bound credentials
	}
	agent := s.workerAgentID(ctx, spec.WorkItemID)
	if agent == "" {
		log.Warn("worker attempt gets no lease: Hive doesn't list the agent it runs as", "work_item", spec.WorkItemID, "attempt", attempt)
		return
	}
	now := s.workers.now()
	l := &domain.WorkerLease{
		AttemptID: attempt, WorkItemID: spec.WorkItemID, AgentID: agent, NodeID: at.NodeID, SecretsDriveID: at.SecretsDriveID,
		GrantedAt: now, ExpiresAt: now.Add(cmp.Or(time.Duration(spec.MaxDurationSec)*time.Second, domain.DefaultWorkerLease)),
	}
	if err := s.store.GrantWorkerLease(context.WithoutCancel(ctx), l); err != nil {
		log.Warn("worker lease not granted", "work_item", spec.WorkItemID, "attempt", attempt, "err", err)
	}
}

// renewLease extends the lease of an item's running worker before it is over, so that
// a worker may run longer than any lease. It never opens a lease that was ended, so a
// stop that comes at the same time wins.
func (s *Service) renewLease(ctx context.Context, itemID string) {
	now := s.workers.now()
	renewed, err := s.store.RenewWorkerLease(ctx, itemID, now.Add(domain.WorkerLeaseRenewBefore), now.Add(domain.DefaultWorkerLease))
	if err != nil {
		log.Warn("worker lease not renewed; the next check tries again", "work_item", itemID, "err", err)
	} else if renewed {
		log.Debug("worker lease renewed", "work_item", itemID)
	}
}

// workerAgentID returns the Hive ID of the registered, enabled agent that an
// item's worker runs as, or "" if Hive doesn't confirm it.
func (s *Service) workerAgentID(ctx context.Context, itemID string) string {
	item, inst, _, cfg, _, err := s.itemWorkerContext(ctx, itemID)
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, teamLookupTimeout)
	defer cancel()
	dir := s.listPrincipals(ctx)
	id := resolvePrincipal(dir, workerPrincipal(cfg, inst, item), "agent")
	if !slices.ContainsFunc(dir, func(p domain.Principal) bool { return p.Kind == "agent" && p.Principal == id && p.Enabled }) {
		return ""
	}
	return id
}

// endLeases ends the open leases of an item's worker, before anything of the
// worker is cleaned up.
func (s *Service) endLeases(ctx context.Context, itemID string) error {
	err := s.store.EndWorkerLeases(context.WithoutCancel(ctx), itemID, s.workers.now())
	if err != nil {
		log.Warn("worker lease not ended", "work_item", itemID, "err", err)
	}
	return err
}
