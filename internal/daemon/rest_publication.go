// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/charmbracelet/log"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/provisioning"
	"github.com/Work-Fort/Flow/internal/publication"
	"github.com/Work-Fort/Flow/internal/wiremap"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// actionActor names the caller for the merge policy and for Combine, or returns
// nil if nobody is signed in. Only the credential counts: a person is their
// token, and an agent the client certificate or the key that is made for it. A
// caller who is neither has no issuer, and is refused when another service would
// act for them. direct is false on ways that agents use (MCP): nobody counts as
// a person there.
func actionActor(ctx context.Context, authz *AuthzService, direct bool) *workflow.ActionActor {
	id, ok := flowauth.IdentityFromContext(ctx)
	if !ok {
		return nil
	}
	if _, err := signedInPerson(ctx); err == nil && direct {
		return &workflow.ActionActor{Issuer: id.Issuer, Subject: id.Subject, Person: true, Check: func(context.Context, *domain.WorkflowInstance) error {
			return checkCredentialScope(id)
		}}
	}
	if !hasAgentCredential(id) {
		return &workflow.ActionActor{Subject: id.Subject, Check: func(context.Context, *domain.WorkflowInstance) error {
			return fmt.Errorf("%w: only a person who is signed in directly, or an agent with its certificate or a key made for it, may do this. If this is an agent's key, create a new one for its Hive agent ID", domain.ErrMissingRight)
		}}
	}
	return &workflow.ActionActor{Issuer: flowauth.AgentIssuer, Subject: id.Subject, Check: func(ctx context.Context, inst *domain.WorkflowInstance) error {
		return authz.checkAgentActs(ctx, id, inst)
	}}
}

// hasAgentCredential reports whether id's credential can stand for the agent
// whose ID is id.Subject. Hive decides whether there is such an agent.
func hasAgentCredential(id flowauth.Identity) bool {
	return !id.External && id.Subject != "" && (id.AuthMethod == "mtls" || id.AuthMethod == "key" && id.AgentKey)
}

func checkCredentialScope(id flowauth.Identity) error {
	if id.RestrictedScope != "" {
		return fmt.Errorf("%w: it doesn't allow this action", domain.ErrCredentialRestricted)
	}
	return nil
}

// checkAgentActs checks that id is an agent of Hive and that its credential
// allows an action in inst. Combine isn't told of a key's restrictions, so what
// can't be checked here is refused.
func (a *AuthzService) checkAgentActs(ctx context.Context, id flowauth.Identity, inst *domain.WorkflowInstance) error {
	agent, err := a.isHiveAgent(ctx, id.Subject)
	if err != nil {
		return fmt.Errorf("check the agent in hive: %w", err)
	}
	if !agent {
		return fmt.Errorf("%w: Hive has no agent with the ID of this credential", domain.ErrMissingRight)
	}
	if err := checkCredentialScope(id); err != nil {
		return err
	}
	if id.Project != "" {
		// A key has its project's name. One that no project has can't be checked.
		if p := a.ResolveProjectByName(ctx, id.Project); p.ID == "" || p.ID != inst.ProjectID {
			return fmt.Errorf("%w: this key is only for another project", domain.ErrCredentialRestricted)
		}
	}
	return nil
}

// isHiveAgent reports whether Hive has an enabled agent with exactly this ID. A
// username is no ID.
func (a *AuthzService) isHiveAgent(ctx context.Context, agentID string) (bool, error) {
	if a == nil || a.principals == nil || agentID == "" {
		return false, nil
	}
	list, err := a.principals.ListPrincipals(ctx)
	if errors.Is(err, domain.ErrNotFound) {
		return false, nil // a Hive without a directory
	}
	return slices.ContainsFunc(list, func(p domain.Principal) bool {
		return p.Kind == "agent" && p.Principal == agentID && p.Enabled
	}), err
}

// keyForAgent reports whether a new key for principal is an agent's: Hive has
// that agent, and no person has the name. Without an answer the key is no
// agent's, which only takes rights away.
func (a *AuthzService) keyForAgent(ctx context.Context, principal string) bool {
	agent, err := a.isHiveAgent(ctx, principal)
	if err != nil {
		log.Warn("new key isn't marked as an agent's: hive's directory can't be read, so it can't merge or publish through Combine", "principal", principal, "err", err)
	}
	if err != nil || !agent {
		return false
	}
	list, err := a.principals.ListPrincipals(ctx)
	return err == nil && !slices.ContainsFunc(list, func(p domain.Principal) bool {
		return p.Kind != "agent" && (strings.EqualFold(p.Principal, principal) || strings.EqualFold(p.Username, principal))
	})
}

const codeInvalidContext = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_INVALID_CONTEXT

// publicationAPI serves the policies of an instance and the publication of an
// item (workfort.flow.v1/publication.proto).
type publicationAPI struct {
	store domain.Store
	authz *AuthzService
	pub   *publication.Service
}

func registerPublicationRoutes(mux *http.ServeMux, store domain.Store, authz *AuthzService, pub *publication.Service) {
	a := publicationAPI{store: store, authz: authz, pub: pub}
	mux.HandleFunc("GET /v1/instances/{id}/publication-policy", a.getPublicationPolicy)
	mux.HandleFunc("PUT /v1/instances/{id}/publication-policy", a.setPublicationPolicy)
	mux.HandleFunc("POST /v1/instances/{id}/publication-policy/revoke", a.revoke)
	mux.HandleFunc("GET /v1/instances/{id}/merge-policy", a.getMergePolicy)
	mux.HandleFunc("PUT /v1/instances/{id}/merge-policy", a.setMergePolicy)
	mux.HandleFunc("GET /v1/items/{id}/publication", a.getItem)
}

// instance returns the ID of the instance in the path, if the caller may read it.
func (a publicationAPI) instance(r *http.Request, capability string) (string, error) {
	ctx := r.Context()
	id := instanceIDOf(ctx, a.store, r.PathValue("id"))
	if err := a.authz.Authorize(ctx, capability, a.authz.ResolveInstanceProject(ctx, id)); err != nil {
		return "", err
	}
	_, err := a.store.GetInstance(ctx, id)
	return id, err
}

// change is instance for a change: only a person, signed in directly, makes one.
func (a publicationAPI) change(r *http.Request) (string, flowauth.Identity, error) {
	person, err := signedInPerson(r.Context())
	if err != nil {
		return "", person, err
	}
	id, err := a.instance(r, "instance:write")
	return id, person, err
}

func (a publicationAPI) getPublicationPolicy(w http.ResponseWriter, r *http.Request) {
	id, err := a.instance(r, policy.CapInstanceRead)
	if err != nil {
		writeProvisioningErr(w, err)
		return
	}
	p, err := a.store.GetPublicationPolicy(r.Context(), id)
	if err != nil {
		writeProvisioningErr(w, err)
		return
	}
	writeProvisioning(w, http.StatusOK, wiremap.PublicationPolicyToProto(p))
}

func (a publicationAPI) setPublicationPolicy(w http.ResponseWriter, r *http.Request) {
	id, person, err := a.change(r)
	if err != nil {
		writeProvisioningErr(w, err)
		return
	}
	var req flowv1.SetPublicationPolicyRequest
	if err := readProvisioning(w, r, &req); err != nil {
		writeProvisioningErr(w, err)
		return
	}
	if err := checkPublicationPolicy(&req); err != nil {
		writeProvisioningErr(w, err)
		return
	}
	next := &domain.PublicationPolicy{ApprovalMode: domain.PublicationApprovalMode(req.ApprovalMode), Target: wiremap.PublicationTargetFromProto(req.Target),
		PublishGrantID: req.PublishGrantId, PublishGrantRevision: req.PublishGrantRevision}
	if req.ApprovalMode == flowv1.PublicationApprovalMode_PUBLICATION_APPROVAL_MODE_LEAD_REVIEWED {
		next.ConsentedByIssuer, next.ConsentedBySubject, next.ConsentedAt = person.Issuer, person.Subject, time.Now().UTC()
	}
	p, err := a.store.SetPublicationPolicy(r.Context(), id, req.GetExpectedRevision(), next)
	if err != nil {
		writeProvisioningErr(w, err)
		return
	}
	writeProvisioning(w, http.StatusOK, wiremap.PublicationPolicyToProto(p))
}

// checkPublicationPolicy checks what doesn't depend on the stored policies.
func checkPublicationPolicy(req *flowv1.SetPublicationPolicyRequest) error {
	bad := func(msg string) error { return provisioning.Errorf(codeInvalidContext, "%s", msg) }
	if req.ExpectedRevision == nil {
		return bad("expected_revision is required")
	}
	lead := req.ApprovalMode == flowv1.PublicationApprovalMode_PUBLICATION_APPROVAL_MODE_LEAD_REVIEWED
	if !lead && req.ApprovalMode != flowv1.PublicationApprovalMode_PUBLICATION_APPROVAL_MODE_HUMAN_EACH_CHANGE {
		return bad("approval_mode is not one that can be set")
	}
	t := req.Target
	switch {
	case (req.PublishGrantId == "") != (req.PublishGrantRevision == 0), req.PublishGrantRevision < 0:
		return bad("publish_grant_id and publish_grant_revision go together")
	case (t == nil) != (req.PublishGrantId == ""):
		return bad("target and publish_grant_id go together")
	case t == nil && lead:
		return bad("standing consent needs a target and a grant")
	case t == nil:
		return nil
	case t.Provider == "" || t.UpstreamRepoId == "" || t.UpstreamBaseRef == "" || t.PublishingAccountId == "" || t.Visibility == "":
		return bad("the target needs provider, upstream_repo_id, upstream_base_ref, publishing_account_id and visibility")
	case t.ForkRepoId == "" && (t.ForkVerified || t.ForkName != "" || t.ForkVisibility != ""):
		return bad("the target describes a fork without fork_repo_id")
	case t.ForkRepoId != "" && (!t.ForkVerified || t.ForkVisibility == ""):
		return bad("a fork must be verified and have its visibility")
	case t.ForkRepoId != "" && t.ForkRepoId == t.UpstreamRepoId:
		return bad("the fork is the upstream itself")
	}
	return nil
}

func (a publicationAPI) revoke(w http.ResponseWriter, r *http.Request) {
	id, person, err := a.change(r)
	if err != nil {
		writeProvisioningErr(w, err)
		return
	}
	var req flowv1.RevokePublicationConsentRequest
	if err := readProvisioning(w, r, &req); err != nil {
		writeProvisioningErr(w, err)
		return
	}
	if !provisioning.ValidKey(req.IdempotencyKey) {
		writeProvisioningErr(w, provisioning.Errorf(codeInvalidContext, "idempotency_key is required"))
		return
	}
	p, err := a.pub.Revoke(r.Context(), id, req.IdempotencyKey, workflow.ActionActor{Issuer: person.Issuer, Subject: person.Subject, Person: true})
	if err != nil {
		writeProvisioningErr(w, err)
		return
	}
	writeProvisioning(w, http.StatusOK, wiremap.PublicationPolicyToProto(p))
}

func (a publicationAPI) getMergePolicy(w http.ResponseWriter, r *http.Request) {
	id, err := a.instance(r, policy.CapInstanceRead)
	if err != nil {
		writeProvisioningErr(w, err)
		return
	}
	p, err := a.store.GetMergePolicy(r.Context(), id)
	if err != nil {
		writeProvisioningErr(w, err)
		return
	}
	writeProvisioning(w, http.StatusOK, wiremap.InstanceMergePolicyToProto(p))
}

func (a publicationAPI) setMergePolicy(w http.ResponseWriter, r *http.Request) {
	id, _, err := a.change(r)
	if err != nil {
		writeProvisioningErr(w, err)
		return
	}
	var req flowv1.SetInstanceMergePolicyRequest
	if err := readProvisioning(w, r, &req); err != nil {
		writeProvisioningErr(w, err)
		return
	}
	switch req.MergePolicy {
	case commonv1.MergePolicy_MERGE_POLICY_LEAD_APPROVES, commonv1.MergePolicy_MERGE_POLICY_HUMAN_ONLY, commonv1.MergePolicy_MERGE_POLICY_UPSTREAM_ONLY:
	default:
		writeProvisioningErr(w, provisioning.Errorf(codeInvalidContext, "merge_policy is not one that can be set"))
		return
	}
	if req.ExpectedRevision == nil {
		writeProvisioningErr(w, provisioning.Errorf(codeInvalidContext, "expected_revision is required"))
		return
	}
	p, err := a.store.SetMergePolicy(r.Context(), id, req.GetExpectedRevision(), domain.MergePolicy(req.MergePolicy))
	if err != nil {
		writeProvisioningErr(w, err)
		return
	}
	writeProvisioning(w, http.StatusOK, wiremap.InstanceMergePolicyToProto(p))
}

func (a publicationAPI) getItem(w http.ResponseWriter, r *http.Request) {
	ctx, id := r.Context(), r.PathValue("id")
	if err := a.authz.Authorize(ctx, policy.CapWorkItemRead, a.authz.ResolveWorkItemProject(ctx, id)); err != nil {
		writeProvisioningErr(w, err)
		return
	}
	if _, err := a.store.GetWorkItem(ctx, id); err != nil {
		writeProvisioningErr(w, err)
		return
	}
	p, _, err := a.store.GetItemPublication(ctx, id)
	if errors.Is(err, domain.ErrNotFound) {
		p, err = &domain.WorkItemPublication{WorkItemID: id, State: domain.PublicationStateWaitingForApproval}, nil
	}
	if err != nil {
		writeProvisioningErr(w, err)
		return
	}
	writeProvisioning(w, http.StatusOK, wiremap.WorkItemPublicationToProto(p))
}

// publicationInterval is how often pending revocations are repeated.
const publicationInterval = 30 * time.Second
