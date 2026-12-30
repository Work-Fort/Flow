// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunSetupGrants runs the SetupGrantStore contract tests.
func RunSetupGrants(t *testing.T, open func(t *testing.T) domain.Store) {
	ctx := context.Background()
	s := open(t)
	at := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	const svc, op, other = "service-a", "op-create", "op-cleanup"
	cutoff := domain.SetupGrantCutoff{Epoch: "e1", Seq: 3, Digest: "d3"}
	admin := domain.SetupGrantActor{ID: "100", Username: "ann", Kind: "user", Issuer: "https://id.example.test"}
	event := func(id string) *domain.AuditEvent {
		return &domain.AuditEvent{ID: id, Type: domain.AuditEventSetupGrantsEnabled, AgentID: "ann"}
	}
	change := func(key string, enable bool, cut *domain.SetupGrantCutoff, base *int64, auditID string, ops ...string) (string, *domain.AuditEvent, error) {
		return s.ChangeSetupGrantRules(ctx, domain.SetupGrantRuleChange{
			Replay: domain.SetupGrantReplayKey{Issuer: "i", Subject: "100", Key: key}, RequestHash: fmt.Sprint(enable, ops), Service: svc, Operations: ops,
			BaseRevision: base, Enable: enable, Cutoff: cut, By: admin, At: at,
			Respond: func(rules []domain.SetupGrantRule, revision int64) (string, error) {
				return fmt.Sprintf("%d rules at %d", len(rules), revision), nil
			},
			Audit: func(int64) *domain.AuditEvent { return event(auditID) },
		})
	}
	issue := func(team string, cut domain.SetupGrantCutoff, auditID string) (domain.SetupGrantState, bool, error) {
		return s.IssueSetupGrant(ctx, domain.SetupGrantIssue{SetupGrantKey: domain.SetupGrantKey{Service: svc, Operation: op, TeamID: team}, Cutoff: cut, At: at, Audit: event(auditID)})
	}
	revoke := func(auditID string, all bool, teams ...string) ([]domain.SetupGrantKey, *domain.AuditEvent, error) {
		return s.RevokeSetupGrants(ctx, domain.SetupGrantRevocation{Service: svc, Operations: []string{op, other}, TeamIDs: teams, AllTeams: all, By: admin, At: at,
			Audit: func([]domain.SetupGrantKey) *domain.AuditEvent { return event(auditID) }})
	}
	state := func(want domain.SetupGrantRuleState, revision int64) domain.SetupGrantRule {
		t.Helper()
		r, err := s.GetSetupGrantRule(ctx, svc, op)
		if err != nil || r.State != want {
			t.Fatalf("rule = %+v, %v; want state %d", r, err, want)
		}
		if _, got, err := s.ListSetupGrantRules(ctx); err != nil || got != revision {
			t.Fatalf("revision = %d, %v; want %d", got, err, revision)
		}
		return *r
	}
	path := func(want bool) {
		t.Helper()
		if got, err := s.HasSetupGrantPath(ctx, svc, op); err != nil || got != want {
			t.Errorf("path = %v, %v; want %v", got, err, want)
		}
	}

	// Off by default.
	if rules, revision, err := s.ListSetupGrantRules(ctx); err != nil || len(rules) != 0 || revision != 0 {
		t.Fatalf("at first: %v, %d, %v", rules, revision, err)
	}
	if _, err := s.GetSetupGrantRule(ctx, svc, op); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("no rule: %v", err)
	}
	path(false)
	if got, issued, err := issue("t4", cutoff, ""); err != nil || issued || got != domain.SetupGrantNone {
		t.Errorf("issue without a rule = %v, %v, %v", got, issued, err)
	}

	// All or nothing: without a cutoff or an audit event nothing is saved.
	if _, _, err := change("k0", true, nil, new(int64), "", op); !errors.Is(err, domain.ErrInvalidState) {
		t.Errorf("enable without a cutoff: %v", err)
	}
	if err := s.RecordAuditEvent(ctx, event("taken")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := change("k0", true, &cutoff, new(int64), "taken", op); err == nil {
		t.Error("a change without its audit event was saved")
	}
	if rules, revision, err := s.ListSetupGrantRules(ctx); err != nil || len(rules) != 0 || revision != 0 {
		t.Fatalf("after failed changes: %v, %d, %v", rules, revision, err)
	}

	if out, ev, err := change("k1", true, &cutoff, new(int64), "", op); err != nil || out != "1 rules at 1" || ev == nil {
		t.Fatalf("enable = %q, %v, %v", out, ev, err)
	}
	if r := state(domain.SetupGrantRuleEnabled, 1); r.Cutoff != cutoff || r.UpdatedBy != admin || !r.UpdatedAt.Equal(at) || r.Revision != 1 {
		t.Errorf("rule = %+v", r)
	}
	path(true)
	// A repeated request, one that reuses its key, and one that is too late.
	if out, ev, err := change("k1", true, &domain.SetupGrantCutoff{Epoch: "e1", Seq: 9, Digest: "d9"}, new(int64), "", op); err != nil || out != "1 rules at 1" || ev != nil {
		t.Errorf("replay = %q, %v, %v", out, ev, err)
	}
	if _, _, err := change("k1", true, &cutoff, new(int64), "", op, other); !errors.Is(err, domain.ErrProvisioningKeyUsed) {
		t.Errorf("reused key: %v", err)
	}
	if _, _, err := change("k2", true, &cutoff, new(int64), "", other); !errors.Is(err, domain.ErrStaleRevision) {
		t.Errorf("stale: %v", err)
	}
	// An operation that is on keeps its cutoff.
	one := int64(1)
	if _, _, err := change("k3", true, &domain.SetupGrantCutoff{Epoch: "e1", Seq: 5, Digest: "d5"}, &one, "", op, other); err != nil {
		t.Fatal(err)
	}
	if r := state(domain.SetupGrantRuleEnabled, 2); r.Cutoff != cutoff || r.Revision != 1 {
		t.Errorf("the cutoff moved: %+v", r)
	}

	// Issuing.
	if _, _, err := issue("t4", cutoff, "taken"); err == nil {
		t.Error("a grant without its audit event was issued")
	}
	if got, issued, err := issue("t4", domain.SetupGrantCutoff{Epoch: "e1", Seq: 4, Digest: "d4"}, ""); err != nil || issued || got != domain.SetupGrantNone {
		t.Errorf("issue with another cutoff = %v, %v, %v", got, issued, err)
	}
	for i := range 2 {
		if got, issued, err := issue("t4", cutoff, ""); err != nil || issued != (i == 0) || got != domain.SetupGrantActive {
			t.Errorf("issue %d = %v, %v, %v", i, got, issued, err)
		}
	}
	if _, _, err := issue("t5", cutoff, ""); err != nil {
		t.Fatal(err)
	}

	// A late suspension doesn't hit a newer opt-in. Grants outlive the rule.
	suspend := func(cut domain.SetupGrantCutoff) bool {
		t.Helper()
		done, err := s.SuspendSetupGrantRule(ctx, domain.SetupGrantSuspend{Service: svc, Operation: op, Cutoff: cut, Reason: domain.SetupGrantHistoryMismatch, At: at, Audit: event("")})
		if err != nil {
			t.Fatal(err)
		}
		return done
	}
	if suspend(domain.SetupGrantCutoff{Epoch: "e0", Seq: 3, Digest: "d3"}) || !suspend(cutoff) || suspend(cutoff) {
		t.Error("only the rule with this cutoff is suspended, once")
	}
	if r := state(domain.SetupGrantRuleSuspended, 3); r.Suspension != domain.SetupGrantHistoryMismatch || r.Cutoff != cutoff || r.UpdatedBy != (domain.SetupGrantActor{}) || r.ActiveGrants != 2 {
		t.Errorf("suspended rule = %+v", r)
	}
	path(true)
	if _, _, err := change("k4", false, nil, nil, "", op); err != nil {
		t.Fatal(err)
	}
	if r := state(domain.SetupGrantRuleDisabled, 4); r.Suspension != 0 || r.ActiveGrants != 2 {
		t.Errorf("disabled rule = %+v", r)
	}
	if out, ev, err := change("k5", false, nil, nil, "", op); err != nil || ev != nil || out != "1 rules at 4" {
		t.Errorf("disable again = %q, %v, %v", out, ev, err)
	}
	path(true)
	if got, issued, err := issue("t6", cutoff, ""); err != nil || issued || got != domain.SetupGrantNone {
		t.Errorf("issue while disabled = %v, %v, %v", got, issued, err)
	}

	// Revoking is for good.
	for _, in := range []domain.SetupGrantRevocation{{Service: svc, Operations: []string{op}}, {Service: svc, AllTeams: true}, {Service: svc, Operations: []string{op}, AllTeams: true, TeamIDs: []string{"t4"}}} {
		if _, _, err := s.RevokeSetupGrants(ctx, in); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("revocation %+v: %v", in, err)
		}
	}
	if _, _, err := revoke("taken", true); err == nil {
		t.Error("a revocation without its audit event was saved")
	}
	want := func(revoked bool, teams ...string) {
		t.Helper()
		list, err := s.ListSetupGrants(ctx, domain.SetupGrantFilter{IncludeRevoked: revoked, Limit: 10})
		var got []string
		for _, g := range list {
			got = append(got, g.TeamID)
			if (g.State == domain.SetupGrantRevoked) != g.RevokedAt.Equal(at) || (g.State == domain.SetupGrantRevoked) != (g.RevokedBy == admin) || g.RuleRevision != 1 {
				t.Errorf("grant %+v", g)
			}
		}
		if err != nil || !slices.Equal(got, teams) {
			t.Errorf("grants (revoked %v) = %v, %v; want %v", revoked, got, err, teams)
		}
	}
	want(false, "t4", "t5")
	if got, ev, err := revoke("", false, "t4", "t9"); err != nil || ev == nil || !slices.Equal(got, []domain.SetupGrantKey{{Service: svc, Operation: op, TeamID: "t4"}}) {
		t.Errorf("revoke = %v, %v, %v", got, ev, err)
	}
	if got, ev, err := revoke("", false, "t4"); err != nil || ev != nil || len(got) != 0 {
		t.Errorf("revoke again = %v, %v, %v", got, ev, err)
	}
	want(false, "t5")
	want(true, "t4", "t5")
	if got, _, err := revoke("", true); err != nil || len(got) != 1 {
		t.Errorf("revoke all = %v, %v", got, err)
	}
	path(false)
	four := int64(4)
	if _, _, err := change("k6", true, &cutoff, &four, "", op); err != nil {
		t.Fatal(err)
	}
	if got, issued, err := issue("t4", cutoff, ""); err != nil || issued || got != domain.SetupGrantRevoked {
		t.Errorf("issue after the revocation = %v, %v, %v", got, issued, err)
	}

	// An issue and a disable or revocation at the same time never both win in a way
	// that leaves a grant nobody can see, and every team gets one grant at most.
	var wg sync.WaitGroup
	issued := make([]bool, 20)
	for i := range issued {
		wg.Go(func() {
			var err error
			if _, issued[i], err = issue(fmt.Sprintf("r%d", i/2), cutoff, ""); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Go(func() {
		if _, _, err := change("k7", false, nil, nil, "", op); err != nil {
			t.Error(err)
		}
	})
	var early []domain.SetupGrantKey
	wg.Go(func() {
		var err error
		if early, _, err = revoke("", true); err != nil {
			t.Error(err)
		}
	})
	wg.Wait()
	n := 0
	for _, ok := range issued {
		if ok {
			n++
		}
	}
	late, _, err := revoke("", true)
	if err != nil || len(early)+len(late) != n || n > 10 {
		t.Errorf("%d issued, %d and %d revoked, %v", n, len(early), len(late), err)
	}
	if _, more, err := issue("r99", cutoff, ""); err != nil || more {
		t.Errorf("issued after the disable: %v, %v", more, err)
	}
	state(domain.SetupGrantRuleDisabled, 6)
}
