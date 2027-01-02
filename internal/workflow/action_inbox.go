// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
)

// AuthMethodOIDC is the auth method of human callers (see flowauth.Identity).
const AuthMethodOIDC = "oidc"

// checkApproverRole refuses, with domain.ErrPermissionDenied, a caller who
// does not hold roleID, the approver role of a gate:
//   - a human (authMethod "oidc") holds it when it is one of their identity
//     groups. Hive is not asked: its agent roles do not know humans.
//   - anyone else holds it when it is one of their groups, or else when Hive
//     lists it among agentID's roles. Without Hive (no identity provider)
//     nobody can be shown to hold it, so they don't.
func (s *Service) checkApproverRole(ctx context.Context, authMethod string, groups []string, agentID, roleID string) error {
	if err := domain.RequireFilled(roleID); err != nil {
		return err
	}
	if slices.Contains(groups, roleID) {
		return nil
	}
	if authMethod == AuthMethodOIDC {
		return domain.ErrPermissionDenied
	}
	if s.identity == nil {
		return fmt.Errorf("%w: the approver role cannot be checked without Hive", domain.ErrPermissionDenied)
	}
	return s.checkActorHasRole(ctx, agentID, roleID)
}

// ActionCaller is the authenticated caller whose pending actions an
// ActionChecker finds.
type ActionCaller struct {
	// IDs are the caller's names, canonical first.
	IDs []string
	// AuthMethod is how the caller authenticated ("oidc" for humans).
	AuthMethod string
	// Groups are the caller's identity groups.
	Groups []string
	// Approver is the caller as a principal.
	Approver Approver
}

// Is reports whether id is one of the caller's names (case-insensitively).
func (c ActionCaller) Is(id string) bool { return c.is(id) }

func (c ActionCaller) is(id string) bool {
	id = strings.TrimSpace(id)
	if id == "" {
		return false
	}
	return slices.ContainsFunc(c.IDs, func(s string) bool { return s != "" && strings.EqualFold(s, id) })
}

// ActionChecker decides which work items wait for an action of one caller
// (the needs_my_action inbox). It caches role lookups, so use one per
// request.
type ActionChecker struct {
	s      *Service
	caller ActionCaller
	roles  map[string]bool // role ID -> held, from Hive
	hive   bool            // Hive roles were looked up
}

// NewActionChecker returns an ActionChecker for caller.
func (s *Service) NewActionChecker(caller ActionCaller) *ActionChecker {
	return &ActionChecker{s: s, caller: caller}
}

// HoldsRole reports whether the caller holds roleID: one of their groups or,
// for callers other than humans, one of their Hive agent roles. Unlike an
// approval, it is strict: without Hive only groups count, so role-gated
// steps never flood every agent's inbox.
func (c *ActionChecker) HoldsRole(ctx context.Context, roleID string) bool {
	if roleID == "" || domain.IsSlotRef(roleID) {
		return false
	}
	if slices.Contains(c.caller.Groups, roleID) {
		return true
	}
	if c.caller.AuthMethod == AuthMethodOIDC || c.s.identity == nil || len(c.caller.IDs) == 0 {
		return false
	}
	if !c.hive {
		c.hive = true
		c.roles = map[string]bool{}
		if roles, err := c.s.identity.GetAgentRoles(ctx, c.caller.IDs[0]); err == nil {
			for _, r := range roles {
				c.roles[r.ID] = true
			}
		}
	}
	return c.roles[roleID]
}

// IsAssigned reports whether w is assigned to the caller.
func (c *ActionChecker) IsAssigned(w *domain.WorkItem) bool {
	return c.caller.is(w.AssignedAgentID)
}

// TargetsCaller reports whether step is a gate that explicitly targets the
// caller: its approver role is one the caller holds, it names the caller as an
// approver, or w is assigned to the caller. A gate with no approver role and no assignee (such as the
// dual-forge-sdlc publish gate) targets nobody.
func (c *ActionChecker) TargetsCaller(ctx context.Context, step *domain.Step, w *domain.WorkItem) bool {
	if step == nil || step.Type != domain.StepTypeGate {
		return false
	}
	if c.IsAssigned(w) {
		return true
	}
	return step.Approval != nil && (c.HoldsRole(ctx, step.Approval.ApproverRoleID) ||
		len(step.Approval.AllowedApprovers) > 0 && c.mayDecide(ctx, step))
}

// mayDecide reports whether the gate lets the caller decide (checkGateIdentity).
func (c *ActionChecker) mayDecide(ctx context.Context, step *domain.Step) bool {
	name := ""
	if len(c.caller.IDs) > 0 {
		name = c.caller.IDs[0]
	}
	return c.s.checkGateIdentity(ctx, step, c.caller.AuthMethod, c.caller.Approver, name) == nil
}

// AwaitsApproval reports whether w, an item of tmpl, waits for the caller's
// approval: it is at a gate that targets the caller, the caller has not yet
// approved or rejected it at this step, the gate does not refuse the caller
// as the requester (no_self_approval), and the gate's transitions do not
// deny the caller. The caller's permission to decide (work_item:write) is the
// caller's to check.
func (c *ActionChecker) AwaitsApproval(ctx context.Context, tmpl *domain.WorkflowTemplate, w *domain.WorkItem) (bool, error) {
	var step *domain.Step
	for i := range tmpl.Steps {
		if tmpl.Steps[i].ID == w.CurrentStepID {
			step = &tmpl.Steps[i]
		}
	}
	if !c.TargetsCaller(ctx, step, w) || !c.mayDecide(ctx, step) {
		return false, nil
	}
	if step.Approval != nil && step.Approval.NoSelfApproval && refuseSelfApproval(w, c.caller.IDs...) != nil {
		return false, nil
	}
	approvals, err := c.s.stepApprovals(ctx, tmpl, w)
	if err != nil {
		return false, err
	}
	for _, a := range approvals {
		if c.caller.is(a.AgentID) || a.ApproverPrincipal != "" && a.ApproverPrincipal == c.caller.Approver.Principal {
			return false, nil
		}
	}
	actor := domain.GuardActor{Groups: c.caller.Groups}
	if len(c.caller.IDs) > 0 {
		actor.AgentID = c.caller.IDs[0]
	}
	if _, err := c.s.checkApprover(ctx, tmpl, step, w, actor, c.caller.Approver, ""); err != nil {
		return false, nil //nolint:nilerr // a denied approver has nothing to do
	}
	return true, nil
}
