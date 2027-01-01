// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
)

// pinnedPeople is the directory of the tests here. Two principals are called
// "twin".
var pinnedPeople = staticPrincipals{
	{Kind: "user", Principal: "sub-kaz", Username: "kaz", Enabled: true},
	{Kind: "user", Principal: "sub-ann", Username: "ann", Enabled: true},
	{Kind: "user", Principal: "sub-twin", Username: "twin", Enabled: true},
	{Kind: "agent", Principal: "ag-twin", Username: "twin", Enabled: true},
	{Kind: "agent", Principal: "ag-arch-a", Username: "arch-a", Enabled: true},
	{Kind: "agent", Principal: "ag-arch-b", Username: "arch-b", Enabled: true},
	{Kind: "agent", Principal: "ag-lead", Username: "flow-lead", Enabled: true},
}

// caller is an authenticated caller as the daemon describes them.
type caller struct {
	name, auth string
	who        Approver
}

func personCaller(name string) caller {
	return caller{name, AuthMethodOIDC, Approver{Kind: ApproverUser, Principal: "sub-" + name, Verified: true}}
}

func agentCaller(name string) caller {
	return caller{name, "mtls", Approver{Kind: ApproverAgent, Principal: "ag-" + strings.TrimPrefix(name, "flow-"), Verified: true}}
}

// pinnedFixture has an instance of a "design" workflow with one gate and one of a
// "build" workflow with a visual check before it publishes.
type pinnedFixture struct {
	t     *testing.T
	store domain.Store
	svc   *Service
	chat  *gateChat
	pub   *countingPublisher
	forge *commitForge
	// granted are the chat handles with the right to approve; nil is everyone.
	granted map[string]bool
	reply   int64
}

func newPinnedFixture(t *testing.T, store domain.Store, gate domain.ApprovalConfig) *pinnedFixture {
	t.Helper()
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	gate.Mode, gate.RejectionStepID = domain.ApprovalModeAny, "d_draft"
	const design, build = "tpl_design", "tpl_build"
	must(store.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: design, Key: "design", Name: "Design", Version: 1,
		Steps: []domain.Step{
			{ID: "d_draft", TemplateID: design, Key: "draft", Name: "Draft", Type: domain.StepTypeTask, Position: 0},
			{ID: "d_gate", TemplateID: design, Key: "review", Name: "Review", Type: domain.StepTypeGate, Position: 1, Approval: &gate},
			{ID: "d_done", TemplateID: design, Key: "done", Name: "Done", Type: domain.StepTypeTask, Position: 2},
			{ID: "d_declined", TemplateID: design, Key: "declined", Name: "Declined", Type: domain.StepTypeTask, Position: 3},
		},
		Transitions: []domain.Transition{
			{ID: "d_submit", TemplateID: design, Key: "submit", Name: "Submit", FromStepID: "d_draft", ToStepID: "d_gate"},
			{ID: "d_approve", TemplateID: design, Key: "approve", Name: "Approve", FromStepID: "d_gate", ToStepID: "d_done"},
			{ID: "d_reject", TemplateID: design, Key: "reject", Name: "Reject", FromStepID: "d_gate", ToStepID: "d_draft"},
			{ID: "d_close", TemplateID: design, Key: "close", Name: "Close", FromStepID: "d_draft", ToStepID: "d_done"},
			{ID: "d_decline", TemplateID: design, Key: "decline", Name: "Decline", FromStepID: "d_draft", ToStepID: "d_declined"},
		},
		IntegrationHooks: []domain.IntegrationHook{{ID: "d_hook", TemplateID: design, TransitionID: "d_close", Event: "on_transition",
			AdapterType: "flow", Action: actionCloseWithoutPublishing, Config: json.RawMessage(`{}`)}},
	}))
	hook := func(id, transition, adapter, action string) domain.IntegrationHook {
		return domain.IntegrationHook{ID: id, TemplateID: build, TransitionID: transition, Event: "on_transition", AdapterType: adapter, Action: action, Config: json.RawMessage(`{}`)}
	}
	must(store.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: build, Key: "build", Name: "Build", Version: 1,
		Steps: []domain.Step{
			{ID: "b_triage", TemplateID: build, Key: "triage", Name: "Triage", Type: domain.StepTypeTask, Position: 0},
			{ID: "b_work", TemplateID: build, Key: "in_progress", Name: "Work", Type: domain.StepTypeTask, Position: 1},
			{ID: "b_visual", TemplateID: build, Key: "visual_check", Name: "Visual check", Type: domain.StepTypeGate, Position: 2,
				Approval: &domain.ApprovalConfig{Mode: domain.ApprovalModeAny, RequiredApprovers: 1, HumanOnly: true, RejectionStepID: "b_work"}},
			{ID: "b_pr", TemplateID: build, Key: "pr", Name: "PR", Type: domain.StepTypeTask, Position: 3},
			{ID: "b_done", TemplateID: build, Key: "done", Name: "Done", Type: domain.StepTypeTask, Position: 4},
			{ID: "b_cancelled", TemplateID: build, Key: "cancelled", Name: "Cancelled", Type: domain.StepTypeTask, Position: 5},
		},
		Transitions: []domain.Transition{
			{ID: "b_start", TemplateID: build, Key: "start", Name: "Start", FromStepID: "b_triage", ToStepID: "b_work"},
			{ID: "b_back", TemplateID: build, Key: "back", Name: "Back", FromStepID: "b_work", ToStepID: "b_triage"},
			{ID: "b_cancel", TemplateID: build, Key: "cancel", Name: "Cancel", FromStepID: "b_work", ToStepID: "b_cancelled"},
			{ID: "b_submit", TemplateID: build, Key: "submit", Name: "Submit", FromStepID: "b_work", ToStepID: "b_visual"},
			{ID: "b_publish", TemplateID: build, Key: "publish", Name: "Publish", FromStepID: "b_visual", ToStepID: "b_pr"},
			{ID: "b_reject", TemplateID: build, Key: "reject", Name: "Reject", FromStepID: "b_visual", ToStepID: "b_work"},
			{ID: "b_merge", TemplateID: build, Key: "merge_close", Name: "Merge", FromStepID: "b_pr", ToStepID: "b_done"},
		},
		IntegrationHooks: []domain.IntegrationHook{
			hook("b_h1", "b_publish", "combine", "publish_branch"), hook("b_h2", "b_publish", "github", "open_pr"), hook("b_h3", "b_merge", "github", "merge_pr")},
	}))
	must(store.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_design", Key: "design", TemplateID: design, TemplateVersion: 1, TeamID: "t", Name: "design",
		IntegrationConfigs: []domain.IntegrationConfig{{ID: "ic_d", InstanceID: "ins_design", AdapterType: RuntimeAdapterType, Config: json.RawMessage(`{"notify_channel":"design","worker_identity":"flow-worker"}`)}}}))
	must(store.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_build", Key: "build", TemplateID: build, TemplateVersion: 1, TeamID: "t", Name: "build",
		IntegrationConfigs: []domain.IntegrationConfig{{ID: "ic_b", InstanceID: "ins_build", AdapterType: "github", Config: json.RawMessage(`{"repo":"org/app"}`)}}}))

	f := &pinnedFixture{t: t, store: store, chat: &gateChat{}, pub: &countingPublisher{}, forge: &commitForge{fakePRForge: &fakePRForge{}}}
	reg := domain.NewForgeRegistry()
	reg.Register(f.forge)
	reg.Register(f.pub)
	f.svc = New(store, fakeRoles{}, evaluators.New()).WithForges(reg).WithChat(f.chat).WithPrincipals(pinnedPeople).
		WithGateCardAuthorizer(func(_ context.Context, handle, _ string) error {
			if f.granted != nil && !f.granted[handle] {
				return domain.ErrPermissionDenied
			}
			return nil
		})
	withTestMedia(t, f.svc, 1<<10)
	return f
}

func (f *pinnedFixture) must(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *pinnedFixture) add(id, instance, step string) {
	f.t.Helper()
	f.must(f.store.CreateWorkItem(f.t.Context(), &domain.WorkItem{ID: id, InstanceID: instance, Title: id, Description: "first", CurrentStepID: step,
		Fields: json.RawMessage(`{"requester":"ann","combine_repo":"app","combine_branch":"feat/x"}`)}))
}

// design adds a design item and submits it to its gate.
func (f *pinnedFixture) design(id string) {
	f.t.Helper()
	f.add(id, "ins_design", "d_draft")
	f.must(f.move(id, "d_submit"))
}

func (f *pinnedFixture) move(id, transition string) error {
	_, err := f.svc.TransitionItem(f.t.Context(), TransitionRequest{WorkItemID: id, TransitionID: transition, CallerIDs: []string{"flow-lead"}, Reason: "test"})
	return err
}

func (f *pinnedFixture) step(id string) string {
	f.t.Helper()
	w, err := f.store.GetWorkItem(f.t.Context(), id)
	f.must(err)
	return w.CurrentStepID
}

func (f *pinnedFixture) at(id, step string) {
	f.t.Helper()
	if got := f.step(id); got != step {
		f.t.Fatalf("%s is at %s, want %s", id, got, step)
	}
}

func (f *pinnedFixture) digest(id, gate string) string {
	f.t.Helper()
	g, err := f.store.LatestGateSubject(f.t.Context(), id, gate)
	if errors.Is(err, domain.ErrNotFound) {
		return ""
	}
	f.must(err)
	return g.Digest
}

func (f *pinnedFixture) approve(id string, c caller, digest string) error {
	_, err := f.svc.ApproveItem(f.t.Context(), ApproveRequest{WorkItemID: id, AgentID: c.name, CallerID: c.name, AuthMethod: c.auth, Approver: c.who, SubjectDigest: digest})
	return err
}

func (f *pinnedFixture) reject(id string, c caller) error {
	_, err := f.svc.RejectItem(f.t.Context(), RejectRequest{WorkItemID: id, AgentID: c.name, CallerID: c.name, AuthMethod: c.auth, Approver: c.who, Comment: "no"})
	return err
}

func (f *pinnedFixture) denied(what string, err error) {
	f.t.Helper()
	if !errors.Is(err, domain.ErrPermissionDenied) {
		f.t.Fatalf("%s: err = %v, want ErrPermissionDenied", what, err)
	}
}

func (f *pinnedFixture) card(id string, req CreateGateCardRequest) *domain.GateCard {
	f.t.Helper()
	req.WorkItemID = id
	c, err := f.svc.CreateGateCard(f.t.Context(), req)
	f.must(err)
	return c
}

func (f *pinnedFixture) answer(c *domain.GateCard, who, kind, want string, selected []string, notes string) {
	f.t.Helper()
	f.reply++
	got, err := f.svc.AnswerGateCard(f.t.Context(), GateCardAnswer{QuestionMessageID: c.QuestionMessageID, ReplyMessageID: f.reply,
		Responder: who, ResponderType: kind, SelectedIDs: selected, OtherText: notes})
	f.must(err)
	if got != want {
		f.t.Fatalf("answer of %s (%s) %v %q = %s, want %s", who, kind, selected, notes, got, want)
	}
}

func (f *pinnedFixture) decisions(id, step string) int {
	f.t.Helper()
	list, err := f.store.ListApprovals(f.t.Context(), id, step)
	f.must(err)
	return len(list)
}

func (f *pinnedFixture) audited(typ domain.AuditEventType) int {
	f.t.Helper()
	list, err := f.store.ListAuditEventsFiltered(f.t.Context(), domain.AuditFilter{EventType: string(typ)})
	f.must(err)
	return len(list)
}

func (f *pinnedFixture) open(id string, want ...string) {
	f.t.Helper()
	got, err := f.svc.OpenBlockers(f.t.Context(), id)
	f.must(err)
	if !slices.Equal(got, want) {
		f.t.Fatalf("open blockers of %s = %v, want %v", id, got, want)
	}
}

func (f *pinnedFixture) link(from, typ, to string) {
	f.t.Helper()
	f.must(f.svc.LinkItems(f.t.Context(), from, to, typ))
}

var approveOnly = []string{"A"}

// TestPinnedHumanAndDistinctQuorum checks who can approve at a gate that names
// its approvers, in Flow and by a card.
func TestPinnedHumanAndDistinctQuorum(t *testing.T) {
	t.Run("human", func(t *testing.T) {
		onBothStores(t, func(t *testing.T, store domain.Store) {
			f := newPinnedFixture(t, store, domain.ApprovalConfig{RequiredApprovers: 1, HumanOnly: true, NoSelfApproval: true, AllowedApprovers: []string{"Kaz", "ann"}})
			f.design("wi_1")
			f.denied("a lead with every capability", f.approve("wi_1", agentCaller("flow-lead"), ""))
			f.denied("nobody", f.approve("wi_1", caller{}, ""))
			f.denied("a key in the person's name", f.approve("wi_1", caller{"kaz", "key", Approver{Kind: ApproverService, Principal: "kaz"}}, ""))
			f.denied("an agent signed in as a person", f.approve("wi_1", caller{"kaz", AuthMethodOIDC, Approver{Kind: ApproverUser, Principal: "ag-lead", Verified: true}}, ""))
			f.denied("a person not named", f.approve("wi_1", personCaller("twin"), ""))
			f.denied("the requester", f.approve("wi_1", personCaller("ann"), ""))
			f.denied("the requester under another name", f.approve("wi_1", caller{"someone", AuthMethodOIDC, personCaller("ann").who}, ""))
			f.denied("a rejection by a lead", f.reject("wi_1", agentCaller("flow-lead")))

			f.granted = map[string]bool{"kaz": true, "flow-lead": true, "twin": true, "stranger": true, "ann": true}
			c := f.card("wi_1", CreateGateCardRequest{For: []string{"kaz", "flow-lead", "twin", "stranger", "ann"}})
			for _, who := range [][2]string{{"flow-lead", "agent"}, {"flow-lead", "user"}, {"kaz", "agent"}, {"kaz", ""}, {"twin", "user"}, {"stranger", "user"}, {"ann", "user"}} {
				f.answer(c, who[0], who[1], GateCardOutcomeDenied, approveOnly, "")
			}
			// A card asks someone; it doesn't give them the right.
			f.granted = map[string]bool{}
			f.answer(c, "kaz", "user", GateCardOutcomeDenied, approveOnly, "")
			f.granted = nil
			f.svc.WithPrincipals(nil)
			f.answer(c, "kaz", "user", GateCardOutcomeDenied, approveOnly, "")
			f.svc.WithPrincipals(pinnedPeople)
			if n := f.decisions("wi_1", "d_gate"); n != 0 {
				t.Fatalf("%d refused decisions were recorded", n)
			}
			f.at("wi_1", "d_gate")
			f.answer(c, "kaz", "user", GateCardOutcomeApproved, approveOnly, "")
			f.at("wi_1", "d_done")
			list, err := store.ListApprovals(t.Context(), "wi_1", "d_gate")
			f.must(err)
			if len(list) != 1 || list[0].ApproverKind != ApproverUser || list[0].ApproverPrincipal != "sub-kaz" {
				t.Fatalf("approval = %+v", list)
			}

			f.design("wi_2")
			f.must(f.approve("wi_2", personCaller("kaz"), ""))
			f.at("wi_2", "d_done")
		})
	})
	t.Run("quorum", func(t *testing.T) {
		onBothStores(t, func(t *testing.T, store domain.Store) {
			f := newPinnedFixture(t, store, domain.ApprovalConfig{RequiredApprovers: 2, AllowedApprovers: []string{"arch-a", "AG-ARCH-B"}})
			a, b := agentCaller("arch-a"), agentCaller("arch-b")
			f.design("wi_1")
			f.must(f.approve("wi_1", a, ""))
			f.must(f.approve("wi_1", a, ""))
			other := a
			other.name = "Arch-A-again"
			f.must(f.approve("wi_1", other, "")) // the same principal under another name
			c := f.card("wi_1", CreateGateCardRequest{})
			f.answer(c, "arch-a", "agent", GateCardOutcomeApproved, approveOnly, "")
			f.at("wi_1", "d_gate")
			f.denied("another agent", f.approve("wi_1", agentCaller("flow-lead"), ""))
			unproven := b
			unproven.who.Verified = false
			f.denied("an unproven name", f.approve("wi_1", unproven, ""))
			f.at("wi_1", "d_gate")

			// What was decided in an earlier visit counts for nothing.
			f.must(f.reject("wi_1", b))
			f.at("wi_1", "d_draft")
			f.must(f.move("wi_1", "d_submit"))
			f.answer(c, "arch-b", "agent", GateCardOutcomeStale, approveOnly, "")
			f.must(f.approve("wi_1", b, ""))
			f.at("wi_1", "d_gate")
			f.must(f.approve("wi_1", a, ""))
			f.at("wi_1", "d_done")
		})
	})
	t.Run("role without Hive", func(t *testing.T) {
		onBothStores(t, func(t *testing.T, store domain.Store) {
			f := newPinnedFixture(t, store, domain.ApprovalConfig{RequiredApprovers: 1, ApproverRoleID: "architect"})
			f.svc.identity = nil
			f.design("wi_1")
			f.denied("no identity provider", f.approve("wi_1", agentCaller("arch-a"), ""))
			f.at("wi_1", "d_gate")
		})
	})
}

// TestNotesResubmitBindsNewDigest checks that an approval is for exactly what was
// shown, and ends when that changes.
func TestNotesResubmitBindsNewDigest(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		ctx := t.Context()
		f := newPinnedFixture(t, store, domain.ApprovalConfig{RequiredApprovers: 1, HumanOnly: true, Subject: &domain.GateSubjectConfig{Kind: domain.GateKindWorkItemContent}})
		describe := func(id, text string) {
			t.Helper()
			_, err := f.svc.EditWorkItem(ctx, id, &domain.WorkItemPatch{Description: &text}, "flow-lead")
			f.must(err)
		}
		attach := func(id, body string) *domain.WorkItemAttachment {
			t.Helper()
			a, err := f.svc.AddAttachment(ctx, AddAttachmentRequest{WorkItemID: id, Filename: "design.txt", Body: strings.NewReader(body), Size: int64(len(body)), CreatedBy: "flow-lead"})
			f.must(err)
			return a
		}
		// shownClean checks that the last card posted is c and shows only its question.
		shownClean := func(c *domain.GateCard) {
			t.Helper()
			shown := f.chat.questions[len(f.chat.questions)-1].Question
			if !strings.HasPrefix(c.Question, "Approve ") || !strings.HasSuffix(shown, c.Question) {
				t.Fatalf("shown %q, want the question %q", shown, c.Question)
			}
			for _, raw := range []string{domain.GateKindWorkItemContent, "sha256:", "digest", c.SubjectDigest, "Description:", "Attachment:"} {
				if strings.Contains(shown, raw) {
					t.Fatalf("the card shows %q: %q", raw, shown)
				}
			}
		}
		kaz := personCaller("kaz")
		f.design("wi_1")
		f.add("wi_next", "ins_build", "b_triage")
		f.link("wi_next", domain.LinkTypeBlockedBy, "wi_1")

		if _, err := f.svc.CreateGateCard(ctx, CreateGateCardRequest{WorkItemID: "wi_1", OtherAction: domain.GateCardApprove}); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("other_action approve: %v", err)
		}
		notes := true
		c1 := f.card("wi_1", CreateGateCardRequest{})
		if c1.SubjectID == "" || c1.SubjectDigest != f.digest("wi_1", "d_gate") {
			t.Fatalf("card = %+v", c1)
		}
		shownClean(c1)
		saved, err := store.GetGateCardByMessageID(ctx, c1.QuestionMessageID)
		f.must(err)
		if saved.SubjectID != c1.SubjectID || saved.SubjectDigest != c1.SubjectDigest {
			t.Fatalf("saved card = %+v", saved)
		}
		f.must(store.CreateGateCard(ctx, &domain.GateCard{ID: "gc_old", WorkItemID: "wi_1", InstanceID: "ins_design", StepID: "d_gate", Channel: "design",
			QuestionMessageID: 5, Options: c1.Options, AllowOther: true, OtherAction: domain.GateCardApprove, SubjectDigest: c1.SubjectDigest, CreatedAt: c1.CreatedAt}))
		f.answer(&domain.GateCard{QuestionMessageID: 5}, "kaz", "user", GateCardOutcomeDenied, nil, "looks good") // stored before notes could not approve
		f.answer(&domain.GateCard{QuestionMessageID: 99999}, "kaz", "user", GateCardOutcomeUnknown, approveOnly, "")
		if f.decisions("wi_1", "d_gate") != 0 {
			t.Fatal("an answer that approves nothing was recorded")
		}
		plain := f.card("wi_1", CreateGateCardRequest{Options: []domain.GateCardOption{{Label: "Approve", Action: domain.GateCardApprove}}, AllowOther: &notes})
		f.answer(plain, "kaz", "user", GateCardOutcomeDenied, approveOnly, "but change the title")
		f.at("wi_1", "d_gate")

		// Notes send it back, also with Approve chosen.
		c2 := f.card("wi_1", CreateGateCardRequest{})
		f.answer(c2, "kaz", "user", GateCardOutcomeRejected, approveOnly, "change the title")
		f.at("wi_1", "d_draft")
		old := c2.SubjectDigest
		describe("wi_1", "second")
		f.must(f.move("wi_1", "d_submit"))
		f.answer(c2, "kaz", "user", GateCardOutcomeStale, approveOnly, "")
		if f.digest("wi_1", "d_gate") == old {
			t.Fatal("the new content has the old digest")
		}
		if err := f.approve("wi_1", kaz, old); !errors.Is(err, domain.ErrGateSubjectMismatch) {
			t.Fatalf("approval of the old digest: %v", err)
		}

		// An edit after the card was posted ends what it shows.
		c3 := f.card("wi_1", CreateGateCardRequest{})
		a := attach("wi_1", "v1")
		f.answer(c3, "kaz", "user", GateCardOutcomeDenied, approveOnly, "")
		f.at("wi_1", "d_gate")
		c4 := f.card("wi_1", CreateGateCardRequest{})
		shownClean(c4) // with an attachment
		f.open("wi_next", "wi_1")
		f.answer(c4, "kaz", "user", GateCardOutcomeApproved, approveOnly, "")
		f.at("wi_1", "d_done")
		f.open("wi_next")

		// So does any edit after the approval, until it is approved again.
		edits := []func(){
			func() { describe("wi_1", "third") },
			func() { attach("wi_1", "v2") },
			func() { f.must(f.svc.DeleteAttachment(ctx, "wi_1", a.ID, "flow-lead")) },
		}
		for i, edit := range edits {
			edit()
			f.at("wi_1", "d_draft")
			f.open("wi_next", "wi_1")
			if err := f.move("wi_next", "b_start"); !errors.Is(err, ErrApprovalRequired) {
				t.Fatalf("edit %d: start = %v", i, err)
			}
			if got := f.audited(domain.AuditEventGateApprovalInvalidated); got != i+1 {
				t.Fatalf("edit %d: %d audit events", i, got)
			}
			f.must(f.move("wi_1", "d_submit"))
			f.open("wi_next", "wi_1")
			f.must(f.approve("wi_1", kaz, f.digest("wi_1", "d_gate")))
			f.at("wi_1", "d_done")
			f.open("wi_next")
		}
		// An edit that leaves the content as it is ends nothing.
		title := "New title"
		_, err = f.svc.EditWorkItem(ctx, "wi_1", &domain.WorkItemPatch{Title: &title, FieldsPatch: map[string]json.RawMessage{"note": json.RawMessage(`"x"`)}}, "flow-lead")
		f.must(err)
		f.at("wi_1", "d_done")
		// One that Flow didn't see still blocks what waits.
		w, err := store.GetWorkItem(ctx, "wi_1")
		f.must(err)
		w.Description = "changed in the store"
		f.must(store.UpdateWorkItem(ctx, w))
		f.open("wi_next", "wi_1")
	})
}

// TestGateCardShowsActionSubject checks that the card of a gate that approves an
// action, not the item's content, shows what that action is.
func TestGateCardShowsActionSubject(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		ref := "sha256:" + strings.Repeat("ab", 32)
		f := newPinnedFixture(t, store, domain.ApprovalConfig{RequiredApprovers: 1, Subject: &domain.GateSubjectConfig{Kind: "document", Ref: ref,
			Details: []domain.GateSubjectDetail{{Key: "destination", Label: "Destination", Value: "store"}}}})
		f.design("wi_1")
		c := f.card("wi_1", CreateGateCardRequest{})
		shown := f.chat.questions[len(f.chat.questions)-1].Question
		for _, want := range []string{"document `" + ref + "`", "digest `" + c.SubjectDigest + "`", "Destination: `store`"} {
			if c.SubjectDigest == "" || !strings.Contains(shown, want) {
				t.Fatalf("the card lacks %q: %q", want, shown)
			}
		}
	})
}

// TestRequiredApprovalSurvivesEditsAndClose checks that only the approval of a
// blocking item ends the wait for it.
func TestRequiredApprovalSurvivesEditsAndClose(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		ctx := t.Context()
		f := newPinnedFixture(t, store, domain.ApprovalConfig{RequiredApprovers: 1, HumanOnly: true, AllowedApprovers: []string{"kaz"},
			Subject: &domain.GateSubjectConfig{Kind: domain.GateKindWorkItemContent}})
		kaz, lead := personCaller("kaz"), agentCaller("flow-lead")
		as := func(c caller) LinkCaller { return LinkCaller{Name: c.name, AuthMethod: c.auth, Approver: c.who} }

		// Weakening the gate takes a person.
		weaken := map[string]func(*domain.WorkflowTemplate){
			"human_only off":    func(w *domain.WorkflowTemplate) { w.Steps[1].Approval.HumanOnly = false },
			"approvers cleared": func(w *domain.WorkflowTemplate) { w.Steps[1].Approval.AllowedApprovers = nil },
			"approver added": func(w *domain.WorkflowTemplate) {
				w.Steps[1].Approval.AllowedApprovers = []string{"kaz", "flow-lead"}
			},
			"fewer approvers": func(w *domain.WorkflowTemplate) { w.Steps[1].Approval.RequiredApprovers = 0 },
			"no subject":      func(w *domain.WorkflowTemplate) { w.Steps[1].Approval.Subject = nil },
			"no gate":         func(w *domain.WorkflowTemplate) { w.Steps[1].Type, w.Steps[1].Approval = domain.StepTypeTask, nil },
			"gate deleted":    func(w *domain.WorkflowTemplate) { w.Steps = slices.Delete(w.Steps, 1, 2) },
			"a way around": func(w *domain.WorkflowTemplate) {
				w.Transitions = append(w.Transitions, domain.Transition{ID: "d_skip", FromStepID: "d_draft", ToStepID: "d_done"})
			},
			"a way out": func(w *domain.WorkflowTemplate) {
				w.IntegrationHooks = append(w.IntegrationHooks, domain.IntegrationHook{ID: "x", TransitionID: "d_approve", AdapterType: "flow", Action: actionCloseWithoutPublishing})
			},
		}
		f.design("wi_1")
		for name, change := range weaken {
			old, err := store.GetTemplate(ctx, "tpl_design")
			f.must(err)
			next, err := store.GetTemplate(ctx, "tpl_design")
			f.must(err)
			if a := next.Steps[1].Approval; !a.HumanOnly || !slices.Equal(a.AllowedApprovers, []string{"kaz"}) {
				t.Fatalf("stored gate = %+v", a)
			}
			change(next)
			f.denied(name, f.svc.CheckTemplateChange(ctx, old, next, lead.auth, lead.who))
			f.must(f.svc.CheckTemplateChange(ctx, old, next, kaz.auth, kaz.who))
		}
		old, err := store.GetTemplate(ctx, "tpl_design")
		f.must(err)
		f.denied("template deleted", f.svc.CheckTemplateChange(ctx, old, nil, lead.auth, lead.who))
		renamed := *old
		renamed.Name = "Design 2"
		f.must(f.svc.CheckTemplateChange(ctx, old, &renamed, lead.auth, lead.who))

		// Linked from either item, it is required and can't be dropped.
		blocked := func(id string) {
			t.Helper()
			if err := f.move(id, "b_start"); !errors.Is(err, ErrApprovalRequired) || !errors.Is(err, domain.ErrInvalidState) || !strings.Contains(err.Error(), "wi_1") {
				t.Fatalf("start of %s: %v", id, err)
			}
		}
		f.add("wi_a", "ins_build", "b_triage")
		f.add("wi_b", "ins_build", "b_triage")
		f.link("wi_a", domain.LinkTypeBlockedBy, "wi_1")
		f.link("wi_1", domain.LinkTypeBlocks, "wi_b")
		for _, id := range []string{"wi_a", "wi_b"} {
			blocked(id)
			_, err := f.svc.AuthorizeUnlink(ctx, id, []string{"wi_1"}, as(lead))
			f.denied("unlink "+id, err)
		}
		// Linking it again as an ordinary blocker doesn't make it one.
		f.must(store.UpsertExternalLink(ctx, &domain.ExternalLink{WorkItemID: "wi_a", Adapter: domain.RuleLinkAdapter, ServiceType: domain.LinkTypeBlockedBy, ExternalID: "wi_1"}))
		g, err := store.GetBlockGraph(ctx)
		f.must(err)
		if !g.Required[[2]string{"wi_a", "wi_1"}] || !g.Required[[2]string{"wi_b", "wi_1"}] {
			t.Fatalf("required = %v", g.Required)
		}

		// Ends without an approval.
		for _, end := range []string{"d_close", "d_decline"} {
			id := "wi_" + end
			f.add(id, "ins_design", "d_draft")
			f.add("wi_after_"+end, "ins_build", "b_triage")
			f.link("wi_after_"+end, domain.LinkTypeBlockedBy, id)
			f.must(f.move(id, end))
			f.open("wi_after_"+end, id)
		}

		// A person removes the link: recorded, and no approval.
		waived, err := f.svc.AuthorizeUnlink(ctx, "wi_b", []string{"wi_1"}, as(kaz))
		f.must(err)
		if !slices.Equal(waived, []string{"wi_1"}) {
			t.Fatalf("waived = %v", waived)
		}
		f.must(store.DeleteExternalLink(ctx, &domain.ExternalLink{WorkItemID: "wi_1", Adapter: domain.RuleLinkAdapter, ServiceType: domain.LinkTypeBlocks, ExternalID: "wi_b"}))
		f.svc.AuditUnlinked(ctx, "wi_b", waived, as(kaz))
		if f.audited(domain.AuditEventRequiredApprovalRemoved) != 1 || f.decisions("wi_1", "d_gate") != 0 {
			t.Fatal("the removal was not audited, or counts as an approval")
		}
		f.must(f.move("wi_b", "b_start"))
		blocked("wi_a")

		// The weakened gate, then the approval, which still counts.
		weak, err := store.GetTemplate(ctx, "tpl_design")
		f.must(err)
		weak.Steps[1].Approval.HumanOnly, weak.Steps[1].Approval.AllowedApprovers = false, nil
		f.must(store.UpdateTemplate(ctx, weak))
		blocked("wi_a")
		f.must(f.approve("wi_1", kaz, f.digest("wi_1", "d_gate")))
		f.open("wi_a")
		_, err = f.svc.AuthorizeUnlink(ctx, "wi_a", []string{"wi_1"}, as(lead)) // nothing left to protect
		f.must(err)
		f.must(f.move("wi_a", "b_start"))

		// Ordinary blockers wait for the end only, and a plain gate can be made
		// a required one.
		plain, err := store.GetTemplate(ctx, "tpl_design")
		f.must(err)
		plain.Steps[1].Approval.Subject = nil
		f.must(store.UpdateTemplate(ctx, plain))
		f.add("wi_plain", "ins_design", "d_draft")
		f.add("wi_c", "ins_build", "b_triage")
		f.add("wi_d", "ins_build", "b_triage")
		f.link("wi_c", domain.LinkTypeBlockedBy, "wi_plain")
		f.link("wi_d", domain.LinkTypeRequiredApproval, "wi_plain")
		f.must(f.move("wi_c", "b_start")) // by hand, as always
		if err := f.move("wi_d", "b_start"); !errors.Is(err, ErrApprovalRequired) {
			t.Fatalf("explicit link: %v", err)
		}
		f.must(f.move("wi_plain", "d_close"))
		f.open("wi_c")
		f.open("wi_d", "wi_plain")
	})
}

// TestRequiredApprovalOfDeletedItem deletes a blocking item from the database,
// which Flow itself never does.
func TestRequiredApprovalOfDeletedItem(t *testing.T) {
	g := domain.NewBlockGraph([]domain.ExternalLink{
		{WorkItemID: "wi_a", Adapter: domain.RuleLinkAdapter, ServiceType: domain.LinkTypeBlockedBy, ExternalID: "wi_gone", RequiredApproval: true},
		{WorkItemID: "wi_a", Adapter: domain.RuleLinkAdapter, ServiceType: domain.LinkTypeBlockedBy, ExternalID: "wi_gone_too"},
	})
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newPinnedFixture(t, store, domain.ApprovalConfig{RequiredApprovers: 1, HumanOnly: true})
		f.add("wi_a", "ins_build", "b_triage")
		open, err := f.svc.openBlockers(t.Context(), g, &itemFinality{s: f.svc}, "wi_a")
		f.must(err)
		if !slices.Equal(open, []string{"wi_gone"}) {
			t.Fatalf("open = %v, want only the one whose approval is required", open)
		}
		lead := agentCaller("flow-lead")
		f.denied("waive a deleted item", f.svc.mayWaive(t.Context(), "wi_gone", LinkCaller{Name: lead.name, AuthMethod: lead.auth, Approver: lead.who}))
	})
}

// TestBlockedWorkerAndPublish checks that an item goes no further, gets no worker
// and publishes nothing while it waits for an approval.
func TestBlockedWorkerAndPublish(t *testing.T) {
	t.Run("publish", func(t *testing.T) {
		onBothStores(t, func(t *testing.T, store domain.Store) {
			f := newPinnedFixture(t, store, domain.ApprovalConfig{RequiredApprovers: 1, HumanOnly: true})
			kaz := personCaller("kaz")
			waits := func(what string, err error) {
				t.Helper()
				if !errors.Is(err, ErrApprovalRequired) {
					t.Fatalf("%s: err = %v, want ErrApprovalRequired", what, err)
				}
			}
			// A fix without a design only waits for the visual check.
			f.add("wi_fix", "ins_build", "b_work")
			f.must(f.move("wi_fix", "b_submit"))
			f.denied("visual check by a lead", f.approve("wi_fix", agentCaller("flow-lead"), ""))
			if f.pub.calls != 0 {
				t.Fatal("published without the visual check")
			}
			f.must(f.approve("wi_fix", kaz, ""))
			f.at("wi_fix", "b_pr")
			if f.pub.calls != 1 || f.forge.opened != 1 {
				t.Fatalf("published %d times, opened %d pull requests", f.pub.calls, f.forge.opened)
			}
			// The approval it needs is linked while its pull request is open.
			f.design("wi_design")
			f.link("wi_fix", domain.LinkTypeBlockedBy, "wi_design")
			waits("merge", f.move("wi_fix", "b_merge"))

			f.add("wi_ui", "ins_build", "b_work")
			f.link("wi_design", domain.LinkTypeBlocks, "wi_ui")
			waits("forward", f.move("wi_ui", "b_submit"))
			f.must(f.move("wi_ui", "b_back"))
			waits("start", f.move("wi_ui", "b_start"))
			f.add("wi_cancel", "ins_build", "b_work")
			f.link("wi_cancel", domain.LinkTypeBlockedBy, "wi_design")
			f.must(f.move("wi_cancel", "b_cancel"))
			f.add("wi_gate", "ins_build", "b_work")
			f.must(f.move("wi_gate", "b_submit"))
			f.link("wi_gate", domain.LinkTypeBlockedBy, "wi_design")
			waits("publish", f.approve("wi_gate", kaz, ""))
			f.at("wi_gate", "b_visual")
			if f.pub.calls != 1 || len(f.forge.merged) != 0 {
				t.Fatal("published or merged without the approval")
			}

			f.must(f.approve("wi_design", kaz, ""))
			f.must(f.approve("wi_gate", kaz, "")) // approving again retries
			f.at("wi_gate", "b_pr")
			f.must(f.move("wi_ui", "b_start"))
			f.must(f.move("wi_ui", "b_submit"))
			if f.pub.calls != 2 {
				t.Fatalf("published %d times, want 2", f.pub.calls)
			}
		})
	})
	t.Run("worker", func(t *testing.T) {
		onBothStores(t, func(t *testing.T, store domain.Store) {
			ctx := t.Context()
			p := newPinnedFixture(t, store, domain.ApprovalConfig{RequiredApprovers: 1, HumanOnly: true})
			w := newWorkerFixtureOn(t, store, `{"auto_start":true}`, `{}`, false)
			w.svc.WithPrincipals(pinnedPeople).WithChat(&recordingChat{})
			p.svc = w.svc
			p.design("wi_design")
			p.link("wi_wk", domain.LinkTypeBlockedBy, "wi_design")
			spawned := func(want int) {
				t.Helper()
				w.svc.WaitAutoStart()
				w.svc.WaitWorkers()
				w.launcher.mu.Lock()
				defer w.launcher.mu.Unlock()
				if len(w.launcher.spawns) != want {
					t.Fatalf("%d workers started, want %d", len(w.launcher.spawns), want)
				}
			}
			w.svc.checkAutoStart(ctx, "ins_wk")
			spawned(0)
			p.at("wi_wk", "stp_df_triage")

			// An item that is in its worker step already.
			it, err := store.GetWorkItem(ctx, "wi_wk")
			p.must(err)
			it.CurrentStepID = "stp_df_in_progress"
			p.must(store.UpdateWorkItem(ctx, it))
			if _, err := w.svc.RestartItemWorker(ctx, "wi_wk", "flow-lead"); !errors.Is(err, ErrApprovalRequired) {
				t.Fatalf("restart = %v", err)
			}
			inst, err := store.GetInstance(ctx, "ins_wk")
			p.must(err)
			cfg, _ := runtimeConfig(inst)
			w.svc.queueSpawn(inst, w.svc.workerSpec(cfg, inst, it, nil), "")
			spawned(0)
			if p.audited(domain.AuditEventWorkerSkippedForApproval) != 1 {
				t.Fatal("the withheld start was not recorded")
			}
			// A start that waited in the queue.
			q := &domain.QueuedSpawn{WorkItemID: "wi_wk", InstanceID: "ins_wk", WaitingFor: domain.SpawnWaitSlot, Token: "tok"}
			p.must(store.PutQueuedSpawn(ctx, q))
			w.svc.attemptQueuedSpawn(ctx, q)
			spawned(0)
			p.must(store.DeleteQueuedSpawnToken(ctx, "wi_wk", "tok"))

			p.must(p.approve("wi_design", personCaller("kaz"), ""))
			spawned(1)
			if _, err := w.svc.RestartItemWorker(ctx, "wi_wk", "flow-lead"); err != nil {
				t.Fatalf("restart after the approval = %v", err)
			}
			spawned(2)
		})
	})
}
