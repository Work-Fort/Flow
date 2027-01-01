// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Flow/internal/workflow"
)

// approveRequest is the caller's approval of an item. named is the approver the
// client named, if any (see namedActor).
func approveRequest(ctx context.Context, svc *workflow.Service, authz *AuthzService, itemID, named string) workflow.ApproveRequest {
	return workflow.ApproveRequest{
		WorkItemID: itemID,
		AgentID:    namedActor(ctx, named),
		CallerID:   callerID(ctx),
		AuthMethod: callerAuthMethod(ctx),
		Groups:     callerGroups(ctx),
		Approver:   approverOf(ctx, svc),
		Actor:      actionActor(ctx, authz, true),
	}
}

// approverOf is the authenticated caller as a principal.
func approverOf(ctx context.Context, svc *workflow.Service) workflow.Approver {
	id, ok := flowauth.IdentityFromContext(ctx)
	if !ok {
		return workflow.Approver{}
	}
	person := id.AuthMethod == workflow.AuthMethodOIDC && !id.Agent
	who := svc.ApproverOf(ctx, id.Subject, id.CanonicalName(), person, id.External)
	_, notSignedIn := signedInPerson(ctx)
	who.Verified = notSignedIn == nil || hasAgentCredential(id) && who.Kind == workflow.ApproverAgent
	return who
}

// linkCaller is the authenticated caller, for the removal of links.
func linkCaller(ctx context.Context, svc *workflow.Service) workflow.LinkCaller {
	return workflow.LinkCaller{Name: callerID(ctx), AuthMethod: callerAuthMethod(ctx), Groups: callerGroups(ctx), Approver: approverOf(ctx, svc)}
}

// rejectRequest is approveRequest for a rejection.
func rejectRequest(ctx context.Context, svc *workflow.Service, itemID, named string) workflow.RejectRequest {
	return workflow.RejectRequest{
		WorkItemID: itemID,
		AgentID:    namedActor(ctx, named),
		CallerID:   callerID(ctx),
		AuthMethod: callerAuthMethod(ctx),
		Groups:     callerGroups(ctx),
		Approver:   approverOf(ctx, svc),
	}
}

// itemGateOutput is a flowv1.ItemGate as ProtoJSON.
type itemGateOutput struct {
	ContentType string `header:"Content-Type"`
	Body        []byte
}

// gateSubjectToProto returns nil for nil: the gate has no subject.
func gateSubjectToProto(g *domain.GateSubject) *flowv1.ApprovalSubject {
	if g == nil {
		return nil
	}
	out := &flowv1.ApprovalSubject{Kind: g.Kind, Ref: g.Ref, Digest: g.Digest}
	for _, d := range g.Details {
		out.Details = append(out.Details, &flowv1.ApprovalSubjectDetail{Key: d.Key, Label: d.Label, Value: d.Value})
	}
	return out
}

func registerItemGateRoute(api huma.API, svc *workflow.Service, authz *AuthzService) {
	huma.Register(api, huma.Operation{
		OperationID: "get-work-item-gate",
		Method:      http.MethodGet,
		Path:        "/v1/items/{id}/gate",
		Summary:     "What an approval at a work item's current gate is for, and whether the caller may approve or reject",
		Description: "Uses the same checks as approving and rejecting, which still check every decision on their own. Says nothing about who else may decide.",
		Tags:        []string{"Approvals"},
		Responses: map[string]*huma.Response{"200": {
			Description: "workfort.flow.v1.ItemGate as ProtoJSON; false fields are left out",
			Content:     map[string]*huma.MediaType{"application/json": {Schema: &huma.Schema{Type: huma.TypeObject}}},
		}},
	}, func(ctx context.Context, input *IDPathInput) (*itemGateOutput, error) {
		project := authz.ResolveWorkItemProject(ctx, input.ID)
		if err := requireAuthz(ctx, authz, "work_item:read", project); err != nil {
			return nil, err
		}
		may, err := svc.GateDecisions(ctx, input.ID, approveRequest(ctx, svc, authz, input.ID, ""), rejectRequest(ctx, svc, input.ID, ""))
		if err != nil {
			return nil, mapDomainErr(err)
		}
		gate := &flowv1.ItemGate{Subject: gateSubjectToProto(may.Subject), RequireSignature: may.RequireSignature}
		// Approving and rejecting need work_item:transition first.
		if requireAuthz(ctx, authz, policy.CapWorkItemTransition, project) == nil {
			gate.CanApprove, gate.CanReject = may.CanApprove, may.CanReject
		}
		body, err := wire.Marshal(gate)
		if err != nil {
			return nil, err
		}
		return &itemGateOutput{ContentType: "application/json", Body: body}, nil
	})
}
