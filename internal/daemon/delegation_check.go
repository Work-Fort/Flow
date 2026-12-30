// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/charmbracelet/log"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
)

// authorize checks a delegated call in the order of "Deciding a delegated call" in
// workfort/common/v1/delegation_opt_in.proto. operation is that of the route, never
// one that the request names, and hiveProject may be empty.
func (g delegationGuard) authorize(ctx context.Context, service flowauth.Identity, operation string, c *commonv1.DelegatedExecutionContext, hiveProject string) error {
	a, teamID := g.authz, c.GetTeamId()
	// A caller without any grant for the operation is refused before Hive is asked,
	// so that it can't probe for teams.
	if !a.delegatesSomewhere(service, operation) {
		ok, err := g.store.HasSetupGrantPath(ctx, service.Subject, operation)
		if err != nil {
			return err
		}
		if !ok {
			return delegationDenied()
		}
	}
	if !policy.IsTeamID(teamID) {
		return delegationDenied()
	}

	// The person and the project are checked against Hive's directory of this
	// moment on every call, also when the grant needs no proof.
	reads := &directoryReads{authz: a, issuer: c.GetActorIssuer(), subject: c.GetActorSubject(), teamID: teamID, project: hiveProject}
	dir, err := reads.first(ctx)
	if err != nil {
		return err
	}
	if a.mayDelegateFor(service, operation, teamID) {
		return nil
	}
	key := domain.SetupGrantKey{Service: service.Subject, Operation: operation, TeamID: teamID}
	state, err := g.store.GetSetupGrantState(ctx, key)
	switch {
	case err != nil:
		return err
	case state == domain.SetupGrantActive:
		return nil
	case state != domain.SetupGrantNone:
		return delegationDenied()
	}
	return g.issueSetupGrant(ctx, key, c, reads, dir)
}

// issueSetupGrant issues the grant key if an opt-in rule covers the team, which dir
// has: "Issuing a grant" in delegation_opt_in.proto.
func (g delegationGuard) issueSetupGrant(ctx context.Context, key domain.SetupGrantKey, c *commonv1.DelegatedExecutionContext, reads *directoryReads, dir *domain.DirectorySnapshot) error {
	rule, err := g.store.GetSetupGrantRule(ctx, key.Service, key.Operation)
	if errors.Is(err, domain.ErrNotFound) || err == nil && rule.State != domain.SetupGrantRuleEnabled {
		return delegationDenied()
	}
	if err != nil {
		return err
	}
	var why domain.SetupGrantSuspension
	for attempt := 0; ; attempt++ {
		if attempt > 0 {
			if dir, err = reads.again(ctx); err != nil {
				return err
			}
		}
		if why = reads.rewritten(dir); why != 0 {
			break
		}
		var advanced bool
		if why, advanced, err = reads.prove(ctx, dir, rule.Cutoff); err != nil {
			return err
		}
		if !advanced {
			break
		}
		// Teams were created between the two reads, which is normal.
		if attempt > 0 {
			return directoryUnavailable("current team list")
		}
	}
	if why != 0 {
		log.Warn("setup grants suspended: hive's team history doesn't match the opt-in", "service", key.Service, "operation", key.Operation, "reason", why)
		if _, err := g.store.SuspendSetupGrantRule(context.WithoutCancel(ctx), domain.SetupGrantSuspend{
			Service: key.Service, Operation: key.Operation, Cutoff: rule.Cutoff, Reason: why, At: time.Now(),
			Audit: setupGrantEvent(domain.AuditEventSetupGrantsSuspended, "", map[string]any{
				"service_principal": key.Service, "operation": key.Operation, "reason": commonv1.SetupGrantSuspensionReason(why).String(),
				"opt_in_after_seq": rule.Cutoff.Seq, "directory_epoch": rule.Cutoff.Epoch, "team_id": key.TeamID,
			}),
		}); err != nil {
			return err
		}
		return delegationDenied()
	}
	state, _, err := g.store.IssueSetupGrant(ctx, domain.SetupGrantIssue{
		SetupGrantKey: key, Cutoff: rule.Cutoff, At: time.Now(),
		Audit: setupGrantEvent(domain.AuditEventSetupGrantIssued, c.GetActorSubject(), map[string]any{
			"service_principal": key.Service, "operation": key.Operation, "team_id": key.TeamID, "rule_revision": rule.Revision,
			"actor_issuer": c.GetActorIssuer(), "actor_subject": c.GetActorSubject(), "run_id": c.GetRunId(),
		}),
	})
	if err != nil {
		return err
	}
	if state != domain.SetupGrantActive {
		return delegationDenied()
	}
	return nil
}

// setupGrantEvent makes an audit event; agentID is the person it was done for or by.
func setupGrantEvent(event domain.AuditEventType, agentID string, payload map[string]any) *domain.AuditEvent {
	raw, err := json.Marshal(payload)
	if err != nil {
		log.Error("encode setup grant audit event", "event", event, "err", err)
	}
	return &domain.AuditEvent{Type: event, AgentID: agentID, Payload: raw}
}

// historyTip is the end of Hive's team history as one read saw it.
type historyTip struct {
	epoch     string
	watermark uint64
	digest    string
}

// changedTo says how a later tip shows that the history was changed, or 0. New
// teams are no change.
func (t historyTip) changedTo(later historyTip) domain.SetupGrantSuspension {
	switch {
	case later.epoch != t.epoch:
		return domain.SetupGrantEpochChanged
	case later.watermark < t.watermark:
		return domain.SetupGrantHistoryRegressed
	case later.watermark == t.watermark && later.digest != t.digest:
		return domain.SetupGrantHistoryMismatch
	}
	return 0
}

// directoryReads are the reads of Hive's directory for one delegated call.
type directoryReads struct {
	authz           *AuthzService
	issuer, subject string
	teamID, project string
	// seen are the tips that this call has read so far, oldest first.
	seen []historyTip
}

// first returns a directory that has the team and the project, after checking the
// person and the project. A missing one may be new, so that is read once more.
func (r *directoryReads) first(ctx context.Context) (*domain.DirectorySnapshot, error) {
	if !r.authz.namesMainPerson(r.issuer, r.subject) || r.authz.teams == nil {
		return nil, delegationDenied()
	}
	dir, err := r.again(ctx)
	if err == nil || !errors.Is(err, errNotInDirectory) {
		return dir, err
	}
	if dir != nil && dir.HasHistory() {
		r.seen = append(r.seen, tipOf(dir))
	}
	return r.again(ctx)
}

// errNotInDirectory marks an answer of Hive without the team or the project.
var errNotInDirectory = errors.New("not in the directory")

// again reads the directory and checks the person and the project against it. It
// returns the directory also with an error that is errNotInDirectory.
func (r *directoryReads) again(ctx context.Context) (*domain.DirectorySnapshot, error) {
	dir, err := r.authz.readDirectory(ctx, false)
	if err != nil {
		return nil, directoryUnreadable(err)
	}
	i := slices.IndexFunc(dir.Teams, func(t domain.DirectoryTeam) bool { return t.ID == r.teamID })
	if i < 0 {
		return dir, errors.Join(errNotInDirectory, directoryUnavailable("team"))
	}
	if r.project != "" {
		owner := slices.IndexFunc(dir.Teams, func(t domain.DirectoryTeam) bool {
			return slices.ContainsFunc(t.Projects, func(p domain.DirectoryProject) bool { return p.ID == r.project })
		})
		if owner < 0 {
			return dir, errors.Join(errNotInDirectory, directoryUnavailable("project"))
		}
		if dir.Teams[owner].ID != r.teamID {
			return nil, delegationDenied()
		}
	}
	if _, err := r.authz.memberOf(ctx, &dir.Teams[i], r.issuer, r.subject); err != nil {
		return nil, err
	}
	return dir, nil
}

func tipOf(dir *domain.DirectorySnapshot) historyTip {
	return historyTip{epoch: dir.Epoch, watermark: *dir.Watermark, digest: dir.Digest}
}

// rewritten compares dir with every tip that this call has read before.
func (r *directoryReads) rewritten(dir *domain.DirectorySnapshot) domain.SetupGrantSuspension {
	if !dir.HasHistory() {
		return 0 // prove refuses it
	}
	for _, tip := range r.seen {
		if why := tip.changedTo(tipOf(dir)); why != 0 {
			return why
		}
	}
	return 0
}

// prove checks that dir continues the history of cutoff and that the team was
// created after it. It returns why the rule must be suspended, or whether teams
// were created between reading dir and the checkpoint. An error suspends nothing.
func (r *directoryReads) prove(ctx context.Context, dir *domain.DirectorySnapshot, cutoff domain.SetupGrantCutoff) (why domain.SetupGrantSuspension, advanced bool, err error) {
	if !dir.HasHistory() || dir.Contradictory() {
		return 0, false, delegationDenied()
	}
	tip := tipOf(dir)
	switch {
	case tip.epoch != cutoff.Epoch:
		return domain.SetupGrantEpochChanged, false, nil
	case tip.watermark < cutoff.Seq:
		return domain.SetupGrantHistoryRegressed, false, nil
	}
	digest := ""
	boundary := slices.IndexFunc(dir.Teams, func(t domain.DirectoryTeam) bool { return cutoff.Seq > 0 && t.CreatedSeq == cutoff.Seq })
	switch {
	case tip.watermark == cutoff.Seq:
		digest = tip.digest
	case boundary >= 0:
		digest = dir.Teams[boundary].HistoryDigest
	default: // the team at the cutoff was deleted, or there was none yet
		point, err := r.authz.readCheckpoint(ctx, cutoff.Seq)
		if err != nil {
			return 0, false, directoryUnreadable(err)
		}
		if point.Epoch == "" || point.HistoryDigest == "" || point.TipDigest == "" || point.Seq != cutoff.Seq {
			return 0, false, delegationDenied()
		}
		now := historyTip{epoch: point.Epoch, watermark: point.Watermark, digest: point.TipDigest}
		if why := tip.changedTo(now); why != 0 {
			return why, false, nil
		}
		if point.HistoryDigest == cutoff.Digest && now.watermark > tip.watermark {
			r.seen = append(r.seen, tip, now)
			return 0, true, nil
		}
		digest = point.HistoryDigest
	}
	switch {
	case digest == "":
		return 0, false, delegationDenied()
	case digest != cutoff.Digest:
		return domain.SetupGrantHistoryMismatch, false, nil
	}
	i := slices.IndexFunc(dir.Teams, func(t domain.DirectoryTeam) bool { return t.ID == r.teamID })
	if i < 0 || dir.Teams[i].HistoryDigest == "" || dir.Teams[i].CreatedSeq <= cutoff.Seq {
		return 0, false, delegationDenied()
	}
	return 0, false, nil
}
