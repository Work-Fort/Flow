// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunCeremonies runs the CeremonyStore contract tests.
func RunCeremonies(t *testing.T, open func(t *testing.T) domain.Store) {
	ctx := context.Background()
	const (
		pending    = flowv1.CeremonyState_CEREMONY_STATE_PENDING
		inProgress = flowv1.CeremonyState_CEREMONY_STATE_IN_PROGRESS
		ready      = flowv1.CeremonyState_CEREMONY_STATE_READY
		cancelled  = flowv1.CeremonyState_CEREMONY_STATE_CANCELLED
	)
	at := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	record := func(id string, created time.Time) *domain.CeremonyRecord {
		return &domain.CeremonyRecord{Audit: &domain.AuditEvent{Type: domain.AuditEventCeremonyCreated, AgentID: "ann"}, Request: &flowv1.CeremonyRequest{
			State: pending, CreatedAt: timestamppb.New(created), UpdatedAt: timestamppb.New(created),
			Requester: &commonv1.ActorRef{Subject: "ann", Issuer: proto.String("iss")},
			Binding: &flowv1.CeremonyBinding{RequestId: id, DeliveryServiceId: "svc", OperatorIssuer: "iss", OperatorSubject: "bob",
				ExpiresAt: &timestamppb.Timestamp{Seconds: created.Add(time.Minute).Unix()}},
		}}
	}
	allow := func(*domain.CeremonyFacts) error { return nil }
	to := func(state flowv1.CeremonyState) func(*domain.CeremonyRecord, *domain.CeremonyFacts) error {
		return func(r *domain.CeremonyRecord, _ *domain.CeremonyFacts) error {
			if r.Request.State != pending && state != ready {
				return domain.ErrStaleWrite
			}
			r.Request.State, r.Audit = state, &domain.AuditEvent{Type: domain.AuditEventCeremonyEnded, AgentID: "cer-actor"}
			return nil
		}
	}

	t.Run("create, refuse and read", func(t *testing.T) {
		s := open(t)
		no := errors.New("no")
		if err := s.CreateCeremony(ctx, record("cer_1", at), func(*domain.CeremonyFacts) error { return no }); !errors.Is(err, no) {
			t.Fatalf("err = %v", err)
		}
		if _, err := s.GetCeremony(ctx, "cer_1"); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("a refused ceremony is stored: %v", err)
		}
		must(t, s.CreateCeremony(ctx, record("cer_1", at), allow))
		if err := s.CreateCeremony(ctx, record("cer_1", at), allow); !errors.Is(err, domain.ErrCeremonyExists) {
			t.Fatalf("the same ID twice: %v", err)
		}
		got, err := s.GetCeremony(ctx, "cer_1")
		must(t, err)
		if !proto.Equal(got.Request, record("cer_1", at).Request) {
			t.Errorf("read %v", got.Request)
		}
		events, err := s.ListAuditEventsByAgent(ctx, "ann")
		must(t, err)
		if len(events) != 1 {
			t.Errorf("%d audit events", len(events))
		}
	})

	t.Run("a refusal keeps what was decided", func(t *testing.T) {
		s := open(t)
		must(t, s.CreateCeremony(ctx, record("cer_1", at), allow))
		no := errors.New("no")
		rec, changed, err := s.UpdateCeremony(ctx, "cer_1", "", func(r *domain.CeremonyRecord, f *domain.CeremonyFacts) error {
			_ = to(cancelled)(r, f)
			r.EndCode = 4
			return no
		})
		if !errors.Is(err, no) || !changed || rec.Request.State != cancelled {
			t.Fatalf("%v %v %v", rec, changed, err)
		}
		if got, err := s.GetCeremony(ctx, "cer_1"); err != nil || got.Request.State != cancelled || got.EndCode != 4 {
			t.Errorf("read %v, %v", got, err)
		}
		if _, changed, err = s.UpdateCeremony(ctx, "cer_1", "", func(*domain.CeremonyRecord, *domain.CeremonyFacts) error { return no }); changed || !errors.Is(err, no) {
			t.Errorf("nothing decided: %v %v", changed, err)
		}
		if _, _, err = s.UpdateCeremony(ctx, "cer_1", "", func(r *domain.CeremonyRecord, _ *domain.CeremonyFacts) error {
			r.Request.Binding.Action = "other"
			return nil
		}); err == nil {
			t.Error("the binding changed")
		}
	})

	t.Run("one of many wins", func(t *testing.T) {
		s := open(t)
		must(t, s.CreateCeremony(ctx, record("cer_1", at), allow))
		var wg sync.WaitGroup
		won := make(chan flowv1.CeremonyState, 10)
		for i := range 10 {
			state := []flowv1.CeremonyState{inProgress, cancelled}[i%2]
			wg.Go(func() {
				_, changed, err := s.UpdateCeremony(ctx, "cer_1", "", to(state))
				if changed {
					won <- state
				} else if !errors.Is(err, domain.ErrStaleWrite) {
					t.Errorf("err = %v", err)
				}
			})
		}
		wg.Wait()
		if len(won) != 1 {
			t.Fatalf("%d won", len(won))
		}
		got, err := s.GetCeremony(ctx, "cer_1")
		must(t, err)
		if want := <-won; got.Request.State != want {
			t.Errorf("state %v, want %v", got.Request.State, want)
		}
	})

	t.Run("a receipt key belongs to one request", func(t *testing.T) {
		s := open(t)
		must(t, s.CreateCeremony(ctx, record("cer_1", at), allow))
		must(t, s.CreateCeremony(ctx, record("cer_2", at), allow))
		record := func(r *domain.CeremonyRecord, f *domain.CeremonyFacts) error {
			r.ReceiptKey, r.ReceiptBody = "k", "b"
			return to(ready)(r, f)
		}
		_, _, err := s.UpdateCeremony(ctx, "cer_1", "k", record)
		must(t, err)
		owner := ""
		if _, _, err := s.UpdateCeremony(ctx, "cer_2", "k", func(r *domain.CeremonyRecord, f *domain.CeremonyFacts) error {
			owner = f.ReceiptKeyOwner
			return record(r, f)
		}); !errors.Is(err, domain.ErrCeremonyExists) || owner != "cer_1" {
			t.Errorf("err = %v, owner %q", err, owner)
		}
	})

	t.Run("registry and gate", func(t *testing.T) {
		s := open(t)
		must(t, s.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl_g", Name: "g", Version: 1, Steps: []domain.Step{
			{ID: "stp_a", TemplateID: "tpl_g", Key: "a", Name: "A", Type: domain.StepTypeTask},
			{ID: "stp_g", TemplateID: "tpl_g", Key: "g", Name: "G", Type: domain.StepTypeGate, Position: 1}}}))
		must(t, s.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_g", TemplateID: "tpl_g", TemplateVersion: 1, TeamID: "t", Name: "g"}))
		must(t, s.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi_g", InstanceID: "ins_g", Title: "g", CurrentStepID: "stp_a", Priority: domain.PriorityNormal}))
		linked := record("cer_1", at)
		linked.Request.Binding.LinkedWorkItemId, linked.Request.Binding.LinkedGateStepId, linked.Request.Binding.LinkedGateRevision = "wi_g", "stp_g", "rev"
		var facts *domain.CeremonyFacts
		see := func(f *domain.CeremonyFacts) error { facts = f; return nil }
		must(t, s.CreateCeremony(ctx, linked, see))
		if facts.Gate != nil || len(facts.Registry.Recipients) != 0 {
			t.Errorf("facts = %+v", facts)
		}
		reg := &domain.CeremonyRegistry{Recipients: []domain.CeremonyRecipient{{TargetNodeID: "n", RecipientID: "r", KeyFingerprint: "k", DeliveryServiceID: "svc"}}}
		must(t, s.SetCeremonyRegistry(ctx, reg, &domain.AuditEvent{Type: domain.AuditEventCeremonyRegistry}))
		bad := &domain.CeremonyRegistry{Recipients: append(reg.Recipients, reg.Recipients...)}
		if err := s.SetCeremonyRegistry(ctx, bad, &domain.AuditEvent{Type: domain.AuditEventCeremonyRegistry}); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("a recipient twice: %v", err)
		}
		step := "stp_g"
		g := &domain.GateSubject{ID: "gsub_1", WorkItemID: "wi_g", StepID: step, Kind: domain.GateKindCeremony, Ref: "ref", Action: map[string]string{"gate_revision": "rev"}}
		g.Digest = g.ComputeDigest()
		_, err := s.PatchWorkItem(ctx, "wi_g", &domain.WorkItemPatch{CurrentStepID: &step, GateSubject: g})
		must(t, err)
		_, _, err = s.UpdateCeremony(ctx, "cer_1", "", func(r *domain.CeremonyRecord, f *domain.CeremonyFacts) error {
			facts, r.GatePending = f, true
			return to(ready)(r, f)
		})
		must(t, err)
		if facts.Gate == nil || facts.Gate.ComputeDigest() != g.Digest || facts.Gate.Digest != g.Digest || facts.Registry.Recipient("n", "r") == nil {
			t.Errorf("facts = %+v", facts)
		}
		for rev, want := range map[string]bool{"rev": true, "other": false, "": false} {
			if got, err := s.CeremonyGateReady(ctx, "wi_g", "stp_g", rev); err != nil || got != want {
				t.Errorf("%q ready: %v, %v", rev, got, err)
			}
		}
		for _, want := range []int{1, 0} {
			if list, err := s.ListCeremonyGates(ctx); err != nil || len(list) != want {
				t.Errorf("%d gates, %v, want %d", len(list), err, want)
			}
			must(t, s.ClearCeremonyGate(ctx, "cer_1"))
		}
	})

	t.Run("lists and counts", func(t *testing.T) {
		s := open(t)
		for i, id := range []string{"cer_1", "cer_2", "cer_3"} {
			must(t, s.CreateCeremony(ctx, record(id, at.Add(time.Duration(i)*time.Second)), allow))
		}
		_, _, err := s.UpdateCeremony(ctx, "cer_2", "", to(cancelled))
		must(t, err)
		for name, c := range map[string]struct {
			f    domain.CeremonyFilter
			want string
		}{
			"all":           {domain.CeremonyFilter{All: true}, "cer_3 cer_2 cer_1 "},
			"requester":     {domain.CeremonyFilter{Issuer: "iss", Subject: "ann"}, "cer_3 cer_2 cer_1 "},
			"operator":      {domain.CeremonyFilter{Issuer: "iss", Subject: "bob", State: pending}, "cer_3 cer_1 "},
			"service":       {domain.CeremonyFilter{Subject: "svc", Service: "svc"}, "cer_3 cer_2 cer_1 "},
			"another":       {domain.CeremonyFilter{Issuer: "other", Subject: "bob"}, ""},
			"without names": {domain.CeremonyFilter{}, ""},
			"page":          {domain.CeremonyFilter{All: true, BeforeCreated: at.Add(time.Second).UnixMilli(), BeforeID: "cer_2"}, "cer_1 "},
		} {
			c.f.Limit = 10
			list, err := s.ListCeremonies(ctx, c.f)
			must(t, err)
			got := ""
			for _, r := range list {
				got += r.Request.GetBinding().GetRequestId() + " "
			}
			if got != c.want {
				t.Errorf("%s: %q, want %q", name, got, c.want)
			}
		}
		if n, err := s.CountCeremoniesFor(ctx, "iss", "bob", at); err != nil || n != 2 {
			t.Errorf("count = %d, %v", n, err)
		}
		if due, err := s.ListDueCeremonies(ctx, at.Add(time.Minute)); err != nil || len(due) != 1 || due[0] != "cer_1" {
			t.Errorf("due = %v, %v", due, err)
		}
	})
}
