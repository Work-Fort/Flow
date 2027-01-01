// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// uploadSubject is what a gate approves: the attachment whose digest the item
// names.
func uploadSubject() *domain.GateSubjectConfig {
	return &domain.GateSubjectConfig{Kind: "upload", Ref: "{{field.upload}}"}
}

// decisionSignature has bytes that are neither text nor JSON.
func decisionSignature(seed byte) *domain.ApprovalSignature {
	return &domain.ApprovalSignature{KeyID: "key-1", Algorithm: "alg/any",
		Statement: []byte{seed, 0, 0xff, '\n', '"'}, Signature: []byte{0xfe, 0, seed}}
}

// RunSignedDecisions checks, against a store, signed approvals and rejections,
// the gate settings about them, and that approved attachments stay.
func RunSignedDecisions(t *testing.T, open func(t *testing.T) domain.Store) {
	t.Run("signatures are stored verbatim", func(t *testing.T) { runSignatures(t, open) })
	t.Run("gate settings", func(t *testing.T) { runSignedGateSettings(t, open) })
	t.Run("each visit needs its own decisions", func(t *testing.T) { runGateReentry(t, open) })
	t.Run("attachments a subject names stay", func(t *testing.T) { runSubjectAttachments(t, open) })
}

func runSignatures(t *testing.T, open func(t *testing.T) domain.Store) {
	e := newGateEnv(t, open, nil, 2)
	e.item("wi_1", "{}")
	e.must(e.move("wi_1", "stored"))
	approve := func(who string, sig *domain.ApprovalSignature) error {
		_, err := e.svc.ApproveItem(e.ctx, workflow.ApproveRequest{WorkItemID: "wi_1", CallerID: who, Signature: sig,
			Approver: workflow.Approver{Kind: workflow.ApproverUser, Principal: "sub-" + who}})
		return err
	}
	for name, sig := range map[string]*domain.ApprovalSignature{
		"no key":        {Algorithm: "a", Statement: []byte("s"), Signature: []byte("s")},
		"no algorithm":  {KeyID: "k", Statement: []byte("s"), Signature: []byte("s")},
		"no statement":  {KeyID: "k", Algorithm: "a", Signature: []byte("s")},
		"no signature":  {KeyID: "k", Algorithm: "a", Statement: []byte("s")},
		"big statement": {KeyID: "k", Algorithm: "a", Statement: make([]byte, 64<<10+1), Signature: []byte("s")},
	} {
		if err := approve("ann", sig); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: %v", name, err)
		}
	}
	e.must(approve("ann", decisionSignature(1)))
	e.must(approve("bea", nil)) // optional here
	e.at("wi_1", "done")

	e.item("wi_2", "{}")
	e.must(e.move("wi_2", "stored"))
	_, err := e.svc.RejectItem(e.ctx, workflow.RejectRequest{WorkItemID: "wi_2", CallerID: "ann", Signature: decisionSignature(2),
		Approver: workflow.Approver{Kind: workflow.ApproverUser, Principal: "sub-ann"}})
	e.must(err)

	want := map[string]*domain.ApprovalSignature{"wi_1 ann": decisionSignature(1), "wi_1 bea": nil, "wi_2 ann": decisionSignature(2)}
	for _, id := range []string{"wi_1", "wi_2"} {
		list, err := e.store.ListApprovals(e.ctx, id, "")
		e.must(err)
		for _, a := range list {
			key := id + " " + a.AgentID
			w, ok := want[key]
			if !ok || !reflect.DeepEqual(a.Signature, w) {
				t.Errorf("%s: signature %+v, want %+v", key, a.Signature, w)
			}
			delete(want, key)
		}
	}
	if len(want) != 0 {
		t.Errorf("not listed: %v", want)
	}
}

func runSignedGateSettings(t *testing.T, open func(t *testing.T) domain.Store) {
	e := newGateEnv(t, open, nil, 1)
	check := func(sign, closes bool) {
		t.Helper()
		tmpl, err := e.store.GetTemplate(e.ctx, "tpl_g")
		e.must(err)
		for _, st := range tmpl.Steps {
			if st.ID == "stp_gate" && (st.Approval.RequireSignature != sign || st.Approval.AllowNonApproverClose != closes) {
				t.Fatalf("approval = %+v, want %v %v", st.Approval, sign, closes)
			}
		}
	}
	check(false, false)
	for _, set := range [][2]bool{{true, false}, {false, true}, {true, true}, {false, false}} {
		tmpl, err := e.store.GetTemplate(e.ctx, "tpl_g")
		e.must(err)
		for i := range tmpl.Steps {
			if tmpl.Steps[i].ID == "stp_gate" {
				tmpl.Steps[i].Approval.RequireSignature, tmpl.Steps[i].Approval.AllowNonApproverClose = set[0], set[1]
			}
		}
		e.must(e.store.UpdateTemplate(e.ctx, tmpl))
		check(set[0], set[1])
	}

	// Who a gate lets decide is saved with the step, and cleared with it.
	for _, want := range []domain.ApprovalConfig{
		{HumanOnly: true}, {AllowedApprovers: []string{"Kaz", "user-2"}}, {HumanOnly: true, AllowedApprovers: []string{"kaz"}}, {},
	} {
		tmpl, err := e.store.GetTemplate(e.ctx, "tpl_g")
		e.must(err)
		for i := range tmpl.Steps {
			if tmpl.Steps[i].ID == "stp_gate" {
				tmpl.Steps[i].Approval.HumanOnly, tmpl.Steps[i].Approval.AllowedApprovers = want.HumanOnly, want.AllowedApprovers
			}
		}
		e.must(e.store.UpdateTemplate(e.ctx, tmpl))
		tmpl, err = e.store.GetTemplate(e.ctx, "tpl_g")
		e.must(err)
		for _, st := range tmpl.Steps {
			if st.ID == "stp_gate" && (st.Approval.HumanOnly != want.HumanOnly || !slices.Equal(st.Approval.AllowedApprovers, want.AllowedApprovers)) {
				t.Fatalf("approval = %+v, want %+v", st.Approval, want)
			}
		}
	}
}

// requireSignature changes the gate of a running template.
func (e *gateEnv) requireSignature() {
	e.Helper()
	tmpl, err := e.store.GetTemplate(e.ctx, "tpl_g")
	e.must(err)
	for i := range tmpl.Steps {
		if tmpl.Steps[i].ID == "stp_gate" {
			tmpl.Steps[i].Approval.RequireSignature = true
		}
	}
	e.must(e.store.UpdateTemplate(e.ctx, tmpl))
}

// The item goes gate -> done -> gate, as when whatever acts on the approval
// finds it invalid, and back through a rejection.
func runGateReentry(t *testing.T, open func(t *testing.T) domain.Store) {
	e := newGateEnv(t, open, uploadSubject(), 2)
	tmpl, err := e.store.GetTemplate(e.ctx, "tpl_g")
	e.must(err)
	tmpl.Transitions = append(tmpl.Transitions, domain.Transition{ID: "trn_invalid", TemplateID: "tpl_g", Key: "invalid", Name: "invalid",
		FromStepID: "stp_done", ToStepID: "stp_gate"})
	e.must(e.store.UpdateTemplate(e.ctx, tmpl))
	sha := strings.Repeat("a", 64)
	e.item("wi_1", `{"upload":"`+sha+`"}`)

	seen := map[string]bool{}
	fresh := func() *domain.GateSubject {
		t.Helper()
		g, err := e.store.LatestGateSubject(e.ctx, "wi_1", "stp_gate")
		e.must(err)
		if seen[g.ID] || g.Ref != sha {
			t.Fatalf("subject %+v was not saved anew (%v)", g, seen)
		}
		seen[g.ID] = true
		return g
	}
	// Two approvals are needed on each visit; earlier ones never count.
	visit := func() {
		t.Helper()
		g := fresh()
		_, err := e.approve("wi_1", "ann", g.Digest)
		e.must(err)
		e.at("wi_1", "gate")
	}
	e.must(e.move("wi_1", "stored"))
	visit()
	g, err := e.store.LatestGateSubject(e.ctx, "wi_1", "stp_gate")
	e.must(err)
	_, err = e.approve("wi_1", "bea", g.Digest)
	e.must(err)
	e.at("wi_1", "done")

	e.must(e.move("wi_1", "invalid"))
	visit()
	_, err = e.svc.RejectItem(e.ctx, workflow.RejectRequest{WorkItemID: "wi_1", CallerID: "bea",
		Approver: workflow.Approver{Kind: workflow.ApproverUser, Principal: "sub-bea"}})
	e.must(err)
	e.at("wi_1", "new")
	e.must(e.move("wi_1", "stored"))
	visit()

	// An unsigned approval stops counting when the gate begins to require
	// signatures.
	e.requireSignature()
	g, err = e.store.LatestGateSubject(e.ctx, "wi_1", "stp_gate")
	e.must(err)
	signed := func(who string) {
		t.Helper()
		_, err := e.svc.ApproveItem(e.ctx, workflow.ApproveRequest{WorkItemID: "wi_1", CallerID: who, SubjectDigest: g.Digest, Signature: decisionSignature(3),
			Approver: workflow.Approver{Kind: workflow.ApproverUser, Principal: "sub-" + who}})
		e.must(err)
	}
	if _, err := e.approve("wi_1", "bea", g.Digest); !errors.Is(err, domain.ErrSignatureRequired) {
		t.Fatalf("unsigned: %v", err)
	}
	signed("bea")
	e.at("wi_1", "gate")
	signed("cat")
	e.at("wi_1", "done")
}

func runSubjectAttachments(t *testing.T, open func(t *testing.T) domain.Store) {
	e := newGateEnv(t, open, uploadSubject(), 1)
	ctx := context.Background()
	named, other := strings.Repeat("a", 64), strings.Repeat("b", 64)
	e.item("wi_1", `{"upload":"`+named+`"}`)
	e.item("wi_2", `{"upload":"`+other+`"}`)
	attach := func(id, item, sha string) {
		t.Helper()
		e.must(e.store.CreateWorkItemAttachment(ctx, &domain.WorkItemAttachment{ID: id, WorkItemID: item, Filename: id, StorageKey: item + "/" + id, SHA256: sha}))
	}
	attach("att_named", "wi_1", named)
	attach("att_other", "wi_1", other)
	attach("att_old", "wi_1", "") // stored before Flow kept digests
	attach("att_elsewhere", "wi_2", named)
	attach("att_early", "wi_1", named)
	e.must(e.store.DeleteWorkItemAttachment(ctx, "att_early")) // no gate has seen it yet

	e.must(e.move("wi_1", "stored"))
	keeps := func(when string) {
		t.Helper()
		for _, id := range []string{"att_named", "att_old"} {
			if err := e.store.DeleteWorkItemAttachment(ctx, id); !errors.Is(err, domain.ErrAttachmentInUse) {
				t.Errorf("%s: delete %s: %v", when, id, err)
			}
			if _, err := e.store.GetWorkItemAttachment(ctx, id); err != nil {
				t.Errorf("%s: %s: %v", when, id, err)
			}
		}
	}
	keeps("at the gate")
	// The ID cannot be used again for other bytes either.
	if err := e.store.CreateWorkItemAttachment(ctx, &domain.WorkItemAttachment{ID: "att_named", WorkItemID: "wi_1", StorageKey: "x", SHA256: other}); !errors.Is(err, domain.ErrAlreadyExists) {
		t.Errorf("replace: %v", err)
	}
	g, err := e.store.LatestGateSubject(ctx, "wi_1", "stp_gate")
	e.must(err)
	_, err = e.approve("wi_1", "ann", g.Digest)
	e.must(err)
	keeps("after the approval")
	for _, id := range []string{"att_other", "att_elsewhere"} {
		if err := e.store.DeleteWorkItemAttachment(ctx, id); err != nil {
			t.Errorf("delete %s: %v", id, err)
		}
	}
}
