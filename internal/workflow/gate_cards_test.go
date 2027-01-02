// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/sharkfin"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
)

// gateChat is a chat provider that posts question cards and copies
// attachments.
type gateChat struct {
	recordingChat
	gmu       sync.Mutex
	questions []domain.ChatQuestion
	downloads []string
	uploads   []string // "<channel>:<filename>:<content>"
	outcomes  []shownOutcome
	askErr    error
	// canRead answers for testPerson; nil allows everything.
	canRead func(id string) (bool, error)
	checks  []string // attachment IDs asked about
}

// testPerson is the one person whom gateChat knows.
var testPerson = domain.TokenPerson{Issuer: "https://id.example.com", Subject: "1001"}

func (c *gateChat) CanReadAttachment(_ context.Context, p domain.TokenPerson, id string) (bool, error) {
	c.gmu.Lock()
	defer c.gmu.Unlock()
	c.checks = append(c.checks, id)
	if p != testPerson {
		return false, nil
	}
	if c.canRead == nil {
		return true, nil
	}
	return c.canRead(id)
}

func (c *gateChat) AskQuestion(_ context.Context, q domain.ChatQuestion) (int64, int64, error) {
	c.gmu.Lock()
	defer c.gmu.Unlock()
	if c.askErr != nil {
		return 0, 0, c.askErr
	}
	c.questions = append(c.questions, q)
	n := int64(len(c.questions))
	return 1000 + n, 10 + n, nil
}

// shownOutcome is an outcome shown on an answered question.
type shownOutcome struct {
	messageID, responseID int64
	domain.ChatQuestionOutcome
}

func (c *gateChat) UpdateQuestionOutcome(_ context.Context, messageID, responseID int64, o domain.ChatQuestionOutcome) error {
	c.gmu.Lock()
	defer c.gmu.Unlock()
	c.outcomes = append(c.outcomes, shownOutcome{messageID, responseID, o})
	return nil
}

func (c *gateChat) DownloadAttachment(_ context.Context, id string) (*domain.ChatAttachmentFile, error) {
	c.gmu.Lock()
	defer c.gmu.Unlock()
	if id == "att_missing" {
		return nil, fmt.Errorf("%w: no such attachment", domain.ErrNotFound)
	}
	c.downloads = append(c.downloads, id)
	body := "data-" + id
	size := int64(len(body))
	if strings.HasSuffix(id, "_stream") {
		size = -1 // unknown: measured before the upload
	}
	if id == "att_video" {
		return &domain.ChatAttachmentFile{Body: io.NopCloser(strings.NewReader(body)), Filename: id + ".mp4", ContentType: "video/mp4", Size: size}, nil
	}
	return &domain.ChatAttachmentFile{Body: io.NopCloser(strings.NewReader(body)), Filename: id + ".png", ContentType: "image/png", Size: size}, nil
}

func (c *gateChat) MediaConfig(context.Context) (*domain.ChatMediaConfig, error) {
	return &domain.ChatMediaConfig{Enabled: true, MaxUploadBytes: 1 << 20, MaxAttachments: 10}, nil
}

func (c *gateChat) UploadAttachment(_ context.Context, channel, filename, _ string, r io.Reader, size int64) (string, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return "", err
	}
	if int64(len(b)) != size {
		return "", fmt.Errorf("size %d, read %d", size, len(b))
	}
	c.gmu.Lock()
	defer c.gmu.Unlock()
	c.uploads = append(c.uploads, channel+":"+filename+":"+string(b))
	return fmt.Sprintf("att_flow_%d", len(c.uploads)), nil
}

const (
	showTemplate = "tpl_show"
	// The project agents the review gate keeps out, as in ShowRunner's
	// stp_sv_kaz_review.
	notAgents = `!(actor.agent_id in ["show-lead", "show-dev"])`
)

type gateCardFixture struct {
	store domain.Store
	svc   *Service
	chat  *gateChat
	inst  *domain.WorkflowInstance
}

// newGateCardFixture seeds a template with a human-only review gate:
//
//	draft --submit--> review --publish--> published
//	                         --schedule-> scheduled
//	                         --rework---> draft (rejection)
//
// Every transition out of review is guarded by notAgents.
func newGateCardFixture(t *testing.T, rules ...domain.InstanceRule) *gateCardFixture {
	t.Helper()
	ctx := context.Background()
	store, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	steps := []domain.Step{
		{ID: "stp_draft", Key: "draft", Name: "Draft", Type: domain.StepTypeTask, Position: 0},
		{ID: "stp_review", Key: "review", Name: "Kaz review", Type: domain.StepTypeGate, Position: 1,
			Approval: &domain.ApprovalConfig{Mode: domain.ApprovalModeAny, RequiredApprovers: 1, RejectionStepID: "stp_draft"}},
		{ID: "stp_published", Key: "published", Name: "Published", Type: domain.StepTypeTask, Position: 2},
		{ID: "stp_scheduled", Key: "scheduled", Name: "Scheduled", Type: domain.StepTypeTask, Position: 3},
	}
	trs := []domain.Transition{
		{ID: "tr_submit", Key: "submit", Name: "Submit", FromStepID: "stp_draft", ToStepID: "stp_review"},
		{ID: "tr_publish", Key: "publish", Name: "Publish", FromStepID: "stp_review", ToStepID: "stp_published", Guard: notAgents},
		{ID: "tr_schedule", Key: "schedule", Name: "Schedule", FromStepID: "stp_review", ToStepID: "stp_scheduled", Guard: notAgents},
		{ID: "tr_rework", Key: "rework", Name: "Rework", FromStepID: "stp_review", ToStepID: "stp_draft", Guard: notAgents},
	}
	for i := range steps {
		steps[i].TemplateID = showTemplate
	}
	for i := range trs {
		trs[i].TemplateID = showTemplate
	}
	if err := store.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: showTemplate, Name: "show", Version: 1, Steps: steps, Transitions: trs}); err != nil {
		t.Fatal(err)
	}
	chat := &gateChat{}
	svc := New(store, nil, evaluators.New()).WithChat(chat)
	svc.rules.delays = []time.Duration{0, 0}
	inst := &domain.WorkflowInstance{
		ID: "ins_show", Key: "show", TemplateID: showTemplate, TemplateVersion: 1, TeamID: "team", Name: "show", Rules: rules,
		IntegrationConfigs: []domain.IntegrationConfig{{ID: "ic_show", InstanceID: "ins_show", AdapterType: RuntimeAdapterType,
			Config: json.RawMessage(`{"notify_channel":"show"}`)}},
	}
	if err := svc.CheckInstanceRules(ctx, inst); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}
	return &gateCardFixture{store: store, svc: svc, chat: chat, inst: inst}
}

// item creates an item and submits it to the review gate.
func (f *gateCardFixture) item(t *testing.T, id, fields string) *domain.WorkItem {
	t.Helper()
	ctx := context.Background()
	w := &domain.WorkItem{ID: id, InstanceID: f.inst.ID, Title: "Episode " + id, CurrentStepID: "stp_draft", Priority: domain.PriorityNormal}
	if fields != "" {
		w.Fields = json.RawMessage(fields)
	}
	if err := f.store.CreateWorkItem(ctx, w); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.TransitionItem(ctx, TransitionRequest{WorkItemID: id, TransitionID: "tr_submit", ActorAgentID: "show-dev"}); err != nil {
		t.Fatal(err)
	}
	f.svc.WaitRules()
	got, _ := f.store.GetWorkItem(ctx, id)
	return got
}

func (f *gateCardFixture) stepOf(t *testing.T, id string) string {
	t.Helper()
	w, err := f.store.GetWorkItem(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return w.CurrentStepID
}

func (f *gateCardFixture) approvals(t *testing.T, id string) []*domain.Approval {
	t.Helper()
	a, err := f.store.ListApprovals(context.Background(), id, "")
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (f *gateCardFixture) audits(t *testing.T, typ domain.AuditEventType) []*domain.AuditEvent {
	t.Helper()
	evs, err := f.store.ListAuditEventsFiltered(context.Background(), domain.AuditFilter{WorkflowID: f.inst.ID, EventType: string(typ)})
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

func TestApproveItem_ActorGuardKeepsAgentsOut(t *testing.T) {
	ctx := context.Background()
	f := newGateCardFixture(t)
	w := f.item(t, "wi_1", "")

	// A project agent may not approve, also not by naming a human as
	// agent: guards see the authenticated caller first.
	for _, req := range []ApproveRequest{
		{WorkItemID: w.ID, AgentID: "show-lead"},
		{WorkItemID: w.ID, AgentID: "kaz", CallerID: "show-lead"},
		{WorkItemID: w.ID, AgentID: "show-dev", TransitionID: "tr_schedule"},
	} {
		if _, err := f.svc.ApproveItem(ctx, req); !errors.Is(err, domain.ErrGuardDenied) {
			t.Fatalf("approve %+v: err = %v, want ErrGuardDenied", req, err)
		}
	}
	if a := f.approvals(t, w.ID); len(a) != 0 {
		t.Fatalf("denied approvals were recorded: %+v", a)
	}
	if step := f.stepOf(t, w.ID); step != "stp_review" {
		t.Fatalf("item moved to %s", step)
	}

	// The rejection branch is guarded too.
	if _, err := f.svc.RejectItem(ctx, RejectRequest{WorkItemID: w.ID, AgentID: "show-lead", CallerID: "show-lead", Comment: "nope"}); !errors.Is(err, domain.ErrGuardDenied) {
		t.Fatalf("agent reject: %v", err)
	}
	if a := f.approvals(t, w.ID); len(a) != 0 {
		t.Fatalf("denied rejection was recorded: %+v", a)
	}

	// The human approves and the item takes the first passing transition.
	if _, err := f.svc.ApproveItem(ctx, ApproveRequest{WorkItemID: w.ID, AgentID: "kaz", CallerID: "kaz"}); err != nil {
		t.Fatal(err)
	}
	if step := f.stepOf(t, w.ID); step != "stp_published" {
		t.Fatalf("approved item at %s, want published", step)
	}
}

func TestApproveItem_ExplicitTransition(t *testing.T) {
	ctx := context.Background()
	f := newGateCardFixture(t)
	w := f.item(t, "wi_1", "")
	for _, tr := range []string{"tr_rework", "tr_submit", "nope"} {
		if _, err := f.svc.ApproveItem(ctx, ApproveRequest{WorkItemID: w.ID, AgentID: "kaz", TransitionID: tr}); !errors.Is(err, domain.ErrInvalidTransition) {
			t.Fatalf("approve via %s: %v, want ErrInvalidTransition", tr, err)
		}
	}
	// By key, too.
	if _, err := f.svc.ApproveItem(ctx, ApproveRequest{WorkItemID: w.ID, AgentID: "kaz", TransitionID: "schedule"}); err != nil {
		t.Fatal(err)
	}
	if step := f.stepOf(t, w.ID); step != "stp_scheduled" {
		t.Fatalf("item at %s, want scheduled", step)
	}

	w2 := f.item(t, "wi_2", "")
	if _, err := f.svc.RejectItem(ctx, RejectRequest{WorkItemID: w2.ID, AgentID: "kaz", Comment: "redo"}); err != nil {
		t.Fatal(err)
	}
	if step := f.stepOf(t, w2.ID); step != "stp_draft" {
		t.Fatalf("rejected item at %s, want draft", step)
	}
}

func TestCreateGateCard(t *testing.T) {
	ctx := context.Background()
	f := newGateCardFixture(t)
	w := f.item(t, "wi_1", "")

	card, err := f.svc.CreateGateCard(ctx, CreateGateCardRequest{WorkItemID: w.ID, For: []string{"@Kaz"}, Actor: "show-lead"})
	if err != nil {
		t.Fatal(err)
	}
	if card.Channel != "show" || card.QuestionMessageID != 1001 || card.QuestionSeq != 11 || card.AllowOther ||
		card.OtherAction != domain.GateCardReject || len(card.Options) != 2 || card.Options[0].Action != domain.GateCardApprove ||
		card.Options[1].Action != domain.GateCardReject ||
		!slices.Equal(card.AllowedResponders, []string{"kaz"}) || card.Status != domain.GateCardOpen || card.StepID != "stp_review" {
		t.Fatalf("default card = %+v", card)
	}
	q := f.chat.questions[0]
	if q.Channel != "show" || q.AllowOther || !slices.Equal(q.For, []string{"kaz"}) || len(q.Options) != 2 || q.Options[0].Label != "Approve" || q.Options[1].Label != "Send back" ||
		!strings.Contains(q.Question, "wi_1") || !strings.Contains(q.Question, "Kaz review") {
		t.Fatalf("question = %+v", q)
	}

	// Options, attachments (copied to Flow's own), and supersession.
	card2, err := f.svc.CreateGateCard(ctx, CreateGateCardRequest{
		WorkItemID: w.ID, Channel: "#review", Question: "Ship it?",
		Options: []domain.GateCardOption{
			{Label: "Publish", Action: domain.GateCardApprove, TransitionID: "publish", AttachmentID: "att_cut1"},
			{Label: "Schedule", Action: domain.GateCardApprove, TransitionID: "tr_schedule"},
			{ID: "X", Label: "Rework", Action: domain.GateCardReject},
		},
		AttachmentIDs: []string{"att_poster_stream"}, Person: testPerson,
	})
	if err != nil {
		t.Fatal(err)
	}
	if card2.Channel != "review" || card2.AllowOther || card2.OtherAction != "" ||
		card2.Options[0].ID != "A" || card2.Options[0].TransitionID != "tr_publish" || card2.Options[0].AttachmentID != "att_flow_2" ||
		card2.Options[1].ID != "B" || card2.Options[2].ID != "X" {
		t.Fatalf("card = %+v", card2)
	}
	q = f.chat.questions[1]
	if !slices.Equal(q.AttachmentIDs, []string{"att_flow_1"}) || q.Options[0].AttachmentID != "att_flow_2" {
		t.Fatalf("question attachments = %+v", q)
	}
	if !slices.Equal(f.chat.uploads, []string{"review:att_poster_stream.png:data-att_poster_stream", "review:att_cut1.png:data-att_cut1"}) {
		t.Fatalf("uploads = %v", f.chat.uploads)
	}
	cards, err := f.svc.ListGateCards(ctx, w.ID)
	if err != nil || len(cards) != 2 || cards[0].ID != card2.ID || cards[1].Status != domain.GateCardSuperseded {
		t.Fatalf("cards = %+v, %v", cards, err)
	}
	if evs := f.audits(t, domain.AuditEventGateCardPosted); len(evs) != 2 || evs[0].AgentID != "show-lead" {
		t.Fatalf("posted audits = %+v", evs)
	}

	for name, req := range map[string]CreateGateCardRequest{
		"reject with transition": {WorkItemID: w.ID, Options: []domain.GateCardOption{{Label: "No", Action: "reject", TransitionID: "tr_rework"}}},
		"rejection branch":       {WorkItemID: w.ID, Options: []domain.GateCardOption{{Label: "No", Action: "approve", TransitionID: "tr_rework"}}},
		"other step":             {WorkItemID: w.ID, Options: []domain.GateCardOption{{Label: "Go", Action: "approve", TransitionID: "tr_submit"}}},
		"bad action":             {WorkItemID: w.ID, Options: []domain.GateCardOption{{Label: "Go", Action: "merge"}}},
		"no label":               {WorkItemID: w.ID, Options: []domain.GateCardOption{{Action: "approve"}}},
		"same id":                {WorkItemID: w.ID, Options: []domain.GateCardOption{{ID: "A", Label: "a", Action: "approve"}, {ID: "A", Label: "b", Action: "reject"}}},
		"bad other":              {WorkItemID: w.ID, OtherAction: "merge"},
		"other approves":         {WorkItemID: w.ID, OtherAction: "approve"},
		"unreadable attachment":  {WorkItemID: w.ID, AttachmentIDs: []string{"att_missing"}, Person: testPerson},
		"empty attachment":       {WorkItemID: w.ID, AttachmentIDs: []string{" "}, Person: testPerson},
	} {
		if _, err := f.svc.CreateGateCard(ctx, req); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: err = %v, want ErrValidation", name, err)
		}
	}
	if len(f.chat.questions) != 2 {
		t.Fatalf("refused cards were posted: %d", len(f.chat.questions))
	}

	// Only items at a gate get cards.
	if _, err := f.svc.RejectItem(ctx, RejectRequest{WorkItemID: w.ID, AgentID: "kaz", Comment: "redo"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.CreateGateCard(ctx, CreateGateCardRequest{WorkItemID: w.ID}); !errors.Is(err, domain.ErrNotAtGateStep) {
		t.Fatalf("card at a task step: %v", err)
	}
	if _, err := f.svc.CreateGateCard(ctx, CreateGateCardRequest{WorkItemID: "wi_nope"}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("card for a missing item: %v", err)
	}
	f.svc.WithChat(&recordingChat{})
	w2 := f.item(t, "wi_2", "")
	if _, err := f.svc.CreateGateCard(ctx, CreateGateCardRequest{WorkItemID: w2.ID}); !errors.Is(err, domain.ErrInvalidState) {
		t.Fatalf("card without question support: %v", err)
	}
}

func TestAnswerGateCard(t *testing.T) {
	ctx := context.Background()
	f := newGateCardFixture(t)
	w := f.item(t, "wi_1", "")
	card, err := f.svc.CreateGateCard(ctx, CreateGateCardRequest{
		WorkItemID: w.ID, For: []string{"kaz", "show-lead"},
		Options: []domain.GateCardOption{
			{Label: "Publish", Action: domain.GateCardApprove},
			{Label: "Schedule", Action: domain.GateCardApprove, TransitionID: "schedule"},
			{Label: "Rework", Action: domain.GateCardReject},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	answer := func(reply int64, responder string, selected []string, other string) string {
		t.Helper()
		out, err := f.svc.AnswerGateCard(ctx, GateCardAnswer{QuestionMessageID: card.QuestionMessageID, ReplyMessageID: reply,
			Responder: responder, ResponderType: "user", SelectedIDs: selected, OtherText: other})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	if out, err := f.svc.AnswerGateCard(ctx, GateCardAnswer{QuestionMessageID: 99, ReplyMessageID: 1, Responder: "kaz", SelectedIDs: []string{"A"}}); err != nil || out != GateCardOutcomeUnknown {
		t.Fatalf("unknown card = %s, %v", out, err)
	}
	// Not one of the card's responders.
	if out := answer(2001, "mallory", []string{"A"}, ""); out != GateCardOutcomeDenied {
		t.Fatalf("stranger = %s", out)
	}
	// Allowed to answer, but the gate's guards keep agents out.
	if out := answer(2002, "show-lead", []string{"B"}, ""); out != GateCardOutcomeDenied {
		t.Fatalf("agent = %s", out)
	}
	if out := answer(2003, "show-lead", []string{"C"}, ""); out != GateCardOutcomeDenied {
		t.Fatalf("agent reject = %s", out)
	}
	// Nothing usable chosen: free text is not allowed on this card.
	if out := answer(2004, "kaz", nil, "hmm"); out != GateCardOutcomeIgnored {
		t.Fatalf("free text = %s", out)
	}
	if out := answer(2005, "kaz", []string{"Z"}, ""); out != GateCardOutcomeIgnored {
		t.Fatalf("unknown option = %s", out)
	}
	if a := f.approvals(t, w.ID); len(a) != 0 || f.stepOf(t, w.ID) != "stp_review" {
		t.Fatalf("refused answers acted: %+v", a)
	}
	denied := f.audits(t, domain.AuditEventGateCardDenied)
	if len(denied) != 3 || denied[0].AgentID != "mallory" || denied[1].AgentID != "show-lead" {
		t.Fatalf("denied audits = %+v", denied)
	}

	if out := answer(2006, "@Kaz", []string{"B"}, ""); out != GateCardOutcomeApproved {
		t.Fatalf("kaz = %s", out)
	}
	if step := f.stepOf(t, w.ID); step != "stp_scheduled" {
		t.Fatalf("item at %s, want scheduled", step)
	}
	a := f.approvals(t, w.ID)
	if len(a) != 1 || a[0].AgentID != "kaz" || a[0].Decision != domain.ApprovalDecisionApproved {
		t.Fatalf("approvals = %+v", a)
	}
	got, _ := f.store.GetGateCardByMessageID(ctx, card.QuestionMessageID)
	if got.Status != domain.GateCardResolved || got.ResolvedBy != "kaz" || got.ResolvedReplyMessageID != 2006 || got.ResolvedAt == nil {
		t.Fatalf("card = %+v", got)
	}
	resolved := f.audits(t, domain.AuditEventGateCardResolved)
	if len(resolved) != 1 || resolved[0].AgentID != "kaz" || !strings.Contains(string(resolved[0].Payload), `"transition_id":"tr_schedule"`) {
		t.Fatalf("resolved audits = %+v", resolved)
	}
	// The same answer again changes nothing; another one is too late.
	if out := answer(2006, "kaz", []string{"B"}, ""); out != GateCardOutcomeDuplicate {
		t.Fatalf("duplicate = %s", out)
	}
	if out := answer(2007, "kaz", []string{"C"}, ""); out != GateCardOutcomeStale {
		t.Fatalf("late = %s", out)
	}
	if len(f.approvals(t, w.ID)) != 1 {
		t.Fatal("a repeated answer was recorded")
	}
}

func TestAnswerGateCard_FreeTextRejectsWithNotes(t *testing.T) {
	ctx := context.Background()
	f := newGateCardFixture(t)
	w := f.item(t, "wi_1", "")
	other := true
	card, err := f.svc.CreateGateCard(ctx, CreateGateCardRequest{WorkItemID: w.ID, AllowOther: &other})
	if err != nil {
		t.Fatal(err)
	}
	if len(card.Options) != 1 || card.OtherAction != domain.GateCardReject {
		t.Fatalf("free-text card = %+v", card)
	}
	out, err := f.svc.AnswerGateCard(ctx, GateCardAnswer{QuestionMessageID: card.QuestionMessageID, ReplyMessageID: 7,
		Responder: "kaz", SelectedIDs: []string{}, OtherText: "  The intro drags; cut 10s.  "})
	if err != nil || out != GateCardOutcomeRejected {
		t.Fatalf("answer = %s, %v", out, err)
	}
	if step := f.stepOf(t, w.ID); step != "stp_draft" {
		t.Fatalf("item at %s, want draft", step)
	}
	a := f.approvals(t, w.ID)
	if len(a) != 1 || a[0].Decision != domain.ApprovalDecisionRejected || a[0].Comment != "The intro drags; cut 10s." || a[0].AgentID != "kaz" {
		t.Fatalf("approvals = %+v", a)
	}
}

// A card that names nobody asks the authorizer, with the handle as sent; a card
// that names the responder does not.
// TestAnswerGateCard_NeedsGrant checks that answering takes the grant that
// approving in Flow does, also for someone whom the card names.
func TestAnswerGateCard_NeedsGrant(t *testing.T) {
	ctx := context.Background()
	f := newGateCardFixture(t)
	var asked []string
	f.svc.WithGateCardAuthorizer(func(_ context.Context, handle, instanceID string) error {
		asked = append(asked, handle+"@"+instanceID)
		if handle != "kaz" {
			return domain.ErrPermissionDenied
		}
		return nil
	})
	w := f.item(t, "wi_1", "")
	open, err := f.svc.CreateGateCard(ctx, CreateGateCardRequest{WorkItemID: w.ID})
	if err != nil {
		t.Fatal(err)
	}
	answer := func(card *domain.GateCard, reply int64, who string, selected []string, other string) string {
		t.Helper()
		out, err := f.svc.AnswerGateCard(ctx, GateCardAnswer{QuestionMessageID: card.QuestionMessageID, ReplyMessageID: reply, Responder: who, SelectedIDs: selected, OtherText: other})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if out := answer(open, 1, "@t-kaz", []string{"A"}, ""); out != GateCardOutcomeDenied {
		t.Fatalf("tester approve = %s", out)
	}
	if out := answer(open, 2, "KAZ", nil, "no"); out != GateCardOutcomeDenied {
		t.Fatalf("other case reject = %s", out)
	}
	denied := f.audits(t, domain.AuditEventGateCardDenied)
	if len(denied) != 2 || denied[0].AgentID != "t-kaz" || !strings.Contains(string(denied[0].Payload), `"reason":"no_grant"`) {
		t.Fatalf("denied = %+v", denied)
	}
	if f.stepOf(t, w.ID) != "stp_review" || len(f.approvals(t, w.ID)) != 0 {
		t.Fatal("a refused answer acted")
	}
	if out := answer(open, 3, "@kaz", []string{"A"}, ""); out != GateCardOutcomeApproved {
		t.Fatalf("kaz = %s", out)
	}
	if want := []string{"t-kaz@" + open.InstanceID, "KAZ@" + open.InstanceID, "kaz@" + open.InstanceID}; !slices.Equal(asked, want) {
		t.Fatalf("asked %v, want %v", asked, want)
	}

	w2 := f.item(t, "wi_2", "")
	named, err := f.svc.CreateGateCard(ctx, CreateGateCardRequest{WorkItemID: w2.ID, For: []string{"guest"}})
	if err != nil {
		t.Fatal(err)
	}
	if out := answer(named, 4, "guest", []string{"A"}, ""); out != GateCardOutcomeDenied || len(asked) != 4 {
		t.Fatalf("named = %s, asked %v", out, asked)
	}
	if f.stepOf(t, w2.ID) != "stp_review" || len(f.approvals(t, w2.ID)) != 0 {
		t.Fatal("naming someone on a card gave them the right to approve")
	}
}

func TestAnswerGateCard_StaleStep(t *testing.T) {
	ctx := context.Background()
	f := newGateCardFixture(t)
	w := f.item(t, "wi_1", "")
	card, err := f.svc.CreateGateCard(ctx, CreateGateCardRequest{WorkItemID: w.ID})
	if err != nil {
		t.Fatal(err)
	}
	// Decided elsewhere (the CLI) before the card was answered.
	if _, err := f.svc.ApproveItem(ctx, ApproveRequest{WorkItemID: w.ID, AgentID: "kaz", CallerID: "kaz"}); err != nil {
		t.Fatal(err)
	}
	out, err := f.svc.AnswerGateCard(ctx, GateCardAnswer{QuestionMessageID: card.QuestionMessageID, ReplyMessageID: 8, Responder: "kaz", SelectedIDs: []string{"A"}})
	if err != nil || out != GateCardOutcomeStale {
		t.Fatalf("answer = %s, %v", out, err)
	}
	if len(f.approvals(t, w.ID)) != 1 {
		t.Fatal("stale answer was recorded")
	}
}

func TestCreateGateCard_ClosesReplacedInChat(t *testing.T) {
	ctx := context.Background()
	f := newGateCardFixture(t)
	chat := &resolvingChat{gateChat: f.chat}
	f.svc.WithChat(chat)
	w := f.item(t, "wi_1", "")
	other := f.item(t, "wi_2", "")
	post := func(id, actor string) *domain.GateCard {
		t.Helper()
		card, err := f.svc.CreateGateCard(ctx, CreateGateCardRequest{WorkItemID: id, Actor: actor})
		if err != nil {
			t.Fatal(err)
		}
		return card
	}
	post(other.ID, "show-lead")
	first := post(w.ID, "show-lead")
	if res := chat.resolutions(); len(res) != 0 {
		t.Fatalf("closed without a replacement: %+v", res)
	}

	second := post(w.ID, "@Show-Lead")
	want := domain.ChatQuestionResolution{
		Channel: "show", Seq: first.QuestionSeq, MessageID: first.QuestionMessageID,
		Summary: fmt.Sprintf("Superseded by #show#%d", second.QuestionSeq), ResolvedBy: "show-lead", Silent: true, Withdrawn: true, Source: GateCardSourceFlow,
	}
	if res := chat.resolutions(); len(res) != 1 || !reflect.DeepEqual(res[0], want) {
		t.Fatalf("resolutions = %+v, want %+v", res, want)
	}

	// Chat fails: the new card is posted all the same, and the audit says so.
	// Only the card that was open is closed, not the one replaced before.
	chat.resolveE = errors.New("sharkfin down")
	third := post(w.ID, "")
	res := chat.resolutions()
	if len(res) != 2 || res[1].MessageID != second.QuestionMessageID || res[1].ResolvedBy != GateCardSourceFlow || !res[1].Withdrawn {
		t.Fatalf("resolutions = %+v", res)
	}
	cards, err := f.svc.ListGateCards(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	status := map[string]string{}
	for _, c := range cards {
		status[c.ID] = c.Status
	}
	if len(cards) != 3 || status[first.ID] != domain.GateCardSuperseded || status[second.ID] != domain.GateCardSuperseded || status[third.ID] != domain.GateCardOpen {
		t.Fatalf("statuses = %v", status)
	}
	failed := 0
	for _, ev := range f.audits(t, domain.AuditEventGateCardPosted) {
		if strings.Contains(string(ev.Payload), `"chat_error":"sharkfin down"`) {
			failed++
			if !strings.Contains(string(ev.Payload), third.ID) {
				t.Errorf("chat_error on the wrong event: %s", ev.Payload)
			}
		}
	}
	if failed != 1 {
		t.Errorf("%d events with chat_error, want 1", failed)
	}
}

// sharkfinResolvingChat closes question cards with the Sharkfin adapter.
type sharkfinResolvingChat struct {
	*gateChat
	sharkfin *sharkfin.Adapter
}

func (c *sharkfinResolvingChat) ResolveQuestion(ctx context.Context, r domain.ChatQuestionResolution) error {
	return c.sharkfin.ResolveQuestion(ctx, r)
}

// Sharkfin answers 409 for a card that is already resolved.
func TestCreateGateCard_ReplacedAlreadyResolvedInSharkfin(t *testing.T) {
	ctx := context.Background()
	f := newGateCardFixture(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		http.Error(w, "already resolved", http.StatusConflict)
	}))
	defer srv.Close()
	f.svc.WithChat(&sharkfinResolvingChat{gateChat: f.chat, sharkfin: sharkfin.New(srv.URL, "token")})
	w := f.item(t, "wi_1", "")
	for range 2 {
		if _, err := f.svc.CreateGateCard(ctx, CreateGateCardRequest{WorkItemID: w.ID}); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("%d calls to Sharkfin, want 1", calls.Load())
	}
	for _, ev := range f.audits(t, domain.AuditEventGateCardPosted) {
		if strings.Contains(string(ev.Payload), "chat_error") {
			t.Fatalf("409 reported as an error: %s", ev.Payload)
		}
	}
}

// movingChat moves the item while its card is being posted.
type movingChat struct {
	*resolvingChat
	move func()
}

func (c *movingChat) AskQuestion(ctx context.Context, q domain.ChatQuestion) (int64, int64, error) {
	c.move()
	return c.resolvingChat.AskQuestion(ctx, q)
}

func TestCreateGateCard_ItemLeftWhilePosting(t *testing.T) {
	ctx := context.Background()
	f := newGateCardFixture(t)
	w := f.item(t, "wi_1", "")
	chat := &movingChat{resolvingChat: &resolvingChat{gateChat: f.chat}, move: func() {
		if _, err := f.svc.ApproveItem(ctx, ApproveRequest{WorkItemID: w.ID, AgentID: "kaz", CallerID: "kaz"}); err != nil {
			t.Error(err)
		}
	}}
	f.svc.WithChat(chat)
	card, err := f.svc.CreateGateCard(ctx, CreateGateCardRequest{WorkItemID: w.ID, Actor: "show-lead"})
	if err != nil {
		t.Fatal(err)
	}
	if card.Status != domain.GateCardResolved {
		t.Fatalf("card = %+v", card)
	}
	if res := chat.resolutions(); len(res) != 1 || res[0].MessageID != card.QuestionMessageID || !res[0].Silent || res[0].Withdrawn || res[0].Source != GateCardSourceFlow {
		t.Fatalf("resolutions = %+v", res)
	}
}

func TestRules_GateCardAction(t *testing.T) {
	ctx := context.Background()
	allow := false
	f := newGateCardFixture(t, domain.InstanceRule{
		Key: "ask-kaz", On: domain.TriggerItemEnteredStep, When: `step == "review"`,
		Do: []domain.RuleAction{{GateCard: &domain.RuleGateCard{
			Question:      "Publish {{item.title}}?",
			For:           []string{"{{item.fields.reviewer}}"},
			AttachmentIDs: []string{"{{item.fields.unset}}"},
			AllowOther:    &allow,
			Options: []domain.RuleGateCardOption{
				{Label: "Publish now", Action: "approve", Transition: "publish"},
				{Label: "Send back", Action: "reject"},
			},
		}}},
	})
	w := f.item(t, "wi_1", `{"reviewer":"kaz"}`)
	cards, err := f.svc.ListGateCards(ctx, w.ID)
	if err != nil || len(cards) != 1 {
		t.Fatalf("cards = %+v, %v", cards, err)
	}
	c := cards[0]
	if c.Question != "Publish Episode wi_1?" || !slices.Equal(c.AllowedResponders, []string{"kaz"}) || c.AllowOther ||
		len(c.Options) != 2 || c.Options[0].TransitionID != "tr_publish" || c.Channel != "show" {
		t.Fatalf("card = %+v", c)
	}
	evs := f.audits(t, domain.AuditEventGateCardPosted)
	if len(evs) != 1 || evs[0].AgentID != "system:instance:show" {
		t.Fatalf("posted audits = %+v", evs)
	}
	run, err := f.store.ListRuleRuns(ctx, f.inst.ID, 10)
	if err != nil || len(run) != 1 || run[0].Status != domain.RuleRunSucceeded {
		t.Fatalf("runs = %+v, %v", run, err)
	}

	// A refused card fails the run.
	f.chat.askErr = fmt.Errorf("%w: channel is archived", domain.ErrValidation)
	f.item(t, "wi_2", `{"reviewer":"kaz"}`)
	runs, _ := f.store.ListRuleRuns(ctx, f.inst.ID, 10)
	failed := 0
	for _, r := range runs {
		if r.Status == domain.RuleRunFailed {
			failed++
		}
	}
	if failed != 1 {
		t.Fatalf("runs = %+v", runs)
	}
}

func TestValidateRules_GateCard(t *testing.T) {
	for name, g := range map[string]*domain.RuleGateCard{
		"bad other":         {OtherAction: "merge"},
		"other approves":    {OtherAction: "approve"},
		"no label":          {Options: []domain.RuleGateCardOption{{Action: "approve"}}},
		"bad action":        {Options: []domain.RuleGateCardOption{{Label: "x", Action: "merge"}}},
		"reject transition": {Options: []domain.RuleGateCardOption{{Label: "x", Action: "reject", Transition: "rework"}}},
		"bad template":      {Question: "{{unclosed"},
	} {
		err := evaluators.New().ValidateRules([]domain.InstanceRule{{Key: "r", On: domain.TriggerItemEnteredStep, Do: []domain.RuleAction{{GateCard: g}}}})
		if !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if err := evaluators.New().ValidateRules([]domain.InstanceRule{{Key: "r", On: domain.TriggerItemEnteredStep, Do: []domain.RuleAction{{GateCard: &domain.RuleGateCard{}}}}}); err != nil {
		t.Errorf("default card: %v", err)
	}
}

func TestGateCardReplyTo(t *testing.T) {
	const leadSub = "6f1c0f0e-3f5e-4b56-9c1f-0d9d3a1f7b11"
	dir := staticPrincipals{
		{Kind: "agent", Principal: "agt_designer", Username: "workfort-designer", Enabled: true},
		{Kind: "agent", Principal: "agt_lead", Username: "show-lead", Enabled: true},
		{Kind: "agent", Principal: "agt_nameless", Enabled: true},
		{Kind: "user", Principal: leadSub, Username: "Kaz", Enabled: true},
	}
	for _, tc := range []struct {
		name, actor, lead string
		replyTo, want     []string
		noDirectory       bool
	}{
		{name: "username", actor: "workfort-designer", lead: "agt_lead", want: []string{"workfort-designer"}},
		{name: "username without a directory", actor: "workfort-designer", noDirectory: true, want: []string{"workfort-designer"}},
		{name: "username the directory doesn't know", actor: "@New-Agent", lead: "agt_lead", want: []string{"new-agent"}},
		{name: "agent ID", actor: "agt_designer", lead: "agt_lead", want: []string{"workfort-designer"}},
		{name: "subject", actor: leadSub, lead: "agt_lead", want: []string{"kaz"}},
		{name: "explicit", actor: "workfort-designer", replyTo: []string{" @Kaz ", "", "@", "kaz", "flow"}, want: []string{"kaz", "flow"}},
		{name: "only empty names", actor: "workfort-designer", replyTo: []string{"", " @ "}, want: []string{"workfort-designer"}},
		{name: "rule", actor: ruleActorPrefix + "show", lead: "agt_lead", want: []string{"show-lead"}},
		{name: "Flow itself", actor: autoStartActor, lead: "show-lead", want: []string{"show-lead"}},
		{name: "nobody", lead: "agt_lead", want: []string{"show-lead"}},
		{name: "anonymous", actor: "anonymous"},
		{name: "unknown UUID", actor: "0b9d4c1e-8a52-4a0e-8f0e-2f4f5f8f9a10", lead: "agt_lead", want: []string{"show-lead"}},
		{name: "unknown number", actor: "348211509"},
		{name: "agent without a username", actor: "agt_nameless", lead: "agt_gone"},
		{name: "IDs without a directory", actor: leadSub, lead: "agt_lead", noDirectory: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f := newGateCardFixture(t)
			if !tc.noDirectory {
				f.svc.WithPrincipals(dir)
			}
			f.inst.Lead = tc.lead
			if err := f.store.UpdateInstance(ctx, f.inst); err != nil {
				t.Fatal(err)
			}
			w := f.item(t, "wi_1", "")
			if _, err := f.svc.CreateGateCard(ctx, CreateGateCardRequest{WorkItemID: w.ID, Actor: tc.actor, ReplyTo: tc.replyTo}); err != nil {
				t.Fatal(err)
			}
			if got := f.chat.questions[0].ReplyTo; !slices.Equal(got, tc.want) {
				t.Fatalf("reply to %q, want %q", got, tc.want)
			}
		})
	}

	// The chat service would refuse the card; Flow does before it copies files.
	many := make([]string, maxGateCardReplyTo+1)
	for i := range many {
		many[i] = fmt.Sprintf("user-%d", i)
	}
	for _, bad := range [][]string{{"not a handle"}, many} {
		f := newGateCardFixture(t)
		w := f.item(t, "wi_1", "")
		_, err := f.svc.CreateGateCard(context.Background(), CreateGateCardRequest{
			WorkItemID: w.ID, Actor: "show-lead", ReplyTo: bad, AttachmentIDs: []string{"att_1"}, Person: testPerson,
		})
		if !errors.Is(err, domain.ErrValidation) || len(f.chat.questions) != 0 || len(f.chat.uploads) != 0 {
			t.Fatalf("reply to %q: err = %v, questions = %v, uploads = %v", bad, err, f.chat.questions, f.chat.uploads)
		}
	}
}
