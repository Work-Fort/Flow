// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"net/http"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"google.golang.org/protobuf/proto"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/provisioning"
)

// delegationContract names the delegated routes in the service manifest.
const delegationContract = "workfort.common.v1.delegation"

// delegatedRequest is a request of the routes below.
type delegatedRequest interface {
	proto.Message
	GetContext() *commonv1.DelegatedExecutionContext
	GetIdempotencyKey() string
}

// registerFlowPartRoutes adds Flow's own part of a provisioning run
// (workfort.flow.v1/project_provisioning.proto) for other services.
func registerFlowPartRoutes(mux *http.ServeMux, store domain.Store, authz *AuthzService, part provisioning.FlowPart) {
	mux.HandleFunc("POST /v1/provisioning/projects", func(w http.ResponseWriter, r *http.Request) {
		req := &flowv1.ProvisionFlowProjectRequest{}
		serveDelegated(w, r, store, authz, req, req.GetHiveProjectId, http.StatusCreated, func(ctx context.Context, caller string) (proto.Message, error) {
			resp, _, err := part.ProvisionProject(ctx, caller, req)
			return resp, err
		})
	})
	mux.HandleFunc("POST /v1/provisioning/instances", func(w http.ResponseWriter, r *http.Request) {
		req := &flowv1.ProvisionWorkflowInstanceRequest{}
		serveDelegated(w, r, store, authz, req, req.GetHiveProjectId, http.StatusCreated, func(ctx context.Context, caller string) (proto.Message, error) {
			resp, _, err := part.ProvisionInstance(ctx, caller, req)
			return resp, err
		})
	})
	mux.HandleFunc("POST /v1/provisioning/projects/{id}/conditional-delete", func(w http.ResponseWriter, r *http.Request) {
		req := &flowv1.ConditionalDeleteFlowProjectRequest{}
		serveDelegated(w, r, store, authz, req, nil, http.StatusOK, func(ctx context.Context, caller string) (proto.Message, error) {
			if err := samePathID(r, req.GetProjectId()); err != nil {
				return nil, err
			}
			return part.DeleteProject(ctx, caller, req)
		})
	})
	mux.HandleFunc("POST /v1/provisioning/instances/{id}/conditional-delete", func(w http.ResponseWriter, r *http.Request) {
		req := &flowv1.ConditionalDeleteWorkflowInstanceRequest{}
		serveDelegated(w, r, store, authz, req, nil, http.StatusOK, func(ctx context.Context, caller string) (proto.Message, error) {
			if err := samePathID(r, req.GetInstanceId()); err != nil {
				return nil, err
			}
			return part.DeleteInstance(ctx, caller, req)
		})
	})
}

func samePathID(r *http.Request, id string) error {
	if id == "" || r.PathValue("id") != id {
		return provisioning.Errorf(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_INVALID_CONTEXT, "the ID in the path is not the one in the body")
	}
	return nil
}

// serveDelegated authorizes a delegated call and runs it: the caller must be
// given the right to delegate, and the person of the context the right to set up
// projects. hiveProject, if not nil, names the Hive project, which must belong
// to the team. A replay is checked like a first call.
func serveDelegated(w http.ResponseWriter, r *http.Request, store domain.Store, authz *AuthzService, req delegatedRequest, hiveProject func() string, status int, run func(ctx context.Context, caller string) (proto.Message, error)) {
	ctx := r.Context()
	id, ok := flowauth.IdentityFromContext(ctx)
	caller := id.CanonicalName()
	refuse := func(err error) {
		if provisioning.CodeOf(err) == commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_DELEGATION_DENIED {
			recordProvisioningAudit(ctx, store, domain.AuditEventProvisioningRefused, caller, req.GetContext(), map[string]any{"route": r.Pattern})
		}
		writeProvisioningErr(w, err)
	}
	if !ok || caller == "" || authz.authorizeStrict(ctx, id, policy.CapProvisioningDelegate, policy.ProjectRef{}) != nil {
		refuse(delegationDenied())
		return
	}
	if err := readProvisioning(w, r, req); err != nil {
		refuse(err)
		return
	}
	c := req.GetContext()
	err := checkExecution(c, req.GetIdempotencyKey())
	if err == nil {
		err = authz.AuthorizeProvisioningActor(ctx, c.GetActorIssuer(), c.GetActorSubject(), c.GetTeamId())
	}
	if err == nil && hiveProject != nil && hiveProject() != "" { // an empty one is refused later
		err = authz.checkTeamProject(ctx, c.GetTeamId(), hiveProject())
	}
	var resp proto.Message
	if err == nil {
		resp, err = run(ctx, caller)
	}
	if err != nil {
		refuse(err)
		return
	}
	writeProvisioning(w, status, resp)
}
