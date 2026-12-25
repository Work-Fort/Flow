// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"fmt"

	"github.com/charmbracelet/log"
	"google.golang.org/protobuf/types/known/structpb"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"

	"github.com/Work-Fort/Flow/internal/schedules"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// workWakes queues the wakes of agents that work waits for.
type workWakes struct{ s *schedules.Service }

// wakeForRule queues the wake of a rule's wake action. The rule, not the caller
// who caused its event, decides whom it wakes, so it may wake that caller too.
// Outside accounts still wake nobody.
func (q workWakes) wakeForRule(ctx context.Context, w workflow.RuleWake) error {
	if externalCaller(ctx) {
		log.Info("rule wake skipped: an outside account caused it", "agent", w.AgentID, "instance", w.InstanceID, "rule", w.Rule, "work_item", w.WorkItemID)
		return nil
	}
	fields := map[string]any{"event": w.Event, "rule": w.Rule, "instance_id": w.InstanceID}
	if w.WorkItemID != "" {
		fields["work_item_id"], fields["step_id"] = w.WorkItemID, w.StepID
	}
	wctx, err := structpb.NewStruct(fields)
	if err != nil {
		return fmt.Errorf("wake context: %w", err)
	}
	_, err = q.s.EnqueueWorkWake(ctx, &flowv1.AgentWake{WakeId: w.WakeID, AgentId: w.AgentID, Name: w.Name, Prompt: w.Prompt, Context: wctx})
	return err
}

// wake queues w. Agents are not woken for what they did themselves, nor by
// outside accounts (see refuseExternal).
func (q workWakes) wake(ctx context.Context, w workflow.WorkWake) {
	if externalCaller(ctx) || isSelf(ctx, w.AgentID) {
		return
	}
	wctx, err := structpb.NewStruct(map[string]any{
		"event": w.Event, "work_item_id": w.WorkItemID, "instance_id": w.InstanceID, "step_id": w.StepID,
	})
	if err == nil {
		_, err = q.s.EnqueueWorkWake(ctx, &flowv1.AgentWake{AgentId: w.AgentID, Name: w.Name, Prompt: w.Prompt, Context: wctx})
	}
	if err != nil {
		log.Warn("work wake not queued", "agent", w.AgentID, "work_item", w.WorkItemID, "err", err)
	}
}
