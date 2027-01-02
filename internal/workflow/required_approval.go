// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// A blocking item whose workflow has a gate that says who approves
// (domain.ApprovalConfig.Pinned), or that was linked as required_approval, has
// to be approved, not just finished: the items it blocks don't move forward, get
// no worker and publish nothing until it is. Other blocking items only hold back
// automatic starts, until they are finished.

// ErrApprovalRequired is returned when an item can't go on because items it
// depends on are not approved.
var ErrApprovalRequired = fmt.Errorf("%w: a required approval is open", domain.ErrInvalidState)

// unapprovedEnds are the keys of final steps that an approved item never ends at.
var unapprovedEnds = []string{"abandoned", "canceled", "cancelled", "closed_without_publishing", "declined", "denied", "rejected", "revoked", "skipped"}

func endsUnapproved(tmpl *domain.WorkflowTemplate, stepID string) bool {
	st := findStep(tmpl, stepID)
	return st != nil && finalSteps(tmpl)[stepID] &&
		slices.Contains(unapprovedEnds, strings.ReplaceAll(strings.ToLower(st.Key), "-", "_"))
}

// requiresApproval reports whether blocked needs the approval of blocker, whose
// workflow is tmpl (nil when the blocker is gone).
func requiresApproval(g *domain.BlockGraph, blocked, blocker string, tmpl *domain.WorkflowTemplate) bool {
	return g.Required[[2]string{blocked, blocker}] ||
		tmpl != nil && slices.ContainsFunc(tmpl.Steps, func(st domain.Step) bool { return pinnedGate(&st) })
}

// blockerDone reports whether blocker no longer blocks an item, and returns the
// blocker unless it is gone. A blocker that is gone stays open when its approval
// was required.
func (f *itemFinality) blockerDone(ctx context.Context, g *domain.BlockGraph, blocked, blocker string) (bool, *domain.WorkItem, error) {
	done, w, err := f.doneID(ctx, blocker)
	if err != nil {
		return false, w, err
	}
	required, err := f.needsApproval(ctx, g, blocked, blocker, w)
	if err != nil || !required {
		return done, w, err
	}
	if w == nil || !done {
		return false, w, nil
	}
	approved, err := f.approved(ctx, w)
	return approved, w, err
}

// needsApproval is requiresApproval for a blocker that was read.
func (f *itemFinality) needsApproval(ctx context.Context, g *domain.BlockGraph, blocked, blocker string, w *domain.WorkItem) (bool, error) {
	if w == nil || g.Required[[2]string{blocked, blocker}] {
		return requiresApproval(g, blocked, blocker, nil), nil
	}
	tmpl, err := f.s.itemTemplate(ctx, w)
	if err != nil {
		return false, err
	}
	return requiresApproval(g, blocked, blocker, tmpl), nil
}

// approved is Service.itemApproved, remembered per item.
func (f *itemFinality) approved(ctx context.Context, w *domain.WorkItem) (bool, error) {
	if ok, known := f.approvals[w.ID]; known {
		return ok, nil
	}
	ok, err := f.s.itemApproved(ctx, w)
	if err != nil {
		return false, err
	}
	if f.approvals == nil {
		f.approvals = map[string]bool{}
	}
	f.approvals[w.ID] = ok
	return ok, nil
}

// itemApproved reports whether w ended because its gates approved it, and is
// still what they approved.
func (s *Service) itemApproved(ctx context.Context, w *domain.WorkItem) (bool, error) {
	tmpl, err := s.itemTemplate(ctx, w)
	if err != nil {
		return false, err
	}
	if !finalSteps(tmpl)[w.CurrentStepID] || endsUnapproved(tmpl, w.CurrentStepID) {
		return false, nil
	}
	history, err := s.store.GetTransitionHistory(ctx, w.ID)
	if err != nil || len(history) == 0 {
		return false, err
	}
	last := history[len(history)-1]
	if last.ToStepID != w.CurrentStepID || closesWithoutPublishing(tmpl, last.TransitionID) {
		return false, nil
	}
	// Gates that say who approves count; without any, every gate does.
	gates := gatesOf(tmpl, pinnedGate)
	if len(gates) == 0 {
		gates = gatesOf(tmpl, func(st *domain.Step) bool { return st.Type == domain.StepTypeGate && st.Approval != nil })
	}
	// One that names its approvers can't be left out on the way.
	named := slices.ContainsFunc(gates, pinsIdentity)
	passed := false
	for _, gate := range gates {
		exit := lastExit(history, gate.ID)
		if exit < 0 {
			continue // never there
		}
		ok, err := s.gateApproved(ctx, tmpl, gate, w, history, exit)
		if err != nil || !ok {
			return false, err
		}
		passed = passed || !named || pinsIdentity(gate)
	}
	return passed, nil
}

func gatesOf(tmpl *domain.WorkflowTemplate, want func(*domain.Step) bool) []*domain.Step {
	var out []*domain.Step
	for i := range tmpl.Steps {
		if want(&tmpl.Steps[i]) {
			out = append(out, &tmpl.Steps[i])
		}
	}
	return out
}

// lastExit returns the index of the entry by which an item last left stepID, or
// -1.
func lastExit(history []*domain.TransitionHistory, stepID string) int {
	for i, h := range slices.Backward(history) {
		if h.FromStepID == stepID {
			return i
		}
	}
	return -1
}

// gateApproved reports whether history[exit], by which w last left gate, was an
// approval that still holds: enough of those who may approve did so in that
// visit, w was not sent back since, and it is still what they approved.
func (s *Service) gateApproved(ctx context.Context, tmpl *domain.WorkflowTemplate, gate *domain.Step, w *domain.WorkItem, history []*domain.TransitionHistory, exit int) (bool, error) {
	if !leftByApproval(tmpl, gate, history, exit) {
		return false, nil
	}
	list, err := s.store.ListApprovals(ctx, w.ID, gate.ID)
	if err != nil {
		return false, err
	}
	counted, err := s.countingDecisions(ctx, gate, w, list, visitStart(history[:exit], gate.ID))
	if err != nil || !quorumMet(gate.Approval, counted) {
		return false, err
	}
	if stepSubject(gate) == nil {
		return true, nil
	}
	subject, err := s.store.LatestGateSubject(ctx, w.ID, gate.ID)
	if errors.Is(err, domain.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if subject.Digest != subject.ComputeDigest() || subject.Kind != stepSubject(gate).Kind ||
		slices.ContainsFunc(counted, func(a *domain.Approval) bool {
			return a.Decision == domain.ApprovalDecisionApproved && a.SubjectDigest != subject.Digest
		}) {
		return false, nil
	}
	changed, err := s.subjectChanged(ctx, gate, subject, w)
	return err == nil && !changed, err
}

// leftByApproval reports whether history[exit] took a transition that an approval
// takes out of gate, and the item was not sent back before it since.
func leftByApproval(tmpl *domain.WorkflowTemplate, gate *domain.Step, history []*domain.TransitionHistory, exit int) bool {
	if !slices.ContainsFunc(approvalCandidates(tmpl, gate), func(tr *domain.Transition) bool { return tr.ID == history[exit].TransitionID }) {
		return false
	}
	return !slices.ContainsFunc(history[exit:], func(h *domain.TransitionHistory) bool {
		to := findStep(tmpl, h.ToStepID)
		return to != nil && (to.Position < gate.Position || to.ID == gate.ID || gate.Approval != nil && to.ID == gate.Approval.RejectionStepID)
	})
}

// openApprovals returns the IDs of the items whose approval itemID still needs.
func (s *Service) openApprovals(ctx context.Context, itemID string) ([]string, error) {
	g, err := s.store.GetBlockGraph(ctx)
	if err != nil {
		return nil, err
	}
	f := &itemFinality{s: s}
	var open []string
	for _, b := range g.Blockers[itemID] {
		done, w, err := f.blockerDone(ctx, g, itemID, b)
		if err != nil {
			return nil, fmt.Errorf("check the approval of %s: %w", b, err)
		}
		if done {
			continue
		}
		if required, err := f.needsApproval(ctx, g, itemID, b, w); err != nil {
			return nil, err
		} else if required {
			open = append(open, b)
		}
	}
	slices.Sort(open)
	return open, nil
}

// requireApprovals refuses while items that itemID needs the approval of are not
// approved, naming them.
func (s *Service) requireApprovals(ctx context.Context, itemID string) error {
	open, err := s.openApprovals(ctx, itemID)
	if err != nil {
		return err
	}
	if len(open) > 0 {
		return fmt.Errorf("%w: %s waits for the approval of %s", ErrApprovalRequired, itemID, strings.Join(open, ", "))
	}
	return nil
}

// goesForward reports whether a transition takes an item on in its work, which
// needs the approvals it depends on. Closing it, sending it back and blocking it do not.
func goesForward(tmpl *domain.WorkflowTemplate, tr *domain.Transition) bool {
	if closesWithoutPublishing(tmpl, tr.ID) || reworksOpenPR(tmpl, tr.ID) || reworksFromReview(tmpl, tr.ID) || endsUnapproved(tmpl, tr.ToStepID) || domain.IsBlockedStep(tr.ToStepID) {
		return false
	}
	from, to := findStep(tmpl, tr.FromStepID), findStep(tmpl, tr.ToStepID)
	return from == nil || to == nil || to.Position >= from.Position
}

// publishes reports whether a transition makes work public or merges it.
func publishes(tmpl *domain.WorkflowTemplate, transitionID string) bool {
	for _, action := range []string{"publish_branch", "open_pr", "merge_pr", domain.HookActionPromoteRelease} {
		if transitionHasAction(tmpl, transitionID, action) {
			return true
		}
	}
	return false
}

// startNeedsApproval reports whether a worker start of item has to wait for an
// approval, which it then records and posts. A start is withheld too when that
// can't be found out.
func (s *Service) startNeedsApproval(ctx context.Context, inst *domain.WorkflowInstance, itemID string) bool {
	err := s.requireApprovals(ctx, itemID)
	if err == nil {
		return false
	}
	log.Warn("no worker started", "work_item", itemID, "err", err)
	item, ierr := s.store.GetWorkItem(ctx, itemID)
	if ierr != nil || inst == nil {
		return true
	}
	ctx = context.WithoutCancel(ctx)
	s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventWorkerSkippedForApproval, WorkflowID: item.InstanceID,
		Payload: mustMarshalJSON(map[string]any{"work_item_id": item.ID, "reason": truncate(err.Error(), 400)})})
	cfg, _ := runtimeConfig(inst)
	s.postWorkerMessage(ctx, inst, s.workerNotifyChannel(ctx, inst, cfg, item), item, nil, fmt.Sprintf(
		"⏸️ No worker started for %s: %s.", itemLabel(item), mdCode(err.Error(), 300)))
	return true
}

// LinkCaller is who removes a link between items.
type LinkCaller struct {
	Name       string
	AuthMethod string
	Groups     []string
	Approver   Approver
}

// AuthorizeUnlink refuses, with domain.ErrPermissionDenied, the removal of links
// by which blocked still needs the approval of blockers, unless caller may
// decide at the gates that approve them. It returns the blockers whose approval
// is still open, for AuditUnlinked. Other links are not its concern.
func (s *Service) AuthorizeUnlink(ctx context.Context, blocked string, blockers []string, caller LinkCaller) ([]string, error) {
	if len(blockers) == 0 {
		return nil, nil
	}
	open, err := s.openApprovals(ctx, blocked)
	if err != nil {
		return nil, err
	}
	open = slices.DeleteFunc(open, func(id string) bool { return !slices.Contains(blockers, id) })
	for _, id := range open {
		if err := s.mayWaive(ctx, id, caller); err != nil {
			return nil, fmt.Errorf("%s still needs the approval of %s, so the link stays: %w", blocked, id, err)
		}
	}
	return open, nil
}

// mayWaive reports whether caller may decide at every gate that approves the
// item blocker. Where no one caller can, or the gates are gone, it takes a person.
func (s *Service) mayWaive(ctx context.Context, blocker string, caller LinkCaller) error {
	var gates []*domain.Step
	w, err := s.store.GetWorkItem(ctx, blocker)
	switch {
	case errors.Is(err, domain.ErrNotFound):
	case err != nil:
		return err
	default:
		tmpl, err := s.itemTemplate(ctx, w)
		if err != nil {
			return err
		}
		gates = gatesOf(tmpl, pinnedGate)
	}
	person := len(gates) == 0
	for _, gate := range gates {
		person = person || gate.Approval.RequiredApprovers > 1
		if err := s.checkGateIdentity(ctx, gate, caller.AuthMethod, caller.Approver, caller.Name); err != nil {
			return err
		}
		if err := s.checkGateRole(ctx, gate, caller.AuthMethod, caller.Groups, caller.Name); err != nil {
			return err
		}
	}
	if person {
		return s.VerifiedPerson(ctx, caller.AuthMethod, caller.Approver)
	}
	return nil
}

// AuditUnlinked records that caller removed the links by which blocked needed the
// approval of blockers. None of them counts as approved by that.
func (s *Service) AuditUnlinked(ctx context.Context, blocked string, blockers []string, caller LinkCaller) {
	if len(blockers) == 0 {
		return
	}
	ctx = context.WithoutCancel(ctx)
	w, err := s.store.GetWorkItem(ctx, blocked)
	if err != nil {
		log.Warn("audit a removed required approval: load the item", "work_item", blocked, "err", err)
		w = &domain.WorkItem{ID: blocked}
	}
	var inst *domain.WorkflowInstance
	if w.InstanceID != "" {
		inst, _ = s.store.GetInstance(ctx, w.InstanceID)
	}
	for _, id := range blockers {
		s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventRequiredApprovalRemoved, AgentID: caller.Name, WorkflowID: w.InstanceID,
			Payload: mustMarshalJSON(map[string]any{"work_item_id": blocked, "blocker": id, "approved": false,
				"principal_kind": caller.Approver.Kind, "principal": caller.Approver.Principal})})
	}
}
