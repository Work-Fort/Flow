// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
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
// (workfort.flow.v1/project_provisioning.proto) for other services, which
// services tells from other callers.
func registerFlowPartRoutes(mux *http.ServeMux, store domain.Store, authz *AuthzService, services *HoldControl, part provisioning.FlowPart) {
	guard := delegationGuard{store: store, authz: authz, services: services}
	mux.HandleFunc("POST /v1/provisioning/projects", func(w http.ResponseWriter, r *http.Request) {
		req := &flowv1.ProvisionFlowProjectRequest{}
		guard.serve(w, r, policy.CapProvisioningDelegateCreate, req, req.GetHiveProjectId, http.StatusCreated, func(ctx context.Context, caller string) (proto.Message, error) {
			resp, _, err := part.ProvisionProject(ctx, caller, req)
			return resp, err
		})
	})
	mux.HandleFunc("POST /v1/provisioning/instances", func(w http.ResponseWriter, r *http.Request) {
		req := &flowv1.ProvisionWorkflowInstanceRequest{}
		guard.serve(w, r, policy.CapProvisioningDelegateCreate, req, req.GetHiveProjectId, http.StatusCreated, func(ctx context.Context, caller string) (proto.Message, error) {
			resp, _, err := part.ProvisionInstance(ctx, caller, req)
			return resp, err
		})
	})
	mux.HandleFunc("POST /v1/provisioning/projects/{id}/conditional-delete", func(w http.ResponseWriter, r *http.Request) {
		req := &flowv1.ConditionalDeleteFlowProjectRequest{}
		guard.serve(w, r, policy.CapProvisioningDelegateCleanup, req, nil, http.StatusOK, func(ctx context.Context, caller string) (proto.Message, error) {
			if err := samePathID(r, req.GetProjectId()); err != nil {
				return nil, err
			}
			return part.DeleteProject(ctx, caller, req)
		})
	})
	mux.HandleFunc("POST /v1/provisioning/instances/{id}/conditional-delete", func(w http.ResponseWriter, r *http.Request) {
		req := &flowv1.ConditionalDeleteWorkflowInstanceRequest{}
		guard.serve(w, r, policy.CapProvisioningDelegateCleanup, req, nil, http.StatusOK, func(ctx context.Context, caller string) (proto.Message, error) {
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

// delegationGuard checks the calls of the routes above.
type delegationGuard struct {
	store    domain.Store
	authz    *AuthzService
	services *HoldControl
}

// serve authorizes a delegated call and runs it: the caller must be a service
// that has capability on exactly the team of the context, from the policy or from a
// setup grant, and the person of
// the context must have the right to set up projects. hiveProject, if not nil,
// names the Hive project, which must belong to the team. A replay is checked
// like a first call.
func (g delegationGuard) serve(w http.ResponseWriter, r *http.Request, capability string, req delegatedRequest, hiveProject func() string, status int, run func(ctx context.Context, caller string) (proto.Message, error)) {
	ctx := r.Context()
	id, _ := flowauth.IdentityFromContext(ctx)
	caller := id.CanonicalName()
	refuse := func(err error) {
		if provisioning.CodeOf(err) == commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_DELEGATION_DENIED {
			recordProvisioningAudit(ctx, g.store, domain.AuditEventProvisioningRefused, caller, req.GetContext(), map[string]any{"route": r.Pattern})
		}
		writeProvisioningErr(w, err)
	}
	service, err := g.services.delegateService(ctx)
	if errors.Is(err, errHoldCallerUnknown) {
		refuse(provisioning.Errorf(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_UNAVAILABLE, "Flow can't check yet whether this caller is a service, try again"))
		return
	}
	if err != nil {
		refuse(delegationDenied())
		return
	}
	if err := readProvisioning(w, r, req); err != nil {
		refuse(err)
		return
	}
	c := req.GetContext()
	err = checkExecution(c, req.GetIdempotencyKey())
	if err == nil {
		project := ""
		if hiveProject != nil {
			project = hiveProject() // an empty one is refused later
		}
		err = g.authorize(ctx, service, capability, c, project)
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

// delegatesSomewhere reports whether a rule gives service capability on any team.
func (a *AuthzService) delegatesSomewhere(service flowauth.Identity, capability string) bool {
	return a.current().CanAnywhere(service.Subject, "", nil, capability, policy.ProjectRef{})
}

// mayDelegateFor reports whether a rule gives service capability on exactly the
// team teamID. Not Authorize: a bootstrap admin or a member of a group is no
// delegate, and without a policy nobody is.
func (a *AuthzService) mayDelegateFor(service flowauth.Identity, capability, teamID string) bool {
	return teamID != "" && a.current().Can(service.Subject, "", nil, capability, policy.ProjectRef{Team: teamID}, policy.ProjectRef{})
}
