// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"unicode"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// The chat service's limits for the texts of a decision card, in bytes.
const (
	maxCardTitle     = 500
	maxCardSubtitle  = 300
	maxCardStepLabel = 80
	maxCardDetail    = 500
)

// What a decision card shows around its question.
const (
	cardApp        = "Workflows"
	cardIcon       = "workflow"
	cardActionOpen = "Open"

	cardVerbApproved = "approved"
	cardVerbSentBack = "sent back"
	cardVerbMoved    = "moved"

	sendBackNoteMissing = "Say what should change"
)

// WorkItemURL is the canonical Flow UI link of a work item, a path in the Fort.
func WorkItemURL(id, projectID string) string {
	link := "/flow/work-items/" + url.PathEscape(id)
	if projectID != "" {
		link += "?project_id=" + url.QueryEscape(projectID)
	}
	return link
}

// cardLine makes s one line of plain text of at most limit bytes.
func cardLine(s string, limit int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, "\uFFFD"))
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= limit {
		return s
	}
	return truncate(s, limit-len("…"))
}

// gateCardHeader names the work item that a card decides.
func gateCardHeader(inst *domain.WorkflowInstance, w *domain.WorkItem) *domain.ChatQuestionHeader {
	tail := " · " + w.ID
	return &domain.ChatQuestionHeader{
		Title:       cmpOr(cardLine(w.Title, maxCardTitle), w.ID),
		Subtitle:    cardLine(cardApp+" · "+inst.Name, maxCardSubtitle-len(tail)) + tail,
		Icon:        cardIcon,
		ActionLabel: cardActionOpen,
		ActionURL:   WorkItemURL(w.ID, inst.ProjectID),
	}
}

// setGateCardNotes sets which options of a card take a note: an approval may
// have one, sending back needs one.
func setGateCardNotes(options []domain.GateCardOption) {
	for i := range options {
		options[i].AllowNote = true
		options[i].RequiresNote = options[i].Action == domain.GateCardReject
	}
}

// requireSendBackNote refuses a rejection without a comment while an open card
// asks for one at the item's step: both ways to answer have the same rule.
func (s *Service) requireSendBackNote(ctx context.Context, w *domain.WorkItem, comment string) error {
	if strings.TrimSpace(comment) != "" {
		return nil
	}
	cards, err := s.store.ListGateCardsByWorkItem(ctx, w.ID)
	if err != nil {
		return err
	}
	for _, c := range cards {
		if c.Status == domain.GateCardOpen && c.StepID == w.CurrentStepID &&
			slices.ContainsFunc(c.Options, func(o domain.GateCardOption) bool { return o.RequiresNote }) {
			return fmt.Errorf("%w: %s", domain.ErrValidation, sendBackNoteMissing)
		}
	}
	return nil
}

// pickApproval is the transition that an approval takes out of a gate when it
// names none: the first one whose guard passes, else the unguarded one to the
// last step. Nil if there is none.
func (s *Service) pickApproval(tmpl *domain.WorkflowTemplate, step *domain.Step, guard domain.GuardContext) *domain.Transition {
	var chosen *domain.Transition
	last := 0
	for _, tr := range approvalCandidates(tmpl, step) {
		if domain.IsSlotRef(tr.RequiredRoleID) {
			continue
		}
		if tr.Guard != "" {
			if s.evaluators.EvaluateGuard(tr.Guard, guard) == nil {
				return tr
			}
			continue // Fails or is invalid.
		}
		pos := 0
		if to := findStep(tmpl, tr.ToStepID); to != nil {
			pos = to.Position
		}
		if chosen == nil || pos > last {
			chosen, last = tr, pos
		}
	}
	return chosen
}

// gateCardPath is the part of the workflow that a card shows: the step before
// the gate, the gate, and the step that an approval leads to. The first and the
// last may be missing.
func (s *Service) gateCardPath(ctx context.Context, tmpl *domain.WorkflowTemplate, gate *domain.Step, w *domain.WorkItem, options []domain.GateCardOption) []*domain.Step {
	var path []*domain.Step
	if prev := s.stepBefore(ctx, tmpl, gate, w.ID); prev != nil {
		path = append(path, prev)
	}
	path = append(path, gate)

	var tr *domain.Transition
	for _, o := range options {
		if o.Action == domain.GateCardApprove && o.TransitionID != "" {
			tr = findTransition(tmpl, o.TransitionID)
			break
		}
	}
	if tr == nil {
		// As if it was approved by someone whom no guard keeps out.
		guard := domain.GuardContext{Item: s.guardItem(ctx, w, itemFields(w))}
		if gate.Approval != nil {
			guard.Approval.Count = gate.Approval.RequiredApprovers
		}
		tr = s.pickApproval(tmpl, gate, guard)
	}
	if tr == nil {
		if all := approvalCandidates(tmpl, gate); len(all) > 0 {
			tr = all[0]
		}
	}
	if tr != nil {
		if next := findStep(tmpl, tr.ToStepID); next != nil && next.ID != gate.ID && (len(path) < 2 || next.ID != path[0].ID) {
			path = append(path, next)
		}
	}
	return path
}

// stepBefore is the earlier step that the item came to the gate from, else the
// one before the gate in the workflow, or nil.
func (s *Service) stepBefore(ctx context.Context, tmpl *domain.WorkflowTemplate, gate *domain.Step, itemID string) *domain.Step {
	history, err := s.store.GetTransitionHistory(ctx, itemID)
	if err != nil {
		log.Warn("history of a gate card's item not read; the card shows the workflow's order", "work_item", itemID, "err", err)
	}
	for _, h := range slices.Backward(history) {
		if h.ToStepID == gate.ID {
			if from := findStep(tmpl, h.FromStepID); from != nil && from.Position < gate.Position {
				return from
			}
			break
		}
	}
	var prev *domain.Step
	for i := range tmpl.Steps {
		if st := &tmpl.Steps[i]; st.Position < gate.Position && (prev == nil || st.Position > prev.Position) {
			prev = st
		}
	}
	return prev
}

// gateCardSteps shows path with the work at step at.
func gateCardSteps(path []*domain.Step, at string) []domain.ChatQuestionStep {
	out := make([]domain.ChatQuestionStep, 0, len(path))
	state := domain.ChatStepDone
	for _, st := range path {
		if st.ID == at {
			state = domain.ChatStepCurrent
		}
		out = append(out, domain.ChatQuestionStep{Label: cmpOr(cardLine(st.Name, maxCardStepLabel), cardLine(st.Key, maxCardStepLabel), st.ID), State: state})
		if st.ID == at {
			state = domain.ChatStepUpcoming
		}
	}
	return out
}

// gateCardOutcome says what a decision led to, once the item has left the
// card's step for its current one.
func (s *Service) gateCardOutcome(ctx context.Context, tmpl *domain.WorkflowTemplate, item *domain.WorkItem, card *domain.GateCard, decision string) *domain.ChatQuestionOutcome {
	out := &domain.ChatQuestionOutcome{Verb: cardVerbMoved}
	switch decision {
	case domain.GateCardApprove:
		out.Verb = cardVerbApproved
	case domain.GateCardReject:
		out.Verb = cardVerbSentBack
	}
	gate, to := findStep(tmpl, card.StepID), findStep(tmpl, item.CurrentStepID)
	if gate == nil || to == nil {
		return out
	}
	out.Detail = cardLine("The work moved to "+cmpOr(to.Name, to.Key)+".", maxCardDetail)
	path := s.gateCardPath(ctx, tmpl, gate, item, card.Options)
	if !slices.ContainsFunc(path, func(st *domain.Step) bool { return st.ID == to.ID }) {
		// It went elsewhere than the card expected.
		i := slices.IndexFunc(path, func(st *domain.Step) bool { return st.ID == gate.ID })
		if to.Position > gate.Position {
			path = append(path[:i+1:i+1], to)
		} else {
			path = append([]*domain.Step{to}, path[i:]...)
		}
	}
	out.Steps = gateCardSteps(path, to.ID)
	return out
}

// answeringCard is the card whose chat answer is being applied. outcome is set
// only when that moved the item out of the card's step.
type answeringCard struct {
	id      string
	outcome atomic.Pointer[domain.ChatQuestionOutcome]
}

type answeringGateCardKey struct{}

// withAnsweringGateCard marks ctx as applying a chat answer to a card: the
// card is resolved by the answer, not closed from Flow.
func withAnsweringGateCard(ctx context.Context, a *answeringCard) context.Context {
	return context.WithValue(ctx, answeringGateCardKey{}, a)
}

// answeringGateCard is the card whose chat answer ctx applies, or nil.
func answeringGateCard(ctx context.Context) *answeringCard {
	a, _ := ctx.Value(answeringGateCardKey{}).(*answeringCard)
	return a
}

// is reports whether card is the one being answered.
func (a *answeringCard) is(card *domain.GateCard) bool { return a != nil && a.id == card.ID }

// showGateCardOutcome shows on a card answered in chat what the answer led to.
// It is only for display: when it fails, the decision stands.
func (s *Service) showGateCardOutcome(ctx context.Context, card *domain.GateCard, responseID int64, out *domain.ChatQuestionOutcome) {
	chat, ok := s.chat.(domain.ChatQuestionOutcomes)
	// Without the answer's ID the outcome could end up on another answer.
	if !ok || out == nil || responseID == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), gateCardResolveTimeout)
	defer cancel()
	if err := chat.UpdateQuestionOutcome(ctx, card.QuestionMessageID, responseID, *out); err != nil {
		log.Warn("outcome of a gate card not shown in chat", "gate_card", card.ID, "work_item", card.WorkItemID, "err", err)
	}
}
