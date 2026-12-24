// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"maps"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestRecordInstanceMove(t *testing.T) {
	ctx := context.Background()
	f := newWorkerFixture(t, `{}`, `{}`, false)
	inst, err := f.store.GetInstance(ctx, "ins_wk")
	if err != nil {
		t.Fatal(err)
	}
	f.svc.RecordInstanceMove(ctx, inst, "kaz") // not moved: no event
	inst.Move = &domain.InstanceMove{FromTeamID: "t1", FromProjectID: "prj_1", TeamID: "t2"}
	f.svc.RecordInstanceMove(ctx, inst, "kaz")

	evs, err := f.store.ListAuditEventsFiltered(ctx, domain.AuditFilter{WorkflowID: "ins_wk", EventType: string(domain.AuditEventInstanceMoved)})
	if err != nil || len(evs) != 1 {
		t.Fatalf("instance_moved events = %+v, err %v; want 1", evs, err)
	}
	var got map[string]string
	if err := json.Unmarshal(evs[0].Payload, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"instance_id": "ins_wk", "instance_key": inst.Key, "actor": "kaz",
		"old_team_id": "t1", "new_team_id": "t2", "old_project_id": "prj_1", "new_project_id": ""}
	if !maps.Equal(got, want) || evs[0].AgentID != "kaz" {
		t.Errorf("payload = %v by %q, want %v", got, evs[0].AgentID, want)
	}
}
