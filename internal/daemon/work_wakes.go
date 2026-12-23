// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"

	"github.com/charmbracelet/log"
	"google.golang.org/protobuf/types/known/structpb"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"

	"github.com/Work-Fort/Flow/internal/schedules"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// workWakes queues the wakes of agents that work waits for.
type workWakes struct{ s *schedules.Service }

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
