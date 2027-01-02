// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/log"
	"github.com/google/uuid"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/media"
)

// Limits of gate cards.
const (
	maxGateCardOptions     = 10
	maxGateCardQuestion    = 2000
	maxGateCardLabel       = 200
	maxGateCardAttachments = 10
	// gateCardAttachmentTimeout bounds copying one attachment.
	gateCardAttachmentTimeout = 2 * time.Minute
	// maxGateCardReplyTo is the chat service's limit.
	maxGateCardReplyTo = 10
)

// GateCardBudget bounds posting one gate card, copying its attachments
// included.
const GateCardBudget = 10 * time.Minute

// GateCardLatestVideo, as an item attachment ID of a gate card, is the
// newest video attached to the item.
const GateCardLatestVideo = "latest_video"

// CreateGateCardRequest asks Flow to post a gate card for a work item at a
// gate step.
type CreateGateCardRequest struct {
	WorkItemID string
	// Channel defaults to the instance's notify channel.
	Channel string
	// Question defaults to one naming the item and its step.
	Question string
	// Options default to Approve and Send back. With AllowOther they default
	// to Approve alone, with a free-text answer that rejects. An option's ID
	// defaults to its letter (A, B, ...); its TransitionID may be a
	// transition key and is stored as the ID. Its AttachmentID is an
	// attachment of the work item, GateCardLatestVideo or a chat attachment.
	Options []domain.GateCardOption
	// AllowOther and OtherAction: see domain.GateCard. Nil AllowOther is
	// false. OtherAction defaults to reject with the default options.
	AllowOther  *bool
	OtherAction string
	// For, when not empty, are the only handles whose answers count.
	For []string
	// ReplyTo are the handles the answers mention. Defaults to who asked, or
	// the instance's Lead when they have no handle.
	ReplyTo []string
	// AttachmentIDs are chat attachments to show with the question. Flow
	// downloads and uploads them again (also the options' ones), so it
	// owns what it posts. The first video among AttachmentIDs and
	// ItemAttachmentIDs, in that order, or else the first picture, is shown
	// inside the card.
	AttachmentIDs []string
	// ItemAttachmentIDs are attachments of the work item itself, or
	// GateCardLatestVideo, shown after AttachmentIDs. Flow uploads them
	// from its media store.
	ItemAttachmentIDs []string
	// Actor is who asked, for the audit trail.
	Actor string
	// Person is who asked, as their verified token names them. Only what they
	// may read is copied from chat; nobody means no chat attachments.
	Person domain.TokenPerson
}

// CreateGateCard posts a question card whose answer approves or rejects the
// item at its current gate step, supersedes the item's earlier open cards
// at that step, and stores the card. Errors:
//   - domain.ErrNotFound if the item does not exist
//   - domain.ErrNotAtGateStep if the item is not at a gate step
//   - domain.ErrGateSubjectRefused if nothing is saved that could be approved
//   - domain.ErrValidation for bad options or attachments, or when no channel
//     resolves
//   - those of checkChatAttachment for a chat attachment that req.Person may
//     not read; nothing is copied then
//   - ErrAttachmentTooLarge for an item attachment above the chat's limit
//   - domain.ErrInvalidState when the chat provider can't post question cards
func (s *Service) CreateGateCard(ctx context.Context, req CreateGateCardRequest) (*domain.GateCard, error) {
	ctx, cancel := context.WithTimeout(ctx, GateCardBudget)
	defer cancel()
	// A card is for the visit to the gate that it was asked for in.
	askedAt := domain.NormalizeTimestamp(time.Now())
	w, err := s.store.GetWorkItem(ctx, req.WorkItemID)
	if err != nil {
		return nil, err
	}
	step, tmpl, inst, err := s.loadCurrentContext(ctx, w)
	if err != nil {
		return nil, err
	}
	if step == nil || step.Type != domain.StepTypeGate {
		return nil, domain.ErrNotAtGateStep
	}
	if cfg := stepSubject(step); cfg != nil && cfg.Kind == domain.GateKindCeremony {
		return nil, fmt.Errorf("%w: this gate waits for a hardware-key ceremony, which a chat card cannot show. Approve it in Flow", domain.ErrInvalidState)
	}
	if requiresSignature(step) {
		return nil, fmt.Errorf("%w: this gate takes only signed approvals and rejections, which a chat card cannot give", domain.ErrInvalidState)
	}
	// An answer approves only what the card shows.
	subject, err := s.currentSubject(ctx, step, w)
	if err != nil {
		return nil, err
	}
	if subject, _, err = s.refreshContent(ctx, tmpl, inst, step, w, subject, req.Actor); err != nil {
		return nil, err
	}
	asker, ok := s.chat.(domain.ChatQuestions)
	if s.chat == nil || !ok {
		return nil, fmt.Errorf("%w: no chat provider that posts question cards is configured", domain.ErrInvalidState)
	}

	card := &domain.GateCard{
		ID: newID("gc"), WorkItemID: w.ID, InstanceID: inst.ID, StepID: step.ID,
		OtherAction: strings.TrimSpace(req.OtherAction), Status: domain.GateCardOpen, CreatedAt: askedAt,
	}
	if subject != nil {
		card.SubjectID, card.SubjectDigest = subject.ID, subject.Digest
	}
	if req.AllowOther != nil {
		card.AllowOther = *req.AllowOther
	}
	if len(req.Options) == 0 {
		card.Options = []domain.GateCardOption{{ID: "A", Label: "Approve", Action: domain.GateCardApprove}}
		if !card.AllowOther {
			card.Options = append(card.Options, domain.GateCardOption{ID: "B", Label: "Send back", Action: domain.GateCardReject})
		}
		if card.OtherAction == "" {
			card.OtherAction = domain.GateCardReject
		}
	} else if card.Options, err = gateCardOptions(tmpl, step, req.Options); err != nil {
		return nil, err
	}
	setGateCardNotes(card.Options)
	switch card.OtherAction {
	case "", domain.GateCardReject:
	default:
		return nil, fmt.Errorf("%w: other_action must be reject or empty, not %q: notes never approve", domain.ErrValidation, card.OtherAction)
	}
	for _, h := range req.For {
		if h = normalizeHandle(h); h != "" && !slices.Contains(card.AllowedResponders, h) {
			card.AllowedResponders = append(card.AllowedResponders, h)
		}
	}

	replyTo, err := s.gateCardReplyTo(ctx, inst, req)
	if err != nil {
		return nil, err
	}

	card.Channel = strings.TrimPrefix(strings.TrimSpace(req.Channel), "#")
	if card.Channel == "" {
		cfg, _ := runtimeConfig(inst)
		card.Channel = s.workerNotifyChannel(ctx, inst, cfg, w)
	}
	if card.Channel == "" {
		return nil, fmt.Errorf("%w: no channel for the gate card (set channel or the instance's runtime.notify_channel)", domain.ErrValidation)
	}
	card.Question = strings.TrimSpace(req.Question)
	if card.Question == "" {
		card.Question = fmt.Sprintf("Approve %s at %s?", itemLabel(w), cmpOr(step.Name, step.Key))
	}
	// The content of a work item is not repeated: the card's digest still pins it.
	if subject != nil && subject.Kind != domain.GateKindWorkItemContent {
		text := subjectText(subject)
		if room := maxGateCardQuestion - len(text); room > 0 {
			card.Question = truncate(card.Question, room)
		}
		card.Question += text
	}
	if len(card.Question) > maxGateCardQuestion {
		return nil, fmt.Errorf("%w: question is longer than %d characters", domain.ErrValidation, maxGateCardQuestion)
	}

	// Flow posts only attachments it owns: copy the caller's. The item's are
	// checked first, so that a bad one leaves no uploads behind.
	files := len(req.AttachmentIDs) + len(req.ItemAttachmentIDs)
	for _, o := range card.Options {
		if o.AttachmentID != "" {
			files++
		}
	}
	if files > maxGateCardAttachments {
		return nil, fmt.Errorf("%w: at most %d attachments, those of options included", domain.ErrValidation, maxGateCardAttachments)
	}
	var ofItem []*domain.WorkItemAttachment
	if files > len(req.AttachmentIDs) {
		if ofItem, err = s.store.ListWorkItemAttachments(ctx, w.ID); err != nil {
			return nil, err
		}
	}
	// An option shows a file of this item, which needs no rights in the chat,
	// or else a chat attachment. The caller's rights to read each of the
	// chat's are checked before anything is uploaded too.
	chatIDs := slices.Clone(req.AttachmentIDs)
	optionFile := make([]*domain.WorkItemAttachment, len(card.Options))
	for i, o := range card.Options {
		if o.AttachmentID == "" {
			continue
		}
		optionFile[i] = findItemAttachment(ofItem, o.AttachmentID)
		switch {
		case optionFile[i] != nil:
		case o.AttachmentID == GateCardLatestVideo:
			return nil, errNoVideoAttachment(w.ID)
		default:
			chatIDs = append(chatIDs, o.AttachmentID)
		}
	}
	for _, id := range chatIDs {
		if id = strings.TrimSpace(id); id == "" {
			return nil, fmt.Errorf("%w: empty attachment id", domain.ErrValidation)
		}
		if err := s.checkChatAttachment(ctx, req.Person, id); err != nil {
			return nil, err
		}
	}
	fromItem, err := s.gateCardItemAttachments(ctx, w.ID, ofItem, req.ItemAttachmentIDs, optionFile)
	if err != nil {
		return nil, err
	}
	attachments, err := s.copyGateCardAttachments(ctx, req.Person, card.Channel, req.AttachmentIDs)
	if err != nil {
		return nil, err
	}
	uploaded, err := s.uploadItemAttachments(ctx, card.Channel, fromItem)
	if err != nil {
		return nil, err
	}
	attachments = append(attachments, uploaded...)
	optionVideo := make([]bool, len(card.Options))
	for i := range card.Options {
		o := &card.Options[i]
		if o.AttachmentID == "" {
			continue
		}
		var copies []gateCardAttachment
		if a := optionFile[i]; a != nil {
			copies, err = s.uploadItemAttachments(ctx, card.Channel, []*domain.WorkItemAttachment{a})
		} else {
			copies, err = s.copyGateCardAttachments(ctx, req.Person, card.Channel, []string{o.AttachmentID})
		}
		if err != nil {
			return nil, err
		}
		o.AttachmentID, optionVideo[i] = copies[0].id, copies[0].video
	}

	question := s.gateCardTags(ctx, w, card) + card.Question
	if len(question) > maxGateCardQuestion { // also the chat service's limit
		question = card.Question
	}
	q := domain.ChatQuestion{
		Channel: card.Channel, Question: question, AllowOther: card.AllowOther,
		For: card.AllowedResponders, ReplyTo: replyTo,
		Header: gateCardHeader(inst, w), Steps: gateCardSteps(s.gateCardPath(ctx, tmpl, step, w, card.Options), step.ID),
	}
	for _, a := range attachments {
		q.AttachmentIDs = append(q.AttachmentIDs, a.id)
	}
	// Chat views that show only the card hide what is not inside it.
	inCard := slices.IndexFunc(attachments, func(a gateCardAttachment) bool { return a.video })
	if inCard < 0 {
		inCard = slices.IndexFunc(attachments, func(a gateCardAttachment) bool { return a.image })
	}
	if inCard >= 0 {
		q.MediaID = attachments[inCard].id
	}
	for i, o := range card.Options {
		q.Options = append(q.Options, domain.ChatQuestionOption{ID: o.ID, Label: o.Label, AttachmentID: o.AttachmentID, Video: optionVideo[i],
			AllowNote: o.AllowNote, RequiresNote: o.RequiresNote})
	}
	if card.QuestionMessageID, card.QuestionSeq, err = asker.AskQuestion(ctx, q); err != nil {
		return nil, err
	}
	// Read before they are superseded: these are still open in chat.
	replaced, err := s.openGateCards(ctx, w.ID, step.ID)
	if err != nil {
		log.Warn("open gate cards not read; replaced cards stay open in chat", "work_item", w.ID, "err", err)
	}
	superseded, err := s.store.SupersedeOpenGateCards(ctx, w.ID, step.ID)
	if err != nil {
		return nil, err
	}
	if err := s.store.CreateGateCard(ctx, card); err != nil {
		return nil, err
	}
	payload := map[string]any{
		"work_item_id": w.ID, "gate_card_id": card.ID, "step_id": step.ID, "channel": card.Channel,
		"question_message_id": card.QuestionMessageID, "superseded": superseded,
	}
	if chatErr := s.closeReplacedGateCards(ctx, replaced, card, req.Actor); chatErr != "" {
		payload["chat_error"] = chatErr
	}
	s.recordAudit(ctx, inst, domain.AuditEvent{
		Type: domain.AuditEventGateCardPosted, AgentID: req.Actor, WorkflowID: inst.ID, Payload: mustMarshalJSON(payload),
	})
	return s.closeIfLeftMeanwhile(ctx, tmpl, inst, card), nil
}

// openGateCards returns the open cards of an item at a step.
func (s *Service) openGateCards(ctx context.Context, workItemID, stepID string) ([]*domain.GateCard, error) {
	cards, err := s.store.ListGateCardsByWorkItem(ctx, workItemID)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(cards, func(c *domain.GateCard) bool {
		return c.Status != domain.GateCardOpen || c.StepID != stepID
	}), nil
}

// closeReplacedGateCards withdraws in chat the cards that card superseded, so that
// they no longer wait for an answer there. It returns what went wrong, if
// anything: card is posted either way.
func (s *Service) closeReplacedGateCards(ctx context.Context, replaced []*domain.GateCard, card *domain.GateCard, actor string) string {
	summary := "Superseded by a newer card"
	if card.QuestionSeq > 0 {
		summary = "Superseded by #" + card.Channel + "#" + strconv.FormatInt(card.QuestionSeq, 10)
	}
	var failed []string
	for _, old := range replaced {
		if err := s.closeGateCardInChat(ctx, old, domain.ChatQuestionResolution{
			Summary: summary, ResolvedBy: cmpOr(normalizeHandle(actor), GateCardSourceFlow), Withdrawn: true,
		}); err != nil {
			failed = append(failed, err.Error())
		}
	}
	return strings.Join(failed, "; ")
}

// closeIfLeftMeanwhile closes card if its item left the gate or was edited while
// the card was being posted, which can take minutes with attachments: the move or
// edit could not close a card that was not stored yet. It returns the card as it
// is now.
func (s *Service) closeIfLeftMeanwhile(ctx context.Context, tmpl *domain.WorkflowTemplate, inst *domain.WorkflowInstance, card *domain.GateCard) *domain.GateCard {
	now, err := s.store.GetWorkItem(ctx, card.WorkItemID)
	if err != nil {
		log.Warn("work item not read after posting its gate card", "gate_card", card.ID, "work_item", card.WorkItemID, "err", err)
		return card
	}
	// Whoever posts the card is not who moved or edited the item.
	if now.CurrentStepID == card.StepID {
		s.withdrawStaleGateCards(ctx, inst, findStep(tmpl, card.StepID), now, "")
	} else {
		s.closeLeftGateCards(withGateDecision(ctx, gateDecision{}), tmpl, inst, now, card.StepID)
	}
	if stored, err := s.store.GetGateCardByMessageID(ctx, card.QuestionMessageID); err == nil {
		return stored
	}
	return card
}

// gateCardTags is the start of a card's question that mentions the people who
// asked to be tagged by the cards of their items. Those named as responders are
// left out: the chat service tags them, because the card waits for them.
func (s *Service) gateCardTags(ctx context.Context, w *domain.WorkItem, card *domain.GateCard) string {
	return mentionPrefix(slices.DeleteFunc(s.noticeTags(ctx, domain.NoticeGateCards, w, nil), func(h string) bool {
		return slices.Contains(card.AllowedResponders, normalizeHandle(h))
	}))
}

// chatHandlePattern is what the chat service accepts as a name to mention.
var chatHandlePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// gateCardReplyTo returns the handles that the answers to a card mention:
// req.ReplyTo, else who asked, else the instance's Lead. Nobody means that they
// mention Flow itself, which posts the card.
func (s *Service) gateCardReplyTo(ctx context.Context, inst *domain.WorkflowInstance, req CreateGateCardRequest) ([]string, error) {
	var out []string
	for _, raw := range req.ReplyTo {
		h := normalizeHandle(raw)
		if h == "" || slices.Contains(out, h) {
			continue
		}
		if !chatHandlePattern.MatchString(h) {
			return nil, fmt.Errorf("%w: reply_to: %q is not a chat handle", domain.ErrValidation, raw)
		}
		out = append(out, h)
	}
	if len(out) > maxGateCardReplyTo {
		return nil, fmt.Errorf("%w: reply_to takes at most %d handles", domain.ErrValidation, maxGateCardReplyTo)
	}
	if len(out) > 0 {
		return out, nil
	}
	dir := s.listPrincipals(ctx)
	if h := firstNonEmpty(chatHandle(dir, req.Actor), chatHandle(dir, inst.Lead)); h != "" {
		return []string{h}, nil
	}
	return nil, nil
}

// chatHandle returns the chat handle of who, a username or the ID of a
// principal, or "" when they have none: Flow itself, a rule, or an ID that the
// directory doesn't know.
func chatHandle(dir []domain.Principal, who string) string {
	h := normalizeHandle(who)
	if i := slices.IndexFunc(dir, func(p domain.Principal) bool { return p.Principal == strings.TrimSpace(who) }); i >= 0 {
		h = normalizeHandle(dir[i].Username)
	}
	if h == autoStartActor || h == "anonymous" || !chatHandlePattern.MatchString(h) || opaqueID(h) {
		return ""
	}
	return h
}

// opaqueID reports whether v looks like an ID rather than a name: a UUID, a
// number or a Hive agent ID.
func opaqueID(v string) bool {
	return uuid.Validate(v) == nil || strings.Trim(v, "0123456789") == "" || strings.HasPrefix(v, "agt_")
}

func cmpOr(vals ...string) string { return firstNonEmpty(vals...) }

// normalizeHandle is a chat handle without "@", lowercased.
func normalizeHandle(h string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(h), "@"))
}

// exactHandle is a chat handle as sent, without "@". Permission checks use it,
// so that one handle never passes for another.
func exactHandle(h string) string { return strings.TrimPrefix(h, "@") }

// gateCardNoGrant is the audited reason for refusing a responder who may not
// approve or reject the instance's items.
const gateCardNoGrant = "no_grant"

// GateCardAuthorizer returns an error unless the principal with a chat handle
// may approve and reject items of an instance.
type GateCardAuthorizer func(ctx context.Context, handle, instanceID string) error

// WithGateCardAuthorizer sets the check for answers to cards; nil allows
// everyone the gate itself does. Set it before serving. Returns s for
// chaining.
func (s *Service) WithGateCardAuthorizer(f GateCardAuthorizer) *Service {
	s.gateCardAuthz = f
	return s
}

// gateCardOptions checks the options of a card for the gate step: their
// IDs (defaulting to letters), labels, actions and transitions.
func gateCardOptions(tmpl *domain.WorkflowTemplate, step *domain.Step, in []domain.GateCardOption) ([]domain.GateCardOption, error) {
	if len(in) > maxGateCardOptions {
		return nil, fmt.Errorf("%w: at most %d options", domain.ErrValidation, maxGateCardOptions)
	}
	candidates := approvalCandidates(tmpl, step)
	out := make([]domain.GateCardOption, 0, len(in))
	seen := map[string]bool{}
	for i, o := range in {
		o.ID, o.Label, o.Action = strings.TrimSpace(o.ID), strings.TrimSpace(o.Label), strings.TrimSpace(o.Action)
		o.TransitionID, o.AttachmentID = strings.TrimSpace(o.TransitionID), strings.TrimSpace(o.AttachmentID)
		if o.ID == "" {
			o.ID = string(rune('A' + i))
		}
		if seen[o.ID] {
			return nil, fmt.Errorf("%w: option id %q is used twice", domain.ErrValidation, o.ID)
		}
		seen[o.ID] = true
		if o.Label == "" || len(o.Label) > maxGateCardLabel {
			return nil, fmt.Errorf("%w: option %s needs a label of at most %d characters", domain.ErrValidation, o.ID, maxGateCardLabel)
		}
		switch o.Action {
		case domain.GateCardApprove:
		case domain.GateCardReject:
			if o.TransitionID != "" {
				return nil, fmt.Errorf("%w: option %s rejects; a rejection takes the gate's rejection branch, not transition_id", domain.ErrValidation, o.ID)
			}
		default:
			return nil, fmt.Errorf("%w: option %s: action must be approve or reject, not %q", domain.ErrValidation, o.ID, o.Action)
		}
		if o.TransitionID != "" {
			tr := findTransition(tmpl, o.TransitionID)
			if tr == nil || !slices.Contains(candidates, tr) {
				return nil, fmt.Errorf("%w: option %s: %q is not an approval transition out of step %s", domain.ErrValidation, o.ID, o.TransitionID, step.Key)
			}
			o.TransitionID = tr.ID
		}
		out = append(out, o)
	}
	return out, nil
}

// gateCardAttachment is a chat attachment Flow uploaded for a gate card.
type gateCardAttachment struct {
	id    string
	video bool
	image bool
}

func newGateCardAttachment(id, contentType, filename string) gateCardAttachment {
	return gateCardAttachment{id: id, video: isVideo(contentType, filename), image: isImage(contentType, filename)}
}

// isVideo reports whether a file is a video: by its media type, or by its
// file extension when the type says nothing.
func isVideo(contentType, filename string) bool {
	mt, _, err := mime.ParseMediaType(contentType)
	if err == nil && mt != "application/octet-stream" {
		return strings.HasPrefix(mt, "video/")
	}
	switch strings.ToLower(path.Ext(filename)) {
	case ".mp4", ".m4v", ".mov", ".webm", ".mkv":
		return true
	}
	return false
}

// isImage reports whether a file is a picture that a card can show: by its
// media type, or by its file extension when the type says nothing. SVG is
// not, because it can carry scripts.
func isImage(contentType, filename string) bool {
	mt, _, err := mime.ParseMediaType(contentType)
	if err == nil && mt != "application/octet-stream" {
		return strings.HasPrefix(mt, "image/") && mt != "image/svg+xml"
	}
	switch strings.ToLower(path.Ext(filename)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".avif":
		return true
	}
	return false
}

// findItemAttachment returns the attachment of list, an item's attachments
// oldest first, that id names: by its ID, or the newest video for
// GateCardLatestVideo. It returns nil if there is none.
func findItemAttachment(list []*domain.WorkItemAttachment, id string) *domain.WorkItemAttachment {
	for _, a := range slices.Backward(list) {
		if a.ID == id || id == GateCardLatestVideo && isVideo(a.ContentType, a.Filename) {
			return a
		}
	}
	return nil
}

func errNoVideoAttachment(workItemID string) error {
	return fmt.Errorf("%w: %s has no video attachment", domain.ErrValidation, workItemID)
}

// gateCardItemAttachments resolves ids (attachment IDs of the item, or
// GateCardLatestVideo) among list, the item's attachments. An attachment named
// twice is returned once. It checks them, and those of optionFiles that are not
// nil, against the chat's upload limit.
func (s *Service) gateCardItemAttachments(ctx context.Context, workItemID string, list []*domain.WorkItemAttachment, ids []string, optionFiles []*domain.WorkItemAttachment) ([]*domain.WorkItemAttachment, error) {
	check := slices.DeleteFunc(slices.Clone(optionFiles), func(a *domain.WorkItemAttachment) bool { return a == nil })
	if len(ids) == 0 && len(check) == 0 {
		return nil, nil
	}
	if err := s.requireMedia(); err != nil {
		return nil, err
	}
	up, ok := s.chat.(domain.ChatAttachments)
	if !ok {
		return nil, fmt.Errorf("%w: the chat provider can't take attachments", domain.ErrInvalidState)
	}
	var out []*domain.WorkItemAttachment
	for _, id := range ids {
		id = strings.TrimSpace(id)
		found := findItemAttachment(list, id)
		switch {
		case found == nil && id == GateCardLatestVideo:
			return nil, errNoVideoAttachment(workItemID)
		case found == nil:
			return nil, fmt.Errorf("%w: attachment %q is not an attachment of %s", domain.ErrValidation, id, workItemID)
		case !slices.Contains(out, found):
			out = append(out, found)
		}
	}
	cfg, err := up.MediaConfig(ctx)
	if err != nil {
		return nil, err
	}
	if !cfg.Enabled {
		return nil, fmt.Errorf("%w: the chat takes no attachments", domain.ErrInvalidState)
	}
	for _, a := range append(check, out...) {
		if cfg.MaxUploadBytes > 0 && a.SizeBytes > cfg.MaxUploadBytes {
			return nil, fmt.Errorf("%w for the chat: %s (%s) is %d bytes, the limit is %d",
				ErrAttachmentTooLarge, a.ID, a.Filename, a.SizeBytes, cfg.MaxUploadBytes)
		}
	}
	return out, nil
}

// uploadItemAttachments streams work item attachments from the media store
// to channel, returning the uploads in order.
func (s *Service) uploadItemAttachments(ctx context.Context, channel string, list []*domain.WorkItemAttachment) ([]gateCardAttachment, error) {
	if len(list) == 0 {
		return nil, nil
	}
	up, ok := s.chat.(domain.ChatAttachments)
	if !ok {
		return nil, fmt.Errorf("%w: the chat provider can't take attachments", domain.ErrInvalidState)
	}
	out := make([]gateCardAttachment, 0, len(list))
	for _, a := range list {
		id, err := s.uploadItemAttachment(ctx, up, channel, a)
		if err != nil {
			return nil, fmt.Errorf("upload item attachment %s: %w", a.ID, err)
		}
		out = append(out, newGateCardAttachment(id, a.ContentType, a.Filename))
	}
	return out, nil
}

func (s *Service) uploadItemAttachment(ctx context.Context, up domain.ChatAttachments, channel string, a *domain.WorkItemAttachment) (string, error) {
	body, err := s.media.Store.Open(ctx, a.StorageKey)
	if errors.Is(err, media.ErrNotFound) {
		return "", fmt.Errorf("%w: its file is missing from the media store", domain.ErrValidation)
	}
	if err != nil {
		return "", err
	}
	defer body.Close()
	return up.UploadAttachment(ctx, channel, a.Filename, a.ContentType, body, a.SizeBytes)
}

// copyGateCardAttachments downloads each attachment for p and uploads it again
// to channel, returning the copies in order.
func (s *Service) copyGateCardAttachments(ctx context.Context, p domain.TokenPerson, channel string, ids []string) ([]gateCardAttachment, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	up, ok := s.chat.(domain.ChatAttachments)
	if !ok {
		return nil, fmt.Errorf("%w: the chat provider can't copy attachments", domain.ErrInvalidState)
	}
	out := make([]gateCardAttachment, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		copied, err := s.copyChatAttachment(ctx, p, up, channel, id)
		if err != nil {
			return nil, fmt.Errorf("copy attachment %s: %w", id, err)
		}
		out = append(out, copied)
	}
	return out, nil
}

func (s *Service) copyChatAttachment(ctx context.Context, p domain.TokenPerson, up domain.ChatAttachments, channel, id string) (gateCardAttachment, error) {
	ctx, cancel := context.WithTimeout(ctx, gateCardAttachmentTimeout)
	defer cancel()
	f, err := s.downloadChatAttachment(ctx, p, id)
	if err != nil {
		return gateCardAttachment{}, err
	}
	defer f.Body.Close()
	body, size := io.Reader(f.Body), f.Size
	if size < 0 {
		// The upload needs the size: spool the file first.
		tmp, err := os.CreateTemp("", "flow-gate-card-*")
		if err != nil {
			return gateCardAttachment{}, err
		}
		defer func() {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}()
		if size, err = io.Copy(tmp, f.Body); err != nil {
			return gateCardAttachment{}, err
		}
		if _, err := tmp.Seek(0, io.SeekStart); err != nil {
			return gateCardAttachment{}, err
		}
		body = tmp
	}
	newID, err := up.UploadAttachment(ctx, channel, f.Filename, f.ContentType, body, size)
	if err != nil {
		return gateCardAttachment{}, err
	}
	return newGateCardAttachment(newID, f.ContentType, f.Filename), nil
}

// ListGateCards returns an item's gate cards, newest first.
func (s *Service) ListGateCards(ctx context.Context, workItemID string) ([]*domain.GateCard, error) {
	if _, err := s.store.GetWorkItem(ctx, workItemID); err != nil {
		return nil, err
	}
	return s.store.ListGateCardsByWorkItem(ctx, workItemID)
}

// GateCardAnswer is an answer to a question card (Sharkfin's
// a2ui.responded event).
type GateCardAnswer struct {
	QuestionMessageID int64
	ReplyMessageID    int64
	Responder         string
	ResponderType     string
	SelectedIDs       []string
	// OtherText is a free-text answer of its own. With an option it never
	// approves.
	OtherText string
	// Note goes with the chosen option, and may go with an approval.
	Note string
	// ResponseID is the chat's ID of the answer, for showing what it led to.
	ResponseID int64
}

// Outcomes of AnswerGateCard.
const (
	GateCardOutcomeUnknown   = "unknown"   // no card has the question
	GateCardOutcomeDuplicate = "duplicate" // this answer already resolved it
	GateCardOutcomeStale     = "stale"     // closed, or the item moved on
	GateCardOutcomeIgnored   = "ignored"   // no usable choice
	GateCardOutcomeDenied    = "denied"    // responder or decision refused
	GateCardOutcomeApproved  = "approved"
	GateCardOutcomeRejected  = "rejected"
)

// AnswerGateCard applies an answer to a gate card: as the responder's
// approval or rejection of the item, so guards, approver roles and
// self-approval checks apply to the responder. It returns the outcome and
// an error only when the answer could not be processed (a store failure);
// refused answers are audited and leave the item where it is. Who answers a
// card whose item changed after it was posted is told so in the card's channel.
func (s *Service) AnswerGateCard(ctx context.Context, ans GateCardAnswer) (string, error) {
	// Answers are applied one at a time, so two answers can't both act
	// on the same card.
	s.gateCardAnswers.Lock()
	defer s.gateCardAnswers.Unlock()
	card, err := s.store.GetGateCardByMessageID(ctx, ans.QuestionMessageID)
	if errors.Is(err, domain.ErrNotFound) {
		return GateCardOutcomeUnknown, nil
	}
	if err != nil {
		return "", err
	}
	responder := normalizeHandle(ans.Responder)
	if s.external != nil && s.external.OwnsName(ctx, exactHandle(ans.Responder)) {
		ctx = context.WithValue(ctx, externalResponderKey{}, true)
	}
	logger := log.With("gate_card", card.ID, "work_item", card.WorkItemID, "responder", responder, "reply", ans.ReplyMessageID)
	if card.Status == domain.GateCardResolved && card.ResolvedReplyMessageID == ans.ReplyMessageID {
		return GateCardOutcomeDuplicate, nil
	}
	// A card withdrawn because its item was edited may still get the answer of
	// someone who saw it open: they are told below that it did not count.
	withdrawn := card.Status == domain.GateCardSuperseded && card.SubjectDigest != ""
	if card.Status != domain.GateCardOpen && !withdrawn {
		logger.Info("gate card answer ignored: card is not open", "status", card.Status)
		return GateCardOutcomeStale, nil
	}
	w, err := s.store.GetWorkItem(ctx, card.WorkItemID)
	if errors.Is(err, domain.ErrNotFound) {
		logger.Info("gate card answer ignored: work item is gone")
		return GateCardOutcomeStale, nil
	}
	if err != nil {
		return "", err
	}
	if w.CurrentStepID != card.StepID {
		logger.Info("gate card answer ignored: work item left the step", "step", w.CurrentStepID)
		return GateCardOutcomeStale, nil
	}
	history, err := s.store.GetTransitionHistory(ctx, w.ID)
	if err != nil {
		return "", err
	}
	if card.CreatedAt.Before(visitStart(history, card.StepID)) {
		logger.Info("gate card answer ignored: work item came to the step again since")
		return GateCardOutcomeStale, nil
	}
	inst, _ := s.store.GetInstance(ctx, card.InstanceID)
	deny := func(reason string, detail error) (string, error) {
		payload := map[string]any{"work_item_id": card.WorkItemID, "gate_card_id": card.ID, "step_id": card.StepID,
			"responder": responder, "responder_type": ans.ResponderType, "reply_message_id": ans.ReplyMessageID, "reason": reason}
		if detail != nil {
			payload["error"] = detail.Error()
		}
		s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventGateCardDenied, AgentID: responder, WorkflowID: card.InstanceID,
			Payload: mustMarshalJSON(payload)})
		logger.Warn("gate card answer refused", "reason", reason, "err", detail)
		return GateCardOutcomeDenied, nil
	}
	if responder == "" {
		return deny("no responder", nil)
	}
	if len(card.AllowedResponders) > 0 && !slices.Contains(card.AllowedResponders, responder) {
		return deny("responder may not answer this card", nil)
	}
	// Who a card asks only narrows who may answer. The responder needs the
	// grant that approving in Flow does either way.
	if s.gateCardAuthz != nil {
		if err := s.gateCardAuthz(ctx, exactHandle(ans.Responder), card.InstanceID); err != nil {
			return deny(gateCardNoGrant, err)
		}
	}

	outsider, _ := ctx.Value(externalResponderKey{}).(bool)
	var who cardResponder
	if outsider {
		who.approver.Kind = ApproverExternal
	} else if who = s.resolveResponder(ctx, exactHandle(ans.Responder), ans.ResponderType); who.refused != "" {
		return deny(who.refused, nil)
	}
	if withdrawn {
		missed, err := s.answerMissedEdit(ctx, card)
		if err != nil {
			return "", err
		}
		if !missed {
			logger.Info("gate card answer ignored: a newer card shows the same")
			return GateCardOutcomeStale, nil
		}
		s.tellAnswerNotApplied(ctx, inst, w, card, ans)
		return deny(gateCardItemChanged, nil)
	}

	var action, transitionID, optionID string
	comment, note := strings.TrimSpace(ans.OtherText), strings.TrimSpace(ans.Note)
	switch {
	case len(ans.SelectedIDs) > 1:
		return deny("more than one option chosen", nil)
	case len(ans.SelectedIDs) == 0 && note != "":
		return deny("note without an option", nil)
	case len(ans.SelectedIDs) == 1:
		o := card.Option(ans.SelectedIDs[0])
		if o == nil {
			logger.Info("gate card answer ignored: unknown option", "selected", ans.SelectedIDs)
			return GateCardOutcomeIgnored, nil
		}
		action, transitionID, optionID = o.Action, o.TransitionID, o.ID
		if action == domain.GateCardApprove && comment != "" {
			// Notes ask for changes, so the answer is no plain approval.
			if card.OtherAction != domain.GateCardReject {
				return deny("approved with notes", nil)
			}
			action, transitionID = domain.GateCardReject, ""
			break
		}
		switch {
		case note == "" && o.RequiresNote:
			return deny("the option needs a note", nil)
		case note != "" && !o.AllowNote && !o.RequiresNote:
			return deny("the option takes no note", nil)
		case note != "":
			comment = note
		}
	case comment != "" && card.AllowOther && card.OtherAction != "":
		if action = card.OtherAction; action != domain.GateCardReject {
			return deny("notes never approve", nil)
		}
	default:
		logger.Info("gate card answer ignored: nothing usable chosen")
		return GateCardOutcomeIgnored, nil
	}

	outcome := GateCardOutcomeApproved
	// The answer resolves this card itself; it is not closed from Flow.
	answering := &answeringCard{id: card.ID}
	ctx = withAnsweringGateCard(ctx, answering)
	switch action {
	case domain.GateCardApprove:
		_, err = s.ApproveItem(ctx, ApproveRequest{WorkItemID: w.ID, AgentID: responder, CallerID: responder,
			Comment: comment, TransitionID: transitionID, SubjectDigest: card.SubjectDigest, AuthMethod: who.authMethod, Approver: who.approver})
	case domain.GateCardReject:
		outcome = GateCardOutcomeRejected
		_, err = s.RejectItem(ctx, RejectRequest{WorkItemID: w.ID, AgentID: responder, CallerID: responder, Comment: comment,
			AuthMethod: who.authMethod, Approver: who.approver})
	default:
		return deny("unknown action "+action, nil)
	}
	if errors.Is(err, domain.ErrGateSubjectMismatch) && !IsRecordedButBlocked(err) {
		s.withdrawGateCard(ctx, inst, card, "")
		s.tellAnswerNotApplied(ctx, inst, w, card, ans)
		return deny(gateCardItemChanged, err)
	}
	// An approval recorded whose advance was blocked (a hook failed) still
	// resolves the card: approving again retries the advance.
	if err != nil && !IsRecordedButBlocked(err) {
		return deny(action+" refused", err)
	}
	if err != nil {
		logger.Warn("gate card decision recorded but the item did not move", "err", err)
	} else {
		// Nil unless the decision moved the item, as with a vote that is not
		// the last one needed.
		s.showGateCardOutcome(ctx, card, ans.ResponseID, answering.outcome.Load())
	}
	if rerr := s.store.ResolveGateCard(ctx, card.ID, ans.ReplyMessageID, responder, time.Now()); rerr != nil {
		if errors.Is(rerr, domain.ErrInvalidState) {
			logger.Warn("gate card resolved concurrently", "err", rerr)
			return outcome, nil
		}
		return "", rerr
	}
	payload := map[string]any{"work_item_id": card.WorkItemID, "gate_card_id": card.ID, "step_id": card.StepID,
		"decision": action, "option_id": optionID, "responder": responder, "responder_type": ans.ResponderType,
		"reply_message_id": ans.ReplyMessageID, "question_message_id": card.QuestionMessageID}
	if transitionID != "" {
		payload["transition_id"] = transitionID
	}
	if comment != "" {
		payload["comment"] = comment
	}
	if err != nil {
		payload["error"] = err.Error()
	}
	s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventGateCardResolved, AgentID: responder, WorkflowID: card.InstanceID,
		Payload: mustMarshalJSON(payload)})
	return outcome, nil
}

// gateCardResolveTimeout bounds closing one card in chat.
const gateCardResolveTimeout = 10 * time.Second

// GateCardSourceFlow marks cards Flow closed itself, and the chat webhooks
// that result from it.
const GateCardSourceFlow = "flow"

// gateDecision is who moved an item and how, for closing its open gate
// cards when it leaves the gate.
type gateDecision struct {
	actor    string
	decision string // GateCardApprove, GateCardReject or "" (a transition)
	// transitionID is the transition taken, if known.
	transitionID string
	// subjectID is the gate subject the decision is for, if any: the item
	// moves only while it is still the current one.
	subjectID string
	// overMaxWIP lets the item move although the instance has enough in
	// progress: nobody chose this move, and it must not fail for that.
	overMaxWIP bool
}

type gateDecisionKey struct{}

// withGateDecision records on ctx who moves the item and how.
func withGateDecision(ctx context.Context, d gateDecision) context.Context {
	return context.WithValue(ctx, gateDecisionKey{}, d)
}

func gateDecisionFrom(ctx context.Context) gateDecision {
	d, _ := ctx.Value(gateDecisionKey{}).(gateDecision)
	return d
}

// closeGateCardInChat closes a card's question in chat as r says, without a
// reply there. A failure is logged and returned; it is nil without a chat
// provider that closes questions.
func (s *Service) closeGateCardInChat(ctx context.Context, card *domain.GateCard, r domain.ChatQuestionResolution) error {
	resolver, ok := s.chat.(domain.ChatQuestionResolver)
	if !ok {
		return nil
	}
	r.Channel, r.Seq, r.MessageID = card.Channel, card.QuestionSeq, card.QuestionMessageID
	r.Silent, r.Source = true, GateCardSourceFlow
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), gateCardResolveTimeout)
	defer cancel()
	if err := resolver.ResolveQuestion(rctx, r); err != nil {
		log.Warn("gate card not closed in chat", "gate_card", card.ID, "work_item", card.WorkItemID, "err", err)
		return err
	}
	return nil
}

// closeLeftGateCards closes the open gate cards of an item at the step it
// just left: in chat (Sharkfin's a2ui-resolve, so the card shows the
// outcome and can no longer be answered) and in Flow.
func (s *Service) closeLeftGateCards(ctx context.Context, tmpl *domain.WorkflowTemplate, inst *domain.WorkflowInstance, item *domain.WorkItem, fromStepID string) {
	if fromStepID == "" || fromStepID == item.CurrentStepID {
		return
	}
	cards, err := s.store.ListGateCardsByWorkItem(ctx, item.ID)
	if err != nil {
		log.Warn("gate cards of a moved item not read; open cards stay open", "work_item", item.ID, "err", err)
		return
	}
	answering := answeringGateCard(ctx)
	d := gateDecisionFrom(ctx)
	actor := normalizeHandle(d.actor)
	toName := item.CurrentStepID
	if st := findStep(tmpl, item.CurrentStepID); st != nil {
		toName = cmpOr(st.Name, st.Key)
	}
	for _, card := range cards {
		if card.Status != domain.GateCardOpen || card.StepID != fromStepID {
			continue
		}
		outcome := s.gateCardOutcome(ctx, tmpl, item, card, d.decision)
		if answering.is(card) {
			answering.outcome.CompareAndSwap(nil, outcome)
			continue
		}
		verb := "Moved"
		switch d.decision {
		case domain.GateCardApprove:
			verb = "Approved"
		case domain.GateCardReject:
			verb = "Rejected"
		}
		summary := verb + " in Flow"
		if actor != "" {
			summary += " by @" + actor
		}
		summary += ": " + item.ID + " moved to " + toName
		chatErr := s.closeGateCardInChat(ctx, card, domain.ChatQuestionResolution{
			Summary: summary, ResolvedBy: actor, Choices: gateCardChoices(card, d), Outcome: outcome,
		})
		if err := s.store.ResolveGateCard(ctx, card.ID, 0, cmpOr(actor, GateCardSourceFlow), time.Now()); err != nil && !errors.Is(err, domain.ErrInvalidState) {
			log.Warn("gate card not marked resolved", "gate_card", card.ID, "err", err)
			continue
		}
		payload := map[string]any{"work_item_id": item.ID, "gate_card_id": card.ID, "step_id": card.StepID,
			"to_step_id": item.CurrentStepID, "decision": d.decision, "responder": actor, "source": GateCardSourceFlow,
			"question_message_id": card.QuestionMessageID}
		if chatErr != nil {
			payload["chat_error"] = chatErr.Error()
		}
		s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventGateCardResolved, AgentID: actor, WorkflowID: card.InstanceID,
			Payload: mustMarshalJSON(payload)})
	}
}

// gateCardChoices are the card's options matching a decision made in Flow.
func gateCardChoices(card *domain.GateCard, d gateDecision) []string {
	if d.decision == "" {
		return nil
	}
	var fallback string
	for _, o := range card.Options {
		if o.Action != d.decision {
			continue
		}
		if d.transitionID != "" && o.TransitionID == d.transitionID {
			return []string{o.ID}
		}
		if fallback == "" && (o.TransitionID == "" || d.transitionID == "") {
			fallback = o.ID
		}
	}
	if fallback == "" {
		return nil
	}
	return []string{fallback}
}
