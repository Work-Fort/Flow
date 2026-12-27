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

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/provisioning"
)

const leadReviewed = flowv1.PublicationApprovalMode_PUBLICATION_APPROVAL_MODE_LEAD_REVIEWED

// RunPublications runs the PublicationStore contract tests.
func RunPublications(t *testing.T, open func(t *testing.T) domain.Store) {
	ctx := context.Background()
	setup := func(t *testing.T) domain.Store {
		s := open(t)
		must(t, s.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl_pub", Name: "pub", Version: 1,
			Steps: []domain.Step{{ID: "stp_pub", TemplateID: "tpl_pub", Key: "a", Name: "A", Type: domain.StepTypeTask}}}))
		must(t, s.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_pub", TemplateID: "tpl_pub", TemplateVersion: 1, TeamID: "t", Name: "p"}))
		for _, id := range []string{"wi_p1", "wi_p2"} {
			must(t, s.CreateWorkItem(ctx, &domain.WorkItem{ID: id, InstanceID: "ins_pub", Title: id, CurrentStepID: "stp_pub", Priority: domain.PriorityNormal}))
		}
		return s
	}
	wantCode := func(t *testing.T, err error, code commonv1.ProvisioningErrorCode) {
		t.Helper()
		if provisioning.CodeOf(err) != code {
			t.Fatalf("err = %v, want %v", err, code)
		}
	}
	const (
		stale   = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_POLICY_REVISION_STALE
		denied  = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_MERGE_POLICY_DENIED
		consent = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_CONSENT_MISSING
	)
	withGrant := func(grant string) *flowv1.PublicationPolicy {
		return &flowv1.PublicationPolicy{ApprovalMode: leadReviewed, PublishGrantId: grant, PublishGrantRevision: 2,
			Target: &flowv1.PublicationTarget{Provider: "github", UpstreamRepoId: "gh-900"}}
	}
	revocation := func(key string, at time.Time) domain.PublicationRevocation {
		return domain.PublicationRevocation{InstanceID: "ins_pub", IdempotencyKey: key, CombineKey: "c-" + key,
			ActorIssuer: "https://id.example.test", ActorSubject: "person-1", AcceptedAt: at}
	}
	at := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

	t.Run("defaults and compare-and-swap", func(t *testing.T) {
		s := setup(t)
		p, err := s.GetPublicationPolicy(ctx, "ins_pub")
		must(t, err)
		if p.Revision != 0 || p.Target != nil || p.ApprovalMode != flowv1.PublicationApprovalMode_PUBLICATION_APPROVAL_MODE_HUMAN_EACH_CHANGE {
			t.Fatalf("default = %v", p)
		}
		m, err := s.GetMergePolicy(ctx, "ins_pub")
		must(t, err)
		if m != nil {
			t.Fatalf("merge policy without a row = %v", m)
		}
		_, err = s.SetMergePolicy(ctx, "ins_nope", 0, commonv1.MergePolicy_MERGE_POLICY_HUMAN_ONLY)
		if !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("unknown instance: %v", err)
		}
		// Of writers with the same revision, exactly one wins.
		var wg sync.WaitGroup
		errs := make([]error, 6)
		for i := range errs {
			wg.Go(func() {
				_, errs[i] = s.SetMergePolicy(ctx, "ins_pub", 0, commonv1.MergePolicy_MERGE_POLICY_HUMAN_ONLY)
			})
		}
		wg.Wait()
		won := 0
		for _, err := range errs {
			if err == nil {
				won++
				continue
			}
			wantCode(t, err, stale)
		}
		if won != 1 {
			t.Fatalf("%d writers won", won)
		}
		if p, err = s.SetPublicationPolicy(ctx, "ins_pub", 0, withGrant("g1")); err != nil || p.Revision != 1 {
			t.Fatalf("set = %v, %v", p, err)
		}
		_, err = s.SetPublicationPolicy(ctx, "ins_pub", 0, withGrant("g2"))
		wantCode(t, err, stale)
		got, err := s.GetPublicationPolicy(ctx, "ins_pub")
		must(t, err)
		if !proto.Equal(got, p) {
			t.Fatalf("got %v, want %v", got, p)
		}
	})

	t.Run("a fork needs upstream only", func(t *testing.T) {
		s := setup(t)
		fork := withGrant("g1")
		fork.Target.ForkRepoId, fork.Target.ForkVerified = "gh-901", true
		_, err := s.SetPublicationPolicy(ctx, "ins_pub", 0, fork)
		wantCode(t, err, denied)
		_, err = s.SetMergePolicy(ctx, "ins_pub", 0, commonv1.MergePolicy_MERGE_POLICY_UPSTREAM_ONLY)
		must(t, err)
		_, err = s.SetPublicationPolicy(ctx, "ins_pub", 0, fork)
		must(t, err)
		_, err = s.SetMergePolicy(ctx, "ins_pub", 1, commonv1.MergePolicy_MERGE_POLICY_LEAD_APPROVES)
		wantCode(t, err, denied)
	})

	t.Run("revocation keeps to its grant", func(t *testing.T) {
		s := setup(t)
		_, err := s.SetPublicationPolicy(ctx, "ins_pub", 0, withGrant("g1"))
		must(t, err)
		for range 2 { // the second is a replay
			p, err := s.RevokePublicationConsent(ctx, revocation("k1", at))
			must(t, err)
			if p.Revision != 2 || p.ApprovalMode == leadReviewed || !p.ConsentRevokedAt.AsTime().Equal(at) || p.RevocationConfirmedAt != nil || p.PublishGrantId != "g1" {
				t.Fatalf("revoked = %v", p)
			}
		}
		_, err = s.SetPublicationPolicy(ctx, "ins_pub", 2, withGrant("g1"))
		wantCode(t, err, consent)
		_, err = s.SetPublicationPolicy(ctx, "ins_pub", 2, withGrant("g2"))
		must(t, err)
		// A late replay doesn't touch the new consent.
		p, err := s.RevokePublicationConsent(ctx, revocation("k1", at.Add(time.Hour)))
		must(t, err)
		if p.ApprovalMode != leadReviewed || p.ConsentRevokedAt != nil {
			t.Fatalf("replay revoked the new grant: %v", p)
		}
		pending, err := s.ListPendingRevocations(ctx)
		must(t, err)
		if len(pending) != 1 || pending[0].GrantID != "g1" || pending[0].CombineKey != "c-k1" {
			t.Fatalf("pending = %+v", pending)
		}
		target := pending[0]
		target.TeamID, target.RepoID = "team-a", "102"
		must(t, s.SetRevocationTarget(ctx, target))
		target.RepoID = "other"
		must(t, s.SetRevocationTarget(ctx, target))
		pending, err = s.ListPendingRevocations(ctx)
		must(t, err)
		if pending[0].TeamID != "team-a" || pending[0].RepoID != "102" {
			t.Fatalf("target = %+v", pending[0])
		}
		must(t, s.ConfirmRevocation(ctx, pending[0], at.Add(time.Minute)))
		p, err = s.GetPublicationPolicy(ctx, "ins_pub")
		must(t, err)
		if p.RevocationConfirmedAt != nil || p.PublishGrantId != "g2" || p.Revision != 3 {
			t.Fatalf("policy after the old grant was confirmed = %v", p)
		}
		if pending, err = s.ListPendingRevocations(ctx); err != nil || len(pending) != 0 {
			t.Fatalf("still pending: %v, %v", pending, err)
		}
	})

	t.Run("confirmation shows, and the revocation outlives the instance", func(t *testing.T) {
		s := setup(t)
		_, err := s.SetPublicationPolicy(ctx, "ins_pub", 0, withGrant("g1"))
		must(t, err)
		_, err = s.RevokePublicationConsent(ctx, revocation("k1", at))
		must(t, err)
		pending, err := s.ListPendingRevocations(ctx)
		must(t, err)
		must(t, s.ConfirmRevocation(ctx, pending[0], at.Add(time.Minute)))
		p, err := s.GetPublicationPolicy(ctx, "ins_pub")
		must(t, err)
		if p.Revision != 2 || !p.RevocationConfirmedAt.AsTime().Equal(at.Add(time.Minute)) {
			t.Fatalf("confirmed = %v", p)
		}
	})

	t.Run("operations", func(t *testing.T) {
		s := setup(t)
		_, err := s.SetPublicationPolicy(ctx, "ins_pub", 0, withGrant("g1"))
		must(t, err)
		op := domain.PublicationOperation{ActionID: "act1", WorkItemID: "wi_p1", InstanceID: "ins_pub", Kind: domain.PublicationPush, Request: "{}"}
		allow := func(p *flowv1.PublicationPolicy, m *flowv1.InstanceMergePolicy) error {
			if p.Revision != 1 || m != nil {
				t.Errorf("check saw %v, %v", p, m)
			}
			return nil
		}
		got, created, err := s.BeginPublicationOperation(ctx, op, allow)
		must(t, err)
		if !created || got.State != domain.PublicationStarted {
			t.Fatalf("begin = %+v, %v", got, created)
		}
		refuse := errors.New("refused")
		no := func(*flowv1.PublicationPolicy, *flowv1.InstanceMergePolicy) error { return refuse }
		if _, created, err = s.BeginPublicationOperation(ctx, op, no); err != nil || created {
			t.Fatalf("second begin: %v, %v", created, err)
		}
		op.ActionID = "act2"
		if _, _, err = s.BeginPublicationOperation(ctx, op, no); !errors.Is(err, refuse) {
			t.Fatalf("refused begin: %v", err)
		}
		if _, err = s.GetPublicationOperation(ctx, "act2"); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("a refused operation was stored: %v", err)
		}
		got.State = domain.PublicationUnknown
		must(t, s.UpdatePublicationOperation(ctx, *got))
		if l, err := s.ListUnsettledPublicationOperations(ctx); err != nil || len(l) != 1 {
			t.Fatalf("unsettled = %v, %v", l, err)
		}
		got.State, got.OperationID = domain.PublicationSucceeded, "op-1"
		must(t, s.UpdatePublicationOperation(ctx, *got))
		got.State = domain.PublicationUnknown // too late
		must(t, s.UpdatePublicationOperation(ctx, *got))
		if got, err = s.GetPublicationOperation(ctx, "act1"); err != nil || got.State != domain.PublicationSucceeded || got.OperationID != "op-1" {
			t.Fatalf("settled = %+v, %v", got, err)
		}
	})

	t.Run("item publications", func(t *testing.T) {
		s := setup(t)
		p := &flowv1.WorkItemPublication{WorkItemId: "wi_p1", Provider: "github", UpstreamRepoId: "gh-900"}
		q := &flowv1.WorkItemPublication{WorkItemId: "wi_p2", Provider: "github", UpstreamRepoId: "gh-900"}
		must(t, s.PutItemPublication(ctx, p, 0))
		must(t, s.PutItemPublication(ctx, q, 0)) // no number yet: no conflict
		if err := s.PutItemPublication(ctx, p, 0); !errors.Is(err, domain.ErrStaleWrite) {
			t.Fatalf("second create: %v", err)
		}
		p.PrNumber = proto.Int64(42)
		must(t, s.PutItemPublication(ctx, p, 1))
		if err := s.PutItemPublication(ctx, p, 1); !errors.Is(err, domain.ErrStaleWrite) {
			t.Fatalf("stale write: %v", err)
		}
		got, version, err := s.FindItemPublication(ctx, "github", "gh-900", 42)
		must(t, err)
		if version != 2 || !proto.Equal(got, p) {
			t.Fatalf("found %v at %d", got, version)
		}
		for _, k := range []struct {
			provider, repo string
			n              int64
		}{{"gitlab", "gh-900", 42}, {"github", "gh-901", 42}, {"github", "gh-900", 43}} {
			if _, _, err := s.FindItemPublication(ctx, k.provider, k.repo, k.n); !errors.Is(err, domain.ErrNotFound) {
				t.Fatalf("%+v: %v", k, err)
			}
		}
		q.PrNumber = proto.Int64(42)
		if err := s.PutItemPublication(ctx, q, 1); err == nil {
			t.Fatal("two items have the same pull request")
		}
	})
}
