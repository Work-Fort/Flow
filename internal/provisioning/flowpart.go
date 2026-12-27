// SPDX-License-Identifier: Apache-2.0
package provisioning

import (
	"context"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
)

// FlowPart creates and removes Flow's own part of a run: its project and board.
// Callers authorized the caller and the actor of the context before. caller is
// the authenticated service, part of the replay key; a run of this Flow uses
// SelfCaller. Refusals are *Error.
type FlowPart interface {
	ProvisionProject(ctx context.Context, caller string, req *flowv1.ProvisionFlowProjectRequest) (resp *flowv1.ProvisionFlowProjectResponse, created bool, err error)
	ProvisionInstance(ctx context.Context, caller string, req *flowv1.ProvisionWorkflowInstanceRequest) (resp *flowv1.ProvisionWorkflowInstanceResponse, created bool, err error)
	DeleteProject(ctx context.Context, caller string, req *flowv1.ConditionalDeleteFlowProjectRequest) (*flowv1.ConditionalDeleteFlowProjectResponse, error)
	DeleteInstance(ctx context.Context, caller string, req *flowv1.ConditionalDeleteWorkflowInstanceRequest) (*flowv1.ConditionalDeleteWorkflowInstanceResponse, error)
	// EnableInstance lets a board of a run that succeeded start work.
	EnableInstance(ctx context.Context, instanceID string) error
}

// SelfCaller is the caller of the calls that this Flow makes to itself.
const SelfCaller = "service-flow"
