// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// teamLookupTimeout bounds one question to Hive's team directory. A start waits
// for it to record its run's team, and when a credential share has no owner record.
const teamLookupTimeout = 5 * time.Second

// shareGrant is the credential share of a routing candidate for an instance's
// workers. Without a share the worker gets none.
type shareGrant struct {
	share string
	// implicit: the implicit team rule allows it.
	implicit bool
	// refused is why the workers may not use the share, or nil.
	refused error
	// reason is why the implicit team rule did not allow a refused share, or ""
	// if it did not apply.
	reason string
}

// grantShare finds the credential share of a candidate and decides whether the
// instance's workers may use it. An error means that the candidate cannot be
// used at all.
//
// A share that Flow's settings name (configuredShare) and that has an owner
// record, or needs none, is mounted as those settings say. Only if the account
// has no record does the implicit team rule count: exactly the share that Hive
// names for the candidate is allowed, if the routing agent is a member of the
// team that owns the instance's project.
func (s *Service) grantShare(ctx context.Context, cfg runtimeInstanceConfig, resources *domain.WorkerResources, team *teamRule, c domain.RoutingCandidate) (shareGrant, error) {
	configured, err := s.configuredShare(cfg, c)
	named := profileShare(c)
	own, mapped := s.mappedShare(cfg, c)
	switch {
	case mapped && own == "": // no share, whatever Hive names
		return shareGrant{}, nil
	case resources == nil || resources.Unlimited():
		return shareGrant{share: configured}, err
	case err != nil && named == "":
		return shareGrant{}, err
	}
	grant := shareGrant{share: configured}
	if err == nil && configured != "" {
		if grant.refused = resources.CheckShare(configured); grant.refused == nil {
			return grant, nil
		}
	}
	if named == "" || resources.RecordsAccount(named) || (err == nil && configured != "" && resources.RecordsShare(configured)) {
		return grant, err
	}

	if !domain.ValidCredentialShare(named) {
		return shareGrant{}, fmt.Errorf("Hive's credential_share %q does not name an account's share: %w", truncate(named, 140), domain.ErrValidation)
	}
	if named == s.workers.defaults.AuthParentShare {
		return shareGrant{}, fmt.Errorf("its credential share is the whole parent share %q: %w", named, domain.ErrValidation)
	}
	if err := team.check(ctx); err != nil {
		return shareGrant{share: named, reason: err.Error(),
			refused: fmt.Errorf("share %q has no owner, and the Hive profile does not allow it: %w: %w", named, err, domain.ErrPermissionDenied)}, nil
	}
	return shareGrant{share: named, implicit: true}, nil
}

// teamRule answers for one start or report whether an agent is a member of the
// Hive team that owns an instance's project. It asks Hive at most once, when it
// is needed, and must not be kept for another start: a removed member loses the
// shares with the next one.
type teamRule struct {
	s       *Service
	inst    *domain.WorkflowInstance
	agentID string
	asked   bool
	err     error
}

// newTeamRule returns the rule for the agent with Hive's ID agentID.
func (s *Service) newTeamRule(inst *domain.WorkflowInstance, agentID string) *teamRule {
	return &teamRule{s: s, inst: inst, agentID: agentID}
}

// check returns why the rule does not hold. Whatever cannot be found out counts
// as that.
func (t *teamRule) check(ctx context.Context) error {
	if !t.asked {
		t.asked, t.err = true, t.ask(ctx)
	}
	return t.err
}

func (t *teamRule) ask(ctx context.Context) error {
	if t.agentID == "" {
		return errors.New("Hive did not say which agent the profile belongs to")
	}
	if t.inst.ProjectID == "" {
		return errors.New("the instance has no project")
	}
	r := t.s.workers.defaults.Routing
	if r == nil || r.Teams == nil {
		return errors.New("Hive's team directory is not configured")
	}
	project, err := t.s.store.GetProject(ctx, t.inst.ProjectID)
	if err != nil {
		return fmt.Errorf("the instance's project could not be read: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, teamLookupTimeout)
	defer cancel()
	teams, err := r.Teams.ListTeams(ctx)
	if err != nil {
		return fmt.Errorf("Hive's teams could not be read: %w", err)
	}
	team, err := owningTeam(teams, project)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(team.Members, func(m domain.DirectoryMember) bool { return m.Kind == "agent" && m.Principal == t.agentID }) {
		return fmt.Errorf("agent %q is not a member of team %q, which owns project %q", t.agentID, team.Slug, project.Name)
	}
	return nil
}

// owningTeam returns the Hive team that owns a Flow project: the one that owns
// the Hive project with the same ID. Several count as none. A name does not
// count, and neither does the instance's team_id, because whoever creates the
// instance chooses it freely.
func owningTeam(teams []domain.DirectoryTeam, project *domain.Project) (domain.DirectoryTeam, error) {
	var owners []domain.DirectoryTeam
	for _, t := range teams {
		if slices.ContainsFunc(t.Projects, func(p domain.DirectoryProject) bool { return p.ID != "" && p.ID == project.ID }) {
			owners = append(owners, t)
		}
	}
	switch len(owners) {
	case 0:
		return domain.DirectoryTeam{}, fmt.Errorf("project %q has no owning Hive team: none owns a Hive project with the ID %s", project.Name, project.ID)
	case 1:
		return owners[0], nil
	}
	return domain.DirectoryTeam{}, fmt.Errorf("project %q has no single owning Hive team: %d own a Hive project with the ID %s", project.Name, len(owners), project.ID)
}
