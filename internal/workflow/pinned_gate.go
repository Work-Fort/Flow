// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// A gate step can name who decides at it: only a person who signed in
// themselves (domain.ApprovalConfig.HumanOnly), only certain principals
// (AllowedApprovers), or both. That is about who the caller is, so no policy
// grant replaces it, and whatever can't be verified is refused.

// pinsIdentity reports whether step is a gate that names who decides at it.
func pinsIdentity(step *domain.Step) bool {
	return step != nil && step.Type == domain.StepTypeGate && step.Approval != nil &&
		(step.Approval.HumanOnly || len(step.Approval.AllowedApprovers) > 0)
}

// pinnedGate reports whether step is a gate whose approval other items may have
// to wait for (domain.ApprovalConfig.Pinned).
func pinnedGate(step *domain.Step) bool {
	return step != nil && step.Type == domain.StepTypeGate && step.Approval.Pinned()
}

func isPersonKind(kind string) bool {
	return strings.EqualFold(kind, "user") || strings.EqualFold(kind, "human")
}

// VerifiedPerson returns an error unless who is a person who signed in
// themselves. Keys, service tokens and client certificates never are.
func (s *Service) VerifiedPerson(ctx context.Context, authMethod string, who Approver) error {
	denied := fmt.Errorf("%w: only a person who is signed in themselves may do this", domain.ErrPermissionDenied)
	if authMethod != AuthMethodOIDC || who.Kind != ApproverUser || who.Principal == "" || !who.Verified {
		return denied
	}
	for _, p := range s.listPrincipals(ctx) {
		if strings.EqualFold(p.Principal, who.Principal) && !isPersonKind(p.Kind) {
			return denied
		}
	}
	return nil
}

// checkGateIdentity refuses a decision at step by anyone the gate doesn't let
// decide. name is the name of who's credential.
func (s *Service) checkGateIdentity(ctx context.Context, step *domain.Step, authMethod string, who Approver, name string) error {
	if !pinsIdentity(step) {
		return nil
	}
	label := firstNonEmpty(step.Name, step.Key)
	if step.Approval.HumanOnly {
		if err := s.VerifiedPerson(ctx, authMethod, who); err != nil {
			return fmt.Errorf("the gate %s: %w", label, err)
		}
	}
	if len(step.Approval.AllowedApprovers) > 0 && (!who.Verified || !s.allowedApprover(ctx, step.Approval, who.Kind, who.Principal, name)) {
		return fmt.Errorf("%w: only the approvers that the gate %s names may decide there", domain.ErrPermissionDenied, label)
	}
	return nil
}

// allowedApprover reports whether a's AllowedApprovers name a principal: by its
// ID, or by the username the directory has for it. The name of a person's own
// sign-in counts when the directory doesn't know them. A name that another
// principal has too names nobody.
func (s *Service) allowedApprover(ctx context.Context, a *domain.ApprovalConfig, kind, principal, name string) bool {
	if principal == "" || kind != ApproverUser && kind != ApproverAgent {
		return false
	}
	list := s.listPrincipals(ctx)
	known := false
	username := ""
	for _, p := range list {
		if strings.EqualFold(p.Principal, principal) {
			if known || isPersonKind(p.Kind) != (kind == ApproverUser) {
				return false
			}
			known, username = true, p.Username
		}
	}
	if !known {
		if kind != ApproverUser {
			return false
		}
		username = name
	}
	return slices.ContainsFunc(a.AllowedApprovers, func(allowed string) bool {
		allowed = strings.TrimSpace(allowed)
		if allowed == "" || !strings.EqualFold(allowed, principal) && !strings.EqualFold(allowed, strings.TrimSpace(username)) {
			return false
		}
		return !slices.ContainsFunc(list, func(p domain.Principal) bool {
			return !strings.EqualFold(p.Principal, principal) && counts(p) &&
				(strings.EqualFold(p.Username, allowed) || strings.EqualFold(p.Principal, allowed))
		})
	})
}

// counts reports whether p can hold a name: disabled people no longer do, but a
// disabled agent must not pass for a person who shares its name.
func counts(p domain.Principal) bool { return p.Enabled || !isPersonKind(p.Kind) }

// cardResponder is who answered a gate card.
type cardResponder struct {
	approver   Approver
	authMethod string
	// refused says why the answer can't be tied to one principal.
	refused string
}

// resolveResponder looks a chat handle up in the directory. Someone it doesn't
// know stays unverified, which a gate that names its approvers refuses. The
// groups of their sign-in are unknown in chat.
func (s *Service) resolveResponder(ctx context.Context, handle, responderType string) cardResponder {
	handle = normalizeHandle(handle)
	var found *domain.Principal
	list := s.listPrincipals(ctx)
	for i := range list {
		p := &list[i]
		if !counts(*p) || !strings.EqualFold(p.Username, handle) && !strings.EqualFold(p.Principal, handle) {
			continue
		}
		if found != nil && (found.Principal != p.Principal || found.Kind != p.Kind) {
			return cardResponder{refused: "several people or agents have this name"}
		}
		found = p
	}
	person := strings.EqualFold(responderType, "user")
	switch {
	case found == nil || found.Principal == "":
		return cardResponder{}
	case isPersonKind(found.Kind) && person:
		return cardResponder{approver: Approver{Kind: ApproverUser, Principal: found.Principal, Verified: true}, authMethod: AuthMethodOIDC}
	case isPersonKind(found.Kind) && responderType != "":
		return cardResponder{refused: "the answer did not come from the person who has this name"}
	case isPersonKind(found.Kind):
		return cardResponder{}
	case strings.EqualFold(found.Kind, "agent") && !person:
		return cardResponder{approver: Approver{Kind: ApproverAgent, Principal: found.Principal, Verified: true}}
	}
	return cardResponder{approver: Approver{Kind: ApproverAgent, Principal: found.Principal}}
}

// sameApprover reports whether two decisions are by one approver: they share the
// principal, or the name when one of them has no principal or both have that name.
func sameApprover(a, b *domain.Approval) bool {
	if a.ApproverPrincipal != "" && a.ApproverKind == b.ApproverKind && a.ApproverPrincipal == b.ApproverPrincipal {
		return true
	}
	name := strings.ToLower(strings.TrimSpace(a.AgentID))
	return name != "" && name == strings.ToLower(strings.TrimSpace(b.AgentID))
}

// tallyDecisions counts the different approvers and the different rejecters of
// list, which is in order. Someone who rejected after approving no longer
// approves.
func tallyDecisions(list []*domain.Approval) (approved, rejected int) {
	// Groups of decisions by the same approver. One that fits several groups
	// (by principal one, by name another) joins them.
	var groups [][]*domain.Approval
	for _, a := range list {
		joined := []*domain.Approval{}
		rest := groups[:0:0]
		for _, g := range groups {
			if slices.ContainsFunc(g, func(b *domain.Approval) bool { return sameApprover(a, b) }) {
				joined = append(joined, g...)
			} else {
				rest = append(rest, g)
			}
		}
		groups = append(rest, append(joined, a))
	}
	for _, g := range groups {
		last := g[0]
		rejects := false
		for _, a := range g {
			rejects = rejects || a.Decision != domain.ApprovalDecisionApproved
			if !a.Timestamp.Before(last.Timestamp) {
				last = a
			}
		}
		if rejects {
			rejected++
		}
		if last.Decision == domain.ApprovalDecisionApproved {
			approved++
		}
	}
	return approved, rejected
}

// visitStart is when an item last came to stepID, or left it if it came back in
// a way that has no history entry. It is zero for an item created there.
func visitStart(history []*domain.TransitionHistory, stepID string) time.Time {
	for _, h := range slices.Backward(history) {
		if h.ToStepID == stepID || h.FromStepID == stepID {
			return h.Timestamp
		}
	}
	return time.Time{}
}

// countingDecisions keeps the decisions at step that count for the visit that
// began at start: given in it, for its subject, and by someone who the gate
// still lets approve.
func (s *Service) countingDecisions(ctx context.Context, step *domain.Step, w *domain.WorkItem, list []*domain.Approval, start time.Time) ([]*domain.Approval, error) {
	list, err := s.subjectApprovals(ctx, step, w, list)
	if err != nil {
		return nil, err
	}
	pinned := pinsIdentity(step)
	return slices.DeleteFunc(slices.Clone(list), func(a *domain.Approval) bool {
		if a.Timestamp.Before(start) {
			return true
		}
		if !pinned || a.Decision != domain.ApprovalDecisionApproved {
			return false
		}
		return step.Approval.HumanOnly && (a.ApproverKind != ApproverUser || a.ApproverPrincipal == "") ||
			len(step.Approval.AllowedApprovers) > 0 && !s.allowedApprover(ctx, step.Approval, a.ApproverKind, a.ApproverPrincipal, a.AgentID)
	}), nil
}

// quorumMet reports whether the decisions open a gate with the settings a.
func quorumMet(a *domain.ApprovalConfig, list []*domain.Approval) bool {
	approved, rejected := tallyDecisions(list)
	return approved >= a.RequiredApprovers && (a.Mode != domain.ApprovalModeUnanimous || rejected == 0)
}
