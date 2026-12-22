// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Flow/internal/workflow"
)

// approveRequest is the caller's approval of an item. named is the approver the
// client named, if any (see namedActor).
func approveRequest(ctx context.Context, itemID, named string) workflow.ApproveRequest {
	return workflow.ApproveRequest{
		WorkItemID: itemID,
		AgentID:    namedActor(ctx, named),
		CallerID:   callerID(ctx),
		AuthMethod: callerAuthMethod(ctx),
		Groups:     callerGroups(ctx),
	}
}

// rejectRequest is approveRequest for a rejection.
func rejectRequest(ctx context.Context, itemID, named string) workflow.RejectRequest {
	return workflow.RejectRequest{
		WorkItemID: itemID,
		AgentID:    namedActor(ctx, named),
		CallerID:   callerID(ctx),
		AuthMethod: callerAuthMethod(ctx),
		Groups:     callerGroups(ctx),
	}
}

// itemGateOutput is a flowv1.WorkItemGate as ProtoJSON.
type itemGateOutput struct {
	ContentType string `header:"Content-Type"`
	Body        []byte
}

func registerItemGateRoute(api huma.API, svc *workflow.Service, authz *AuthzService) {
	huma.Register(api, huma.Operation{
		OperationID: "get-work-item-gate",
		Method:      http.MethodGet,
		Path:        "/v1/items/{id}/gate",
		Summary:     "Whether the caller may approve or reject a work item at its current gate",
		Description: "Uses the same checks as approving and rejecting, which still check every decision on their own. Says nothing about who else may decide.",
		Tags:        []string{"Approvals"},
		Responses: map[string]*huma.Response{"200": {
			Description: "workfort.flow.v1.WorkItemGate as ProtoJSON; false fields are left out",
			Content:     map[string]*huma.MediaType{"application/json": {Schema: &huma.Schema{Type: huma.TypeObject}}},
		}},
	}, func(ctx context.Context, input *IDPathInput) (*itemGateOutput, error) {
		project := authz.ResolveWorkItemProject(ctx, input.ID)
		if err := requireAuthz(ctx, authz, "work_item:read", project); err != nil {
			return nil, err
		}
		may, err := svc.GateDecisions(ctx, input.ID, approveRequest(ctx, input.ID, ""), rejectRequest(ctx, input.ID, ""))
		if err != nil {
			return nil, mapDomainErr(err)
		}
		gate := &flowv1.WorkItemGate{}
		// Approving and rejecting need work_item:write first.
		if requireAuthz(ctx, authz, "work_item:write", project) == nil {
			gate.CanApprove, gate.CanReject = may.CanApprove, may.CanReject
		}
		body, err := wire.Marshal(gate)
		if err != nil {
			return nil, err
		}
		return &itemGateOutput{ContentType: "application/json", Body: body}, nil
	})
}
