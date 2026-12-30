// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"slices"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/charmbracelet/log"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/provisioning"
)

// WithMainIssuer sets the OIDC issuer whose subjects and usernames the policy
// names. Returns a for chaining.
func (a *AuthzService) WithMainIssuer(issuer string) *AuthzService {
	a.issuer = issuer
	return a
}

func delegationDenied() error {
	return provisioning.Errorf(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_DELEGATION_DENIED, "this call is not allowed for this person and team")
}

func directoryUnavailable(what string) error {
	return provisioning.Errorf(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_UNAVAILABLE, "the directory doesn't have the %s yet, try again", what)
}

// AuthorizeProvisioningActor checks that a person may set up projects now, and
// is a member of the team in Hive's directory. Refusals are *provisioning.Error.
func (a *AuthzService) AuthorizeProvisioningActor(ctx context.Context, issuer, subject, teamID string) error {
	_, err := a.provisioningActor(ctx, issuer, subject, teamID)
	return err
}

// provisioningActor is AuthorizeProvisioningActor, and returns the person as
// the policy sees them.
func (a *AuthzService) provisioningActor(ctx context.Context, issuer, subject, teamID string) (flowauth.Identity, error) {
	if !a.namesMainPerson(issuer, subject) || teamID == "" {
		return flowauth.Identity{}, delegationDenied()
	}
	team, err := a.directoryTeam(ctx, teamID)
	if err != nil {
		return flowauth.Identity{}, err
	}
	return a.memberOf(ctx, team, issuer, subject)
}

// namesMainPerson reports whether the policy can name the person. It names people
// of the main issuer: the same subject from another one is somebody else.
func (a *AuthzService) namesMainPerson(issuer, subject string) bool {
	return a != nil && issuer != "" && issuer != flowauth.AgentIssuer && subject != "" && issuer == a.issuer && !a.isExternalName(subject)
}

// memberOf returns the person if they are a member of team and may set up projects
// now. Groups of their sign-in token are unknown here: only groups of the policy
// count.
func (a *AuthzService) memberOf(ctx context.Context, team *domain.DirectoryTeam, issuer, subject string) (flowauth.Identity, error) {
	none := flowauth.Identity{}
	i := slices.IndexFunc(team.Members, func(m domain.DirectoryMember) bool {
		return m.Kind == "user" && m.Principal == subject
	})
	if i < 0 {
		return none, delegationDenied()
	}
	id := flowauth.Identity{Issuer: issuer, Subject: subject, Username: team.Members[i].Username}
	if a.isExternalName(id.Username) {
		return none, delegationDenied()
	}
	if pol := a.current(); pol != nil && !a.allows(a.policyFor(ctx, pol, id), id, policy.CapProjectProvision, policy.ProjectRef{}, policy.ProjectRef{}) {
		return none, delegationDenied()
	}
	return id, nil
}

// readDirectory reads Hive's team directory, with the proof of its history if the
// source has one. a.teams must be set.
func (a *AuthzService) readDirectory(ctx context.Context, fresh bool) (*domain.DirectorySnapshot, error) {
	if h, ok := a.teams.(domain.TeamHistory); ok {
		return h.ReadDirectory(ctx, fresh)
	}
	teams, err := a.teams.ListTeams(ctx)
	if err != nil {
		return nil, err
	}
	return &domain.DirectorySnapshot{Teams: teams}, nil
}

func (a *AuthzService) readCheckpoint(ctx context.Context, seq uint64) (*domain.TeamCheckpoint, error) {
	h, ok := a.teams.(domain.TeamHistory)
	if !ok {
		return nil, errors.New("the team directory has no history")
	}
	return h.ReadTeamCheckpoint(ctx, seq)
}

func directoryUnreadable(err error) error {
	log.Warn("provisioning call refused: hive's team directory can't be read", "err", err)
	return provisioning.Errorf(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_UNAVAILABLE, "the team directory can't be read now, try again")
}

// directoryTeam returns a team by its ID. A team that is missing is looked up
// once more, since it may be new.
func (a *AuthzService) directoryTeam(ctx context.Context, teamID string) (*domain.DirectoryTeam, error) {
	teams, err := a.findInDirectory(ctx, func(t domain.DirectoryTeam) bool { return t.ID == teamID })
	if err != nil {
		return nil, err
	}
	if teams == nil {
		return nil, directoryUnavailable("team")
	}
	return teams, nil
}

// findInDirectory returns the first team that match accepts, or nil if there is
// none after reading the directory a second time.
func (a *AuthzService) findInDirectory(ctx context.Context, match func(domain.DirectoryTeam) bool) (*domain.DirectoryTeam, error) {
	if a.teams == nil {
		return nil, delegationDenied()
	}
	for range 2 {
		teams, err := a.teams.ListTeams(ctx)
		if err != nil {
			return nil, directoryUnreadable(err)
		}
		if i := slices.IndexFunc(teams, match); i >= 0 {
			return &teams[i], nil
		}
	}
	return nil, nil
}
