// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"io"
	"time"
)

// Gate card states.
const (
	GateCardOpen       = "open"
	GateCardResolved   = "resolved"
	GateCardSuperseded = "superseded"
)

// Gate card decisions: what choosing an option does to the item.
const (
	GateCardApprove = "approve"
	GateCardReject  = "reject"
)

// GateCardOption is one choice of a gate card.
type GateCardOption struct {
	// ID is the option's ID on the question card ("A", "B", ...).
	ID    string `json:"id"`
	Label string `json:"label"`
	// Action is GateCardApprove or GateCardReject.
	Action string `json:"action"`
	// TransitionID, for an approve option, is the outgoing transition of
	// the gate step the approval takes.
	TransitionID string `json:"transition_id,omitempty"`
	// AttachmentID is the chat attachment shown with the option. Flow
	// owns it: it is uploaded from the work item's or the caller's attachment.
	AttachmentID string `json:"attachment_id,omitempty"`
	// AllowNote: the choice may come with a note, the comment of the decision.
	// RequiresNote: it needs one.
	AllowNote    bool `json:"allow_note,omitempty"`
	RequiresNote bool `json:"requires_note,omitempty"`
}

// GateCard is a chat question card that approves or rejects a work item at
// a gate step. Its answer arrives as a chat webhook and is applied as the
// responder's approval or rejection, so guards and approver checks apply.
type GateCard struct {
	ID         string
	WorkItemID string
	InstanceID string
	StepID     string
	Channel    string
	// QuestionMessageID is the chat message ID of the question; answers
	// name it.
	QuestionMessageID int64
	QuestionSeq       int64
	Question          string
	Options           []GateCardOption
	// AllowOther allows a free-text answer, applied as OtherAction with
	// the text as the comment: it rejects or does nothing, never approves.
	AllowOther  bool
	OtherAction string
	// AllowedResponders, when not empty, are the only handles whose answers
	// count.
	AllowedResponders []string
	// SubjectID and SubjectDigest name the GateSubject the card was posted for,
	// if the gate has one: its answer approves that and nothing newer.
	SubjectID     string
	SubjectDigest string
	// Status is GateCardOpen until the card is answered (resolved), or a
	// newer card for the same item and step replaces it or its item changes
	// so that the card no longer shows what is approved (superseded).
	Status                 string
	ResolvedReplyMessageID int64
	ResolvedBy             string
	ResolvedAt             *time.Time
	CreatedAt              time.Time
}

// Option returns the option with the given ID, or nil.
func (c *GateCard) Option(id string) *GateCardOption {
	for i := range c.Options {
		if c.Options[i].ID == id {
			return &c.Options[i]
		}
	}
	return nil
}

// GateCardStore persists gate cards.
type GateCardStore interface {
	// CreateGateCard stores c. It returns ErrAlreadyExists when a card for
	// the same question message exists.
	CreateGateCard(ctx context.Context, c *GateCard) error
	// GetGateCardByMessageID returns ErrNotFound when no card has that
	// question message.
	GetGateCardByMessageID(ctx context.Context, questionMessageID int64) (*GateCard, error)
	// ListGateCardsByWorkItem returns an item's cards, newest first.
	ListGateCardsByWorkItem(ctx context.Context, workItemID string) ([]*GateCard, error)
	// ResolveGateCard marks an open card resolved by replyMessageID. It
	// returns ErrInvalidState when the card is not open, so only one
	// answer resolves a card.
	ResolveGateCard(ctx context.Context, id string, replyMessageID int64, resolvedBy string, at time.Time) error
	// SupersedeOpenGateCards marks the open cards of an item at a step
	// superseded and returns how many it marked.
	SupersedeOpenGateCards(ctx context.Context, workItemID, stepID string) (int64, error)
	// SupersedeGateCard marks one card superseded if it is open, and reports
	// whether it did: only one of several callers gets true.
	SupersedeGateCard(ctx context.Context, id string) (bool, error)
}

// ChatQuestion is a question card with options to choose from.
type ChatQuestion struct {
	Channel  string
	Question string
	Options  []ChatQuestionOption
	// Multi allows several options; AllowOther a free-text answer.
	Multi      bool
	AllowOther bool
	// For, when not empty, are the only handles who may answer.
	For []string
	// ReplyTo, when not empty, are the handles the answers mention instead of
	// the asker.
	ReplyTo []string
	// AttachmentIDs are pending uploads shown with the question.
	AttachmentIDs []string
	// MediaID, when not empty, is the one of AttachmentIDs, a video or a
	// picture, shown inside the card. A provider that can't show it there posts the card without.
	MediaID string
	// Header names what the question is about, and Steps where that is now.
	Header *ChatQuestionHeader
	Steps  []ChatQuestionStep
}

// ChatQuestionHeader names the subject of a question. Its texts are one line of
// plain text each.
type ChatQuestionHeader struct {
	Title    string
	Subtitle string
	// Icon is a name that the chat service knows.
	Icon string
	// ActionLabel names the link ActionURL: an https URL or a path in the Fort.
	ActionLabel string
	ActionURL   string
}

// States of a ChatQuestionStep.
const (
	ChatStepDone     = "done"
	ChatStepCurrent  = "current"
	ChatStepUpcoming = "upcoming"
)

// ChatQuestionStep is one step of a question's subject.
type ChatQuestionStep struct {
	Label string
	State string
}

// ChatQuestionOutcome says what the answer to a question led to. It is only
// shown, and is no part of the answer.
type ChatQuestionOutcome struct {
	// Verb follows "You" or a name, as in "You approved this."
	Verb string
	// Detail is one sentence.
	Detail string
	// Steps replace those of the question; empty keeps them.
	Steps []ChatQuestionStep
}

// ChatQuestionOption is one option of a ChatQuestion.
type ChatQuestionOption struct {
	ID    string
	Label string
	// AttachmentID is a pending upload shown with the option: a picture, or
	// a video if Video is set. It counts as an attachment of the question.
	// A provider that can't show it there shows it with the question.
	AttachmentID string
	Video        bool
	// AllowNote: the choice may come with a note. RequiresNote: it needs one.
	AllowNote    bool
	RequiresNote bool
}

// ChatQuestions is implemented by a ChatProvider that can post question
// cards and whose answers arrive at Flow's chat webhook.
type ChatQuestions interface {
	// AskQuestion posts q and returns the question message's ID and its
	// sequence number in the channel.
	AskQuestion(ctx context.Context, q ChatQuestion) (messageID, seq int64, err error)
}

// ChatAttachmentFile is a downloaded chat attachment. Body must be closed.
type ChatAttachmentFile struct {
	Body        io.ReadCloser
	Filename    string
	ContentType string
	// Size is -1 when unknown.
	Size int64
}

// ChatAttachmentDownloader is implemented by a ChatProvider that can
// download attachments Flow may read, so it can upload them again as its own.
type ChatAttachmentDownloader interface {
	DownloadAttachment(ctx context.Context, id string) (*ChatAttachmentFile, error)
}

// TokenPerson names a person by the claims of an OIDC token that Flow verified.
// It is never filled from a username, a created_by or a request, nor from a
// subject that Flow prefixed for an additional issuer. The zero value is nobody.
type TokenPerson struct {
	// Issuer is the exact iss claim.
	Issuer string
	// Subject is the sub claim as the issuer wrote it.
	Subject string
}

// ChatAttachmentAccess is implemented by a ChatProvider that knows what other
// people may read. Flow downloads attachments with its own identity, so it asks
// before each copy that it makes for someone.
type ChatAttachmentAccess interface {
	// CanReadAttachment reports whether p may read the bytes of an attachment
	// now. Any error means no. The answer must not be stored.
	CanReadAttachment(ctx context.Context, p TokenPerson, id string) (bool, error)
}

// ChatQuestionResolution closes a question card that was decided outside
// chat (in Flow itself).
type ChatQuestionResolution struct {
	Channel string
	// Seq is the question's sequence number in Channel; when 0, MessageID
	// names the question.
	Seq       int64
	MessageID int64
	Summary   string
	// ResolvedBy is the handle of who decided.
	ResolvedBy string
	// Choices are the option IDs the decision corresponds to, if any.
	Choices []string
	// Silent resolves without notifying the channel.
	Silent bool
	// Withdrawn takes the question back instead of marking it answered.
	Withdrawn bool
	// Source names who resolved it ("flow"), so that the resulting
	// a2ui.responded webhook can be told from a real answer.
	Source string
	// Outcome, if not nil, is what the decision led to.
	Outcome *ChatQuestionOutcome
}

// ChatQuestionResolver is implemented by a ChatProvider that can close
// question cards. Resolving a card that is already closed is no error.
type ChatQuestionResolver interface {
	ResolveQuestion(ctx context.Context, r ChatQuestionResolution) error
}

// ChatQuestionOutcomes is implemented by a ChatProvider that can show on a
// question what its answer led to.
type ChatQuestionOutcomes interface {
	// UpdateQuestionOutcome sets the outcome shown for answer responseID of a
	// question Flow asked. The answer itself stays as it is. Repeating it
	// changes nothing. It returns ErrInvalidState when the question has
	// another answer, or none.
	UpdateQuestionOutcome(ctx context.Context, messageID, responseID int64, o ChatQuestionOutcome) error
}
