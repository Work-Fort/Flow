// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RecordInstanceMove records the move that inst.Move describes, if any, in the
// audit log. The event belongs to the new project.
func (s *Service) RecordInstanceMove(ctx context.Context, inst *domain.WorkflowInstance, actor string) {
	mv := inst.Move
	if mv == nil {
		return
	}
	s.recordAudit(context.WithoutCancel(ctx), inst, domain.AuditEvent{Type: domain.AuditEventInstanceMoved, WorkflowID: inst.ID, AgentID: actor,
		Payload: mustMarshalJSON(map[string]any{
			"instance_id": inst.ID, "instance_key": inst.Key, "actor": actor,
			"old_team_id": mv.FromTeamID, "new_team_id": mv.TeamID,
			"old_project_id": mv.FromProjectID, "new_project_id": mv.ProjectID,
		})})
}
