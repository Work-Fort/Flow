// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// A gate card at a gate that approves an item's content is for the content it was
// posted for. An edit withdraws it, so that nobody answers a card whose approval
// cannot count; an answer that comes all the same is refused with a notice.

// gateCardItemChanged is the audited reason for refusing an answer to a card, and
// for withdrawing one, whose item changed after the card was posted.
const gateCardItemChanged = "item changed after the card was posted"

// withdrawStaleGateCards withdraws the open cards of w at step, a gate that
// approves its content, that were posted for other content than is approved there
// now, and tells the card's channel that a new one is needed. actor is who edited
// the item, if known. The edit itself is done, so failures are logged.
func (s *Service) withdrawStaleGateCards(ctx context.Context, inst *domain.WorkflowInstance, step *domain.Step, w *domain.WorkItem, actor string) {
	if cfg := stepSubject(step); cfg == nil || cfg.Kind != domain.GateKindWorkItemContent {
		return
	}
	cards, err := s.openGateCards(ctx, w.ID, step.ID)
	if err != nil {
		log.Warn("gate cards of an edited item not read; stale cards stay open", "work_item", w.ID, "err", err)
		return
	}
	if len(cards) == 0 {
		return
	}
	subject, err := s.store.LatestGateSubject(ctx, w.ID, step.ID)
	if err != nil {
		log.Warn("gate subject of an edited item not read; stale cards stay open", "work_item", w.ID, "err", err)
		return
	}
	// The card being answered is withdrawn by its answer.
	skip, _ := ctx.Value(answeringGateCardKey{}).(string)
	for _, card := range cards {
		if card.SubjectDigest == subject.Digest || card.ID == skip || !s.withdrawGateCard(ctx, inst, card, actor) {
			continue
		}
		s.postGateCardNotice(ctx, inst, w, card, "edited:"+card.ID, nil,
			fmt.Sprintf("%s was edited after %s was posted, so the card was withdrawn. A new gate card is needed.", itemLabel(w), gateCardRef(card)))
	}
}

// withdrawGateCard takes card back in Flow and in chat because its item changed.
// It reports false if the card was no longer open.
func (s *Service) withdrawGateCard(ctx context.Context, inst *domain.WorkflowInstance, card *domain.GateCard, actor string) bool {
	ok, err := s.store.SupersedeGateCard(ctx, card.ID)
	if err != nil {
		log.Warn("stale gate card not withdrawn", "gate_card", card.ID, "work_item", card.WorkItemID, "err", err)
		return false
	}
	if !ok {
		return false
	}
	payload := map[string]any{"work_item_id": card.WorkItemID, "gate_card_id": card.ID, "step_id": card.StepID,
		"question_message_id": card.QuestionMessageID, "subject_digest": card.SubjectDigest, "reason": gateCardItemChanged}
	if err := s.closeGateCardInChat(ctx, card, domain.ChatQuestionResolution{
		Summary: "Item edited after card was posted", ResolvedBy: cmpOr(normalizeHandle(actor), GateCardSourceFlow), Withdrawn: true,
	}); err != nil {
		payload["chat_error"] = err.Error()
	}
	s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventGateCardWithdrawn, AgentID: actor, WorkflowID: card.InstanceID,
		Payload: mustMarshalJSON(payload)})
	return true
}

// answerMissedEdit reports whether the answer to card, which is superseded, is
// lost because of an edit: the gate approves something else by now, or no newer
// card waits for an answer.
func (s *Service) answerMissedEdit(ctx context.Context, card *domain.GateCard) (bool, error) {
	subject, err := s.store.LatestGateSubject(ctx, card.WorkItemID, card.StepID)
	if errors.Is(err, domain.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if subject.Digest != card.SubjectDigest {
		return true, nil
	}
	open, err := s.openGateCards(ctx, card.WorkItemID, card.StepID)
	return len(open) == 0, err
}

// tellAnswerNotApplied tells who answered card that the answer did not count
// because w changed after the card was posted, and where to answer instead.
func (s *Service) tellAnswerNotApplied(ctx context.Context, inst *domain.WorkflowInstance, w *domain.WorkItem, card *domain.GateCard, ans GateCardAnswer) {
	text := fmt.Sprintf("The answer from %s to %s was not applied: %s changed after the card was posted.",
		cleanText(exactHandle(ans.Responder), 64), gateCardRef(card), itemLabel(w))
	next := " A new gate card is needed."
	open, err := s.openGateCards(ctx, w.ID, card.StepID)
	if err != nil {
		log.Warn("newer gate cards not read", "work_item", w.ID, "err", err)
	}
	for _, c := range open {
		if c.ID != card.ID {
			next = " Answer " + gateCardRef(c) + " instead."
			break
		}
	}
	var responder []string
	if h := exactHandle(ans.Responder); chatHandlePattern.MatchString(h) {
		responder = []string{h}
	}
	// Sharkfin may deliver an answer twice.
	key := fmt.Sprintf("answer:%s:%d", card.ID, ans.ReplyMessageID)
	s.postGateCardNotice(ctx, inst, w, card, key, responder, text+next)
}

// gateCardRef names a card in a message, as a link where its number is known.
func gateCardRef(card *domain.GateCard) string {
	if card.QuestionSeq <= 0 {
		return "the gate card"
	}
	return "gate card #" + card.Channel + "#" + strconv.FormatInt(card.QuestionSeq, 10)
}

// postGateCardNotice posts text in card's channel in the background. It pings
// people, whatever they chose, and as with other notices the configured handles and
// the item's requester, or the instance's Lead when that is nobody.
func (s *Service) postGateCardNotice(ctx context.Context, inst *domain.WorkflowInstance, w *domain.WorkItem, card *domain.GateCard, key string, people []string, text string) {
	if s.chat == nil {
		log.Warn("gate card notice not posted (no chat provider)", "gate_card", card.ID, "work_item", w.ID)
		return
	}
	ctx = context.WithoutCancel(ctx)
	w = new(*w) // the caller goes on with it
	s.handIns.wg.Go(func() {
		configured := append(slices.Clone(notifyMentions(inst, w)), hookMentions("requester", w)...)
		if len(configured) == 0 && inst != nil {
			if h := chatHandle(s.listPrincipals(ctx), inst.Lead); h != "" {
				configured = []string{h}
			}
		}
		mentions := slices.Clone(people)
		for _, h := range s.noticeTags(ctx, domain.NoticeStatus, w, configured) {
			if !slices.ContainsFunc(mentions, func(m string) bool { return sameHandle(m, h) }) {
				mentions = append(mentions, h)
			}
		}
		notice := domain.ChatNotice{Channel: card.Channel, Content: text, Mentions: mentions,
			IdempotencyKey: noticeKey("gate-card-"+key, card.Channel)}
		if attempts, err := s.sendNoticeRetrying(ctx, inst, notice, w.ID); err != nil {
			log.Error("gate card notice failed; nobody was told that the card no longer counts",
				"gate_card", card.ID, "work_item", w.ID, "channel", card.Channel, "attempts", attempts, "err", err)
		}
	})
}
