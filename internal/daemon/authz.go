// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
)

// AuthzService enforces policy authorization across REST, webhook, and MCP
// handlers. While no policy is active, checks are skipped (local dev fallback).
type AuthzService struct {
	store     domain.Store
	policy    policy.Provider
	bootstrap []string
}

// NewAuthzService creates an AuthzService backed by store and pol.
// bootstrapAdmins hold every capability whatever the policy says.
func NewAuthzService(store domain.Store, pol policy.Provider, bootstrapAdmins ...string) *AuthzService {
	return &AuthzService{store: store, policy: pol, bootstrap: bootstrapAdmins}
}

func (a *AuthzService) current() *policy.Policy {
	if a == nil || a.policy == nil {
		return nil
	}
	return a.policy.Current()
}

// PolicyActive reports whether a policy governs authorization.
func (a *AuthzService) PolicyActive() bool {
	return a.current() != nil
}

// Authorize checks whether the authenticated caller in ctx holds capability on
// targetProject (empty for global operations). Returns nil immediately when no
// policy is active.
func (a *AuthzService) Authorize(ctx context.Context, capability, targetProject string) error {
	pol := a.current()
	if pol == nil {
		return nil
	}
	id, ok := flowauth.IdentityFromContext(ctx)
	if !ok {
		return fmt.Errorf("%w: missing authenticated identity", domain.ErrPermissionDenied)
	}
	if policy.IsBootstrapAdmin(a.bootstrap, id.Subject, id.Username) {
		return nil
	}
	callerProject := a.resolveCallerProject(ctx, id)
	if !pol.Can(id.Subject, id.Username, id.Groups, capability, targetProject, callerProject) {
		return fmt.Errorf("%w: principal %s lacks %s", domain.ErrPermissionDenied, id.CanonicalName(), capability)
	}
	return nil
}

// GuardKeyIdentity stops a caller without policy:super_admin from minting a
// key that would act as an administrator, which would bypass the two tiers. A
// name that gains rights through a prefix rule also needs policy:operate: such
// a key creates a new principal with those rights, as adding a rule would.
func (a *AuthzService) GuardKeyIdentity(ctx context.Context, principal, project string, groups []string) error {
	pol := a.current()
	if pol == nil || a.Authorize(ctx, policy.CapPolicySuperAdmin, "") == nil {
		return nil
	}
	privileged := policy.IsProtectedPrincipal(pol, a.bootstrap, principal) ||
		pol.Can(principal, principal, groups, policy.CapPolicyOperate, "", project)
	protected := policy.ProtectedGroups(pol)
	for _, g := range groups {
		privileged = privileged || protected[strings.TrimSpace(g)]
	}
	if privileged {
		return fmt.Errorf("%w: a key for a protected principal or group requires %s", domain.ErrPermissionDenied, policy.CapPolicySuperAdmin)
	}
	if pol.MatchesPrefixRule(principal) && a.Authorize(ctx, policy.CapPolicyOperate, "") != nil {
		return fmt.Errorf("%w: a key for a name matched by a prefix rule requires %s", domain.ErrPermissionDenied, policy.CapPolicyOperate)
	}
	return nil
}

// AuthorizeHTTP enforces capability for raw net/http handlers (webhooks, MCP),
// writing a 403 JSON error and returning false when denied.
func (a *AuthzService) AuthorizeHTTP(w http.ResponseWriter, r *http.Request, capability, targetProject string) bool {
	if err := a.Authorize(r.Context(), capability, targetProject); err != nil {
		status := http.StatusForbidden
		if errors.Is(err, domain.ErrPermissionDenied) {
			http.Error(w, `{"error":"forbidden"}`, status)
			return false
		}
		http.Error(w, `{"error":"authorization check failed"}`, http.StatusInternalServerError)
		return false
	}
	return true
}

func (a *AuthzService) resolveCallerProject(ctx context.Context, id flowauth.Identity) string {
	if id.Project != "" {
		return id.Project
	}
	if a.store == nil {
		return ""
	}
	for _, candidate := range []string{id.CanonicalName(), id.Subject} {
		if candidate == "" {
			continue
		}
		events, err := a.store.ListAuditEventsByAgent(ctx, candidate)
		if err != nil {
			continue
		}
		for i := len(events) - 1; i >= 0; i-- {
			switch events[i].Type {
			case domain.AuditEventAgentClaimed:
				return events[i].Project
			case domain.AuditEventAgentReleased:
				return ""
			}
		}
	}
	return ""
}

// ResolveProjectName resolves a project ID (or name fallback) to its canonical
// project name for policy evaluation. Returns "" if projectID is empty or not found.
func (a *AuthzService) ResolveProjectName(ctx context.Context, projectID string) string {
	if a == nil || a.store == nil || projectID == "" {
		return ""
	}
	p, err := a.store.GetProject(ctx, projectID)
	if err == nil && p != nil {
		return p.Name
	}
	return ""
}

// ResolveInstanceProjectName resolves an instance ID to its bound project name,
// returning "" if unbound or missing.
func (a *AuthzService) ResolveInstanceProjectName(ctx context.Context, instanceID string) string {
	if a == nil || a.store == nil || instanceID == "" {
		return ""
	}
	inst, err := a.store.GetInstance(ctx, instanceID)
	if err != nil || inst == nil || inst.ProjectID == "" {
		return ""
	}
	return a.ResolveProjectName(ctx, inst.ProjectID)
}

// ResolveWorkItemProjectName resolves a work item ID to its instance's bound
// project name, returning "" if unbound or missing.
func (a *AuthzService) ResolveWorkItemProjectName(ctx context.Context, workItemID string) string {
	if a == nil || a.store == nil || workItemID == "" {
		return ""
	}
	wi, err := a.store.GetWorkItem(ctx, workItemID)
	if err != nil || wi == nil {
		return ""
	}
	return a.ResolveInstanceProjectName(ctx, wi.InstanceID)
}

func requireAuthz(ctx context.Context, authz *AuthzService, capability, targetProject string) error {
	if authz == nil {
		return nil
	}
	if err := authz.Authorize(ctx, capability, targetProject); err != nil {
		if errors.Is(err, domain.ErrPermissionDenied) {
			return huma.NewError(http.StatusForbidden, err.Error())
		}
		return mapDomainErr(err)
	}
	return nil
}
