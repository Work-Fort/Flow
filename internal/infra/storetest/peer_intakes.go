// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunPeerIntakes runs the PeerIntakeStore contract tests.
func RunPeerIntakes(t *testing.T, open func(t *testing.T) domain.Store) {
	ctx := context.Background()
	at := time.Date(2027, 1, 1, 12, 0, 0, 123456000, time.UTC)
	setup := func(t *testing.T) domain.Store {
		s := open(t)
		must(t, s.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl_pin", Name: "pin", Version: 1,
			Steps: []domain.Step{{ID: "stp_pin", TemplateID: "tpl_pin", Key: "a", Name: "A", Type: domain.StepTypeTask}}}))
		for _, id := range []string{"ins_pin1", "ins_pin2"} {
			must(t, s.CreateInstance(ctx, &domain.WorkflowInstance{ID: id, TemplateID: "tpl_pin", TemplateVersion: 1, TeamID: "t", Name: id,
				IntegrationConfigs: []domain.IntegrationConfig{{ID: "ic_" + id, InstanceID: id, AdapterType: "Peer_Intake", Config: []byte(`{"peers":[]}`)}, {ID: "ic2_" + id, InstanceID: id, AdapterType: "combine", Config: []byte(`{}`)}}}))
		}
		return s
	}
	intake := func(id, instance, sender, handoff string) *domain.PeerIntake {
		return &domain.PeerIntake{ID: id, InstanceID: instance, SenderPrincipal: sender, SourceFortID: "fort_a", TargetFortID: "fort_l", PayloadSHA256: "d-" + id, ReceivedAt: at,
			Submission: domain.PeerSubmission{HandoffID: handoff, Kind: domain.PeerIntakeFixOffer, Title: "T", Summary: "S\n", Severity: "low", SourceRef: "r",
				Offer: &domain.PeerRevisionOffer{OfferID: "o", SourceRepoID: "a", TargetRepoID: "b", BaseSHA: "1", HeadSHA: "2", BundleSHA256: "3"}}}
	}
	create := func(t *testing.T, s domain.Store, in *domain.PeerIntake) *domain.PeerIntake {
		t.Helper()
		got, created, err := s.CreatePeerIntake(ctx, in)
		must(t, err)
		if !created || got.Seq == 0 || got.State != domain.PeerIntakePending || !got.ReceivedAt.Equal(at) || !got.UpdatedAt.Equal(at) || !reflect.DeepEqual(got.Submission, in.Submission) {
			t.Fatalf("created %v %+v", created, got)
		}
		return got
	}
	item := func(id, instance string) *domain.WorkItem {
		return &domain.WorkItem{ID: id, InstanceID: instance, Title: "T", CurrentStepID: "stp_pin", Priority: domain.PriorityNormal, Bucket: domain.BucketBacklog}
	}
	binding := &domain.PeerRevisionBinding{PeerRevision: domain.PeerRevision{ImportID: "imp", OfferID: "o", HeadSHA: "2"}, BoundAt: at}

	t.Run("one per sender, instance and handoff", func(t *testing.T) {
		s := setup(t)
		first := create(t, s, intake("pin_1", "ins_pin1", "peer-a", "h"))
		create(t, s, intake("pin_2", "ins_pin2", "peer-a", "h"))
		create(t, s, intake("pin_3", "ins_pin1", "peer-b", "h"))
		again, created, err := s.CreatePeerIntake(ctx, intake("pin_4", "ins_pin1", "peer-a", "h"))
		must(t, err)
		if created || !reflect.DeepEqual(again, first) {
			t.Fatalf("again %v %+v, want %+v", created, again, first)
		}
		if _, err := s.GetPeerIntake(ctx, "ins_pin2", "pin_1"); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("read through another instance: %v", err)
		}
		if _, err := s.GetPeerIntakeByHandoff(ctx, "peer-c", "ins_pin1", "h"); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("read by another sender: %v", err)
		}
		got, err := s.ListPeerIntakes(ctx, domain.PeerIntakeFilter{InstanceID: "ins_pin1", Limit: 1})
		must(t, err)
		if len(got) != 1 || got[0].ID != "pin_3" {
			t.Fatalf("newest %+v", got)
		}
		got, err = s.ListPeerIntakes(ctx, domain.PeerIntakeFilter{InstanceID: "ins_pin1", State: domain.PeerIntakePending, BeforeSeq: got[0].Seq, Limit: 5})
		must(t, err)
		if len(got) != 1 || got[0].ID != "pin_1" {
			t.Fatalf("next %+v", got)
		}
	})

	t.Run("accept is one transaction", func(t *testing.T) {
		s := setup(t)
		create(t, s, intake("pin_1", "ins_pin1", "peer-a", "h"))
		bad := item("wi_bad", "ins_pin1")
		bad.MilestoneID = "mst_none"
		if err := s.AcceptPeerIntake(ctx, &domain.PeerIntakeDecision{IntakeID: "pin_1", By: "o", ByKind: "user", At: at, Item: bad, Binding: binding}); err == nil {
			t.Fatal("accepted with an unknown milestone")
		}
		in, err := s.GetPeerIntake(ctx, "ins_pin1", "pin_1")
		must(t, err)
		if in.State != domain.PeerIntakePending || in.WorkItemID != "" || in.Binding != nil {
			t.Fatalf("a failed accept left %+v", in)
		}
		must(t, s.AcceptPeerIntake(ctx, &domain.PeerIntakeDecision{IntakeID: "pin_1", By: "o", ByKind: "user", At: at.Add(time.Second), Item: item("wi_1", "ins_pin1"), Binding: binding}))
		in, err = s.GetPeerIntakeByWorkItem(ctx, "wi_1")
		must(t, err)
		if in.State != domain.PeerIntakeAccepted || in.DecidedBy != "o" || in.DecidedByKind != "user" || !in.DecidedAt.Equal(at.Add(time.Second)) || !in.UpdatedAt.Equal(in.DecidedAt) ||
			in.Binding == nil || in.Binding.PeerRevision != binding.PeerRevision || !in.Binding.BoundAt.Equal(at) {
			t.Fatalf("accepted %+v", in)
		}
		_, err = s.GetWorkItem(ctx, "wi_1")
		must(t, err)
		if err := s.DeclinePeerIntake(ctx, &domain.PeerIntakeDecision{IntakeID: "pin_1", By: "o", At: at}); !errors.Is(err, domain.ErrPeerIntakeDecided) {
			t.Fatalf("declined after the accept: %v", err)
		}
		// From another state than it is in, progress changes nothing.
		later := at.Add(time.Hour)
		must(t, s.SetPeerIntakeProgress(ctx, "pin_1", domain.PeerIntakeInReview, domain.PeerIntakeResolved, later))
		must(t, s.SetPeerIntakeProgress(ctx, "pin_1", domain.PeerIntakeAccepted, domain.PeerIntakeInProgress, later))
		in, err = s.GetPeerIntake(ctx, "ins_pin1", "pin_1")
		must(t, err)
		if in.State != domain.PeerIntakeInProgress || !in.UpdatedAt.Equal(later) || in.Binding.PeerRevision != binding.PeerRevision {
			t.Fatalf("moved on to %+v", in)
		}
	})

	t.Run("one decision", func(t *testing.T) {
		s := setup(t)
		for round := range 5 {
			id := fmt.Sprintf("pin_r%d", round)
			create(t, s, intake(id, "ins_pin1", "peer-a", id))
			var won, accepted atomic.Int32
			var wg sync.WaitGroup
			for i := range 8 {
				wg.Go(func() {
					var err error
					if i%2 == 0 {
						err = s.AcceptPeerIntake(ctx, &domain.PeerIntakeDecision{IntakeID: id, By: "o", At: at, Item: item(fmt.Sprintf("wi_%d_%d", round, i), "ins_pin1")})
						if err == nil {
							accepted.Add(1)
						}
					} else {
						err = s.DeclinePeerIntake(ctx, &domain.PeerIntakeDecision{IntakeID: id, By: "o", At: at, PublicNote: "n"})
					}
					if err == nil {
						won.Add(1)
					} else if !errors.Is(err, domain.ErrPeerIntakeDecided) {
						t.Error(err)
					}
				})
			}
			wg.Wait()
			in, err := s.GetPeerIntake(ctx, "ins_pin1", id)
			must(t, err)
			if won.Load() != 1 || (in.WorkItemID != "") != (accepted.Load() == 1) || (in.PublicNote == "n") != (accepted.Load() == 0) {
				t.Fatalf("%d won, %d of them accepted: %+v", won.Load(), accepted.Load(), in)
			}
		}
	})

	t.Run("configs of all instances", func(t *testing.T) {
		s := setup(t)
		got, err := s.ListIntegrationConfigs(ctx, "peer_intake")
		must(t, err)
		if len(got) != 2 || got[0].InstanceID != "ins_pin1" || got[1].InstanceID != "ins_pin2" {
			t.Fatalf("configs %+v", got)
		}
		create(t, s, intake("pin_1", "ins_pin2", "peer-a", "h"))
		must(t, s.DeleteInstance(ctx, "ins_pin2"))
	})
}
