// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"net/http"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/danielgtaylor/huma/v2"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

type createWorkerToolVMInput struct {
	ID      string `path:"id" doc:"Work item ID"`
	RawBody []byte `contentType:"application/json"`
}

// registerWorkerToolVMRoute registers the only way to a tool VM's exec token. The
// token is in this answer and nowhere else.
func registerWorkerToolVMRoute(api huma.API, svc *workflow.Service, authz *AuthzService) {
	huma.Register(api, huma.Operation{
		OperationID: "create-worker-tool-vm",
		Method:      http.MethodPost,
		Path:        "/v1/items/{id}/worker/tool-vm",
		Summary:     "Get the tool VM of the item's current worker attempt, as that worker",
		Description: "The body is a workfort.flow.v1.CreateWorkerToolVmRequest as ProtoJSON. Only for the item's current worker, and only with tool_vm in the instance's runtime config. " +
			"The first call of an attempt creates the VM; a repeat returns the same one with a new exec token and revokes the earlier ones. " +
			"The token allows Nexus's exec calls in this VM only: treat it like a password. 409 while the worker is held, or if the attempt's VM was removed.",
		Tags:          []string{"Workers"},
		DefaultStatus: http.StatusCreated,
		Responses: map[string]*huma.Response{"201": {
			Description: "workfort.flow.v1.CreateWorkerToolVmResponse as ProtoJSON",
			Content:     map[string]*huma.MediaType{"application/json": {Schema: &huma.Schema{Type: huma.TypeObject}}},
		}},
		SkipValidateBody: true, // the Proto decoder checks the body
		Middlewares:      huma.Middlewares{withResponseController},
	}, func(ctx context.Context, input *createWorkerToolVMInput) (*workerJobOutput, error) {
		if err := requireAuthz(ctx, authz, policy.CapWorkItemTransition, authz.ResolveWorkItemProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		extendDeadlines(ctx, workflow.ToolVMBudget)
		var req flowv1.CreateWorkerToolVmRequest
		if err := wire.Unmarshal(input.RawBody, &req); err != nil {
			return nil, huma.Error400BadRequest("request body is not a CreateWorkerToolVmRequest: " + err.Error())
		}
		g, err := svc.CreateWorkerToolVM(ctx, workflow.WorkerToolVMRequest{
			WorkItemID: input.ID, CallerIDs: callerIDs(ctx), SpawnAttemptID: req.GetSpawnAttemptId(),
		})
		if err != nil {
			return nil, mapDomainErr(err)
		}
		out, err := newWorkerJobOutput(&flowv1.CreateWorkerToolVmResponse{
			VmId: g.VMID, VmName: g.VMName, Node: g.Node, ExecToken: g.Token, ExecTokenExpiresAt: timestamppb.New(g.ExpiresAt),
		})
		if err != nil {
			return nil, err
		}
		out.CacheControl = "private, no-store"
		return out, nil
	})
}
