// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/charmbracelet/log"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// This file has the holds and releases that a service asks for on behalf of a
// person (POST /v1/delegated/holds and friends). The service needs its own right
// to delegate the operation on the exact target, and the person, named by
// verified issuer and subject, their own right to do it. Both are checked on
// every request, also on one that is sent again.

// fortAgentsIssuer stands for the agents of a fort, which are never people.
const fortAgentsIssuer = "urn:workfort:hive:agents"

// CreateDelegated holds a target for a person. created is false when the
// target's open hold is returned, unchanged, instead.
func (c *HoldControl) CreateDelegated(ctx context.Context, req *flowv1.CreateDelegatedHoldRequest) (*flowv1.Hold, bool, error) {
	service, err := c.delegateService(ctx)
	if err != nil {
		return nil, false, err
	}
	kind, tid := req.GetTargetKind(), req.GetTargetId()
	if err := domain.ValidateHoldTarget(kind, tid); err != nil {
		return nil, false, err
	}
	actor, err := c.delegated(ctx, service, policy.CapAgentControlDelegateHold, policy.CapAgentControlHold, kind, tid, req.GetActor())
	if err != nil {
		return nil, false, err
	}
	h, created, err := c.svc.CreateHold(ctx, workflow.CreateHoldInput{
		TargetKind: kind, TargetID: tid, Reason: req.GetReason(), Actor: actor, Delegate: holdActorOf(service, holdKindService),
	})
	if err != nil {
		return nil, false, err
	}
	return holdProto(h), created, nil
}

// ReleaseDelegated releases the hold with the ID of the path for a person. The
// target is the one of the stored hold.
func (c *HoldControl) ReleaseDelegated(ctx context.Context, id string, req *flowv1.ReleaseDelegatedHoldRequest) (*flowv1.Hold, error) {
	service, err := c.delegateService(ctx)
	if err != nil {
		return nil, err
	}
	if id == "" || req.GetHoldId() != id {
		return nil, fmt.Errorf("%w: hold_id must be the hold in the path", domain.ErrValidation)
	}
	if req.GetGeneration() == 0 {
		return nil, fmt.Errorf("%w: generation is required", domain.ErrValidation)
	}
	if err := checkDelegatedActor(req.GetActor()); err != nil {
		return nil, err
	}
	h, err := c.svc.GetHold(ctx, id)
	if err != nil {
		return nil, err
	}
	actor, err := c.delegated(ctx, service, policy.CapAgentControlDelegateRelease, policy.CapAgentControlRelease, h.TargetKind, h.TargetID, req.GetActor())
	if err != nil {
		return nil, err
	}
	released, err := c.svc.ReleaseHold(ctx, h.ID, req.GetGeneration(), actor, holdActorOf(service, holdKindService))
	if err != nil {
		return nil, err
	}
	return holdProto(released), nil
}

// delegateService returns the caller if they are a configured service
// (--service-principals) that proved its exact name with a client certificate
// or with a key that is bound to it. The name alone, a certificate alone or an
// OIDC token (whose names an identity provider lets people or agents choose) is
// not enough, and no agent, worker or bot is ever a service.
func (c *HoldControl) delegateService(ctx context.Context) (flowauth.Identity, error) {
	id, ok := flowauth.IdentityFromContext(ctx)
	name := id.Subject
	if !ok || name == "" || id.Username != name || id.Agent || id.External || id.RestrictedScope != "" ||
		id.AuthMethod != "mtls" && id.AuthMethod != "key" ||
		c.names == nil || !slices.Contains(c.names.services, name) || !c.authz.PolicyActive() {
		return id, errHoldForbidden
	}
	if !c.names.agentsLoaded(ctx) {
		return id, errHoldCallerUnknown
	}
	if c.names.isAgent(ctx, name) || c.runsWorkers(ctx, name) {
		return id, errHoldForbidden
	}
	return id, nil
}

func checkDelegatedActor(actor *flowv1.DelegatedHoldActor) error {
	if strings.TrimSpace(actor.GetActorIssuer()) == "" || strings.TrimSpace(actor.GetActorSubject()) == "" {
		return fmt.Errorf("%w: actor.actor_issuer and actor.actor_subject are required", domain.ErrValidation)
	}
	return nil
}

// delegated checks that service may delegate an operation on a target
// (delegate) and that the person of ref may do it (capability), and returns the
// person as the hold records them.
func (c *HoldControl) delegated(ctx context.Context, service flowauth.Identity, delegate, capability, kind, targetID string, ref *flowv1.DelegatedHoldActor) (domain.HoldActor, error) {
	none := domain.HoldActor{}
	if err := checkDelegatedActor(ref); err != nil {
		return none, err
	}
	target, err := c.exactTarget(ctx, kind, targetID)
	if err != nil {
		return none, err
	}
	// Not Authorize: a bootstrap admin or a member of a group is no delegate.
	if !c.authz.current().Can(service.Subject, "", nil, delegate, target, policy.ProjectRef{}) {
		return none, errHoldForbidden
	}
	person, err := c.authz.delegatedPerson(ctx, ref.GetActorIssuer(), ref.GetActorSubject())
	if err != nil {
		return none, err
	}
	for _, name := range []string{person.Subject, person.Username, ref.GetActorSubject()} {
		if c.reserved(ctx, name) || kind == domain.HoldTargetAgent && strings.EqualFold(name, targetID) {
			return none, errHoldForbidden
		}
	}
	if err := c.authorize(flowauth.ContextWithIdentity(ctx, person), capability, target); err != nil {
		return none, err
	}
	return domain.HoldActor{
		ID: person.Subject, Username: person.Username, Kind: holdKindUser, Subject: ref.GetActorSubject(), Issuer: ref.GetActorIssuer(),
	}, nil
}

// exactTarget is holdTarget that refuses a target which is not exactly one: a
// worker whose work item has no project now, or an agent ID that is not the one
// of a single agent in Hive's directory.
func (c *HoldControl) exactTarget(ctx context.Context, kind, id string) (policy.ProjectRef, error) {
	target := c.authz.holdTarget(ctx, kind, id)
	if kind == domain.HoldTargetWorker {
		if !domain.LooksLikeProjectID(target.ID) {
			return target, errHoldForbidden
		}
		return target, nil
	}
	list, err := c.authz.directory(ctx)
	if err != nil {
		return target, err
	}
	found := 0
	for _, p := range list {
		switch {
		case p.Principal == id && strings.EqualFold(p.Kind, "agent"):
			found++
		case strings.EqualFold(p.Principal, id), strings.EqualFold(p.Username, id):
			return target, errHoldForbidden // also the name of someone else
		}
	}
	if found != 1 {
		return target, errHoldForbidden
	}
	return target, nil
}

// directory returns Hive's principals. Without them nobody can be told apart,
// so the caller has to try again.
func (a *AuthzService) directory(ctx context.Context) ([]domain.Principal, error) {
	if a.principals == nil {
		return nil, errHoldForbidden
	}
	list, err := a.principals.ListPrincipals(ctx)
	if err != nil {
		log.Warn("delegated hold refused: hive's directory can't be read", "err", err)
		return nil, errHoldCallerUnknown
	}
	return list, nil
}

// delegatedPerson returns the one person with a subject at a trusted issuer, as
// the policy sees them. Both are compared exactly, and a subject is never looked
// up without its issuer.
//
// A person of the main issuer has to be in Hive's directory. One of an
// additional issuer has their names in its namespace, as when they sign in, and
// has to be in the directory or named in the policy by that subject: a rule for
// everyone or for a prefix doesn't tell that they exist. Groups of a sign-in
// token are unknown here: only groups of the policy count.
func (a *AuthzService) delegatedPerson(ctx context.Context, issuer, subject string) (flowauth.Identity, error) {
	none := flowauth.Identity{}
	if issuer == "" || subject == "" || issuer == fortAgentsIssuer {
		return none, errHoldForbidden
	}
	id := flowauth.Identity{Issuer: issuer, Subject: subject}
	ns, external := a.externalIssuers[issuer]
	switch {
	case external:
		id.Subject, id.External = ns.SubjectPrefix+subject, true
	case issuer != a.issuer || a.isExternalName(subject):
		return none, errHoldForbidden
	}
	list, err := a.directory(ctx)
	if err != nil {
		return none, err
	}
	known := false
	for _, p := range list {
		if p.Principal != id.Subject {
			continue
		}
		if known || !strings.EqualFold(p.Kind, "user") || !p.Enabled {
			return none, errHoldForbidden
		}
		known, id.Username = true, p.Username
	}
	if external {
		if !known && !a.current().NamesExactly(id.Subject) {
			return none, errHoldForbidden
		}
		if !strings.HasPrefix(id.Username, ns.UsernamePrefix) {
			id.Username = "" // not a name that this person can have here
		}
	} else if !known || a.isExternalName(id.Username) {
		return none, errHoldForbidden
	}
	// Rules match names, so nobody else may have one of theirs.
	for _, p := range list {
		if p.Principal == id.Subject {
			continue
		}
		for _, name := range []string{id.Subject, id.Username} {
			if name != "" && (strings.EqualFold(p.Principal, name) || strings.EqualFold(p.Username, name)) {
				return none, errHoldForbidden
			}
		}
	}
	return id, nil
}
