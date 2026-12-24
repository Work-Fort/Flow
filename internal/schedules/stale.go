// SPDX-License-Identifier: Apache-2.0
package schedules

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// PendingWakes returns the agent's waiting wakes after afterSeq, in order.
// Wakes for a review that no longer waits, because the item left the step or
// is gone, are acknowledged instead of returned. Looking when the wakes are
// read, not when an item moves, covers every way an item moves, and a wake
// queued just after the move.
//
// A runner acknowledges a wake when it receives it, which may be long before
// the agent's next turn. From then on only the prompt can tell the agent to
// check the step (see workflow.WorkWake).
func (s *Service) PendingWakes(ctx context.Context, agentID string, afterSeq int64, now time.Time) ([]*domain.AgentWake, error) {
	wakes, err := s.cfg.Store.ListPendingAgentWakes(ctx, agentID, afterSeq, now)
	if err != nil {
		return nil, err
	}
	var out []*domain.AgentWake
	for _, w := range wakes {
		if !s.reviewOver(ctx, w) {
			out = append(out, w)
			continue
		}
		if _, err := s.cfg.Store.AckAgentWake(ctx, w.WakeID, now); err != nil && !errors.Is(err, domain.ErrNotFound) {
			log.Warn("schedules: stale wake not acknowledged", "wake", w.WakeID, "err", err)
		}
		log.Info("schedules: wake dropped: its review is over", "wake", w.WakeID, "agent", agentID, "work_item", w.WorkItemID)
	}
	return out, nil
}

// reviewOver reports whether w asks for a review of an item that is no longer
// at the step. An assignment holds at every step, so its wakes stay. When the
// item cannot be read, the wake stays too.
func (s *Service) reviewOver(ctx context.Context, w *domain.AgentWake) bool {
	if s.cfg.Items == nil || w.Reason != domain.WakeReasonWork || w.WorkItemID == "" {
		return false
	}
	var about struct {
		Event  string `json:"event"`
		StepID string `json:"step_id"`
	}
	if json.Unmarshal(w.Context, &about) != nil || about.Event != domain.WorkWakeReview || about.StepID == "" {
		return false
	}
	item, err := s.cfg.Items.GetWorkItem(ctx, w.WorkItemID)
	if err != nil {
		return errors.Is(err, domain.ErrNotFound)
	}
	return item.CurrentStepID != about.StepID
}
