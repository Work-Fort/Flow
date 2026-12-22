// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// maxHoldReason limits a hold's reason.
const maxHoldReason = 2000

// CreateHoldInput is an authorized request to hold a target. Actor is the
// person; Delegate the service acting for them, if any.
type CreateHoldInput struct {
	TargetKind, TargetID string
	Reason               string
	Actor, Delegate      domain.HoldActor
}

// CreateHold records a hold in state accepted, or returns the target's open
// hold and false. It does nothing else yet.
func (s *Service) CreateHold(ctx context.Context, in CreateHoldInput) (*domain.Hold, bool, error) {
	if err := domain.ValidateHoldTarget(in.TargetKind, in.TargetID); err != nil {
		return nil, false, err
	}
	reason := strings.TrimSpace(in.Reason)
	if len(reason) > maxHoldReason {
		return nil, false, fmt.Errorf("%w: reason is longer than %d bytes", domain.ErrValidation, maxHoldReason)
	}
	now := time.Now()
	h := &domain.Hold{
		ID: newID("hld"), TargetKind: in.TargetKind, TargetID: in.TargetID, State: domain.HoldAccepted,
		Actor: in.Actor, Delegate: in.Delegate, Reason: reason, Origin: domain.HoldOriginFlow,
		CreatedAt: now, UpdatedAt: now,
	}
	stored, created, err := s.store.CreateHold(ctx, h)
	if err != nil {
		return nil, false, err
	}
	if created {
		s.recordHoldAudit(ctx, holdAudit(domain.AuditEventHoldCreated, stored, in.Actor, in.Delegate, ""), stored)
	}
	return stored, created, nil
}

// GetHold returns a hold by ID.
func (s *Service) GetHold(ctx context.Context, id string) (*domain.Hold, error) {
	return s.store.GetHold(ctx, id)
}

// ActiveHold returns a target's open hold, or nil when it has none.
func (s *Service) ActiveHold(ctx context.Context, kind, id string) (*domain.Hold, error) {
	if err := domain.ValidateHoldTarget(kind, id); err != nil {
		return nil, err
	}
	h, err := s.store.ActiveHold(ctx, kind, id)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return h, nil
}

// ReleaseHold releases a hold of the given generation. A stale generation or
// a released hold is a *domain.HoldConflictError.
func (s *Service) ReleaseHold(ctx context.Context, id string, generation uint32, by, delegate domain.HoldActor) (*domain.Hold, error) {
	before, err := s.store.GetHold(ctx, id)
	if err != nil {
		return nil, err
	}
	h, err := s.store.ReleaseHold(ctx, id, generation, by, delegate, time.Now())
	if err != nil {
		return nil, err
	}
	s.recordHoldAudit(ctx, holdAudit(domain.AuditEventHoldReleased, h, by, delegate, before.State), h)
	return h, nil
}

func holdAudit(ty domain.AuditEventType, h *domain.Hold, actor, delegate domain.HoldActor, previous string) domain.AuditEvent {
	p := map[string]any{
		"hold_id": h.ID, "target": h.Target(), "generation": h.Generation, "state": h.State,
		"actor": actor, "origin": h.Origin,
	}
	if !delegate.IsZero() {
		p["delegate"] = delegate
	}
	if previous != "" {
		p["previous_state"] = previous
	}
	if h.TargetKind == domain.HoldTargetWorker {
		p["work_item_id"] = strings.TrimPrefix(h.TargetID, "wkr_")
	}
	return domain.AuditEvent{Type: ty, AgentID: h.TargetID, AgentName: actor.Username, Payload: mustMarshalJSON(p)}
}

// recordHoldAudit files a worker's hold events under its work item's instance.
func (s *Service) recordHoldAudit(ctx context.Context, e domain.AuditEvent, h *domain.Hold) {
	var inst *domain.WorkflowInstance
	if h.TargetKind == domain.HoldTargetWorker {
		if item, err := s.store.GetWorkItem(ctx, strings.TrimPrefix(h.TargetID, "wkr_")); err == nil {
			e.WorkflowID = item.InstanceID
			inst, _ = s.store.GetInstance(ctx, item.InstanceID)
		}
	}
	s.recordAudit(ctx, inst, e)
}

// WorkerNames lists every instance's runtime worker_identity and
// routing_agent: the names workers run as. Holds count them as agents
// whatever Hive says.
func (s *Service) WorkerNames(ctx context.Context) ([]string, error) {
	list, err := s.store.ListInstances(ctx, "")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, li := range list {
		// The list leaves out integration configs.
		inst, err := s.store.GetInstance(ctx, li.ID)
		if err != nil {
			return nil, err
		}
		cfg, ok := runtimeConfig(inst)
		if !ok {
			continue
		}
		for _, n := range cfg.WorkerIdentity {
			if n = strings.TrimSpace(n); n != "" {
				names = append(names, n)
			}
		}
		if n := strings.TrimSpace(cfg.RoutingAgent); n != "" {
			names = append(names, n)
		}
	}
	return names, nil
}
