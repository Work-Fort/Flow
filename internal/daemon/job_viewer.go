// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"fmt"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
)

// jobViewer returns the caller as Nexus is told who reads a job. Only the
// credential that Flow verified counts: a person is their OIDC token, an agent
// its client certificate or the key made for it. Nexus isn't told of a
// credential's restrictions, so one that has any is refused, as is everybody
// else, without a call to Nexus.
func (a *AuthzService) jobViewer(ctx context.Context) (domain.JobViewer, error) {
	none := domain.JobViewer{}
	id, ok := flowauth.IdentityFromContext(ctx)
	if !ok {
		return none, fmt.Errorf("%w: sign in to read a job's details", domain.ErrPermissionDenied)
	}
	if id.External {
		return none, fmt.Errorf("%w: outside accounts can't read a job's details", domain.ErrPermissionDenied)
	}
	if err := checkCredentialScope(id); err != nil {
		return none, err
	}
	if person, err := signedInPerson(ctx); err == nil {
		return domain.JobViewer{Issuer: person.Issuer, Subject: person.Subject}, nil
	}
	if !hasAgentCredential(id) {
		return none, fmt.Errorf("%w: only a person who is signed in directly, or an agent with its certificate or a key made for it, can read a job's details", domain.ErrMissingRight)
	}
	if id.AuthMethod == "key" && id.Project != "" {
		return none, fmt.Errorf("%w: a key for one project can't read a job's details", domain.ErrCredentialRestricted)
	}
	agent, err := a.isHiveAgent(ctx, id.Subject)
	if err != nil {
		return none, fmt.Errorf("%w: Hive can't say now whether the caller is an agent; try again", domain.ErrRuntimeUnavailable)
	}
	if !agent {
		return none, fmt.Errorf("%w: Hive has no agent with the ID of this credential", domain.ErrMissingRight)
	}
	return domain.JobViewer{Agent: true, Issuer: flowauth.AgentIssuer, Subject: id.Subject}, nil
}
