// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/log"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
)

const (
	// reservedRefresh is how old the list of agents may be before a sign-in
	// asks for a new one, and how long to wait after a failed attempt.
	reservedRefresh = 30 * time.Second
	// reservedMaxAge is the age from which a sign-in waits for the new list.
	reservedMaxAge = 5 * time.Minute
	// reservedWait limits that wait: an unreachable Hive must not lock people
	// out.
	reservedWait         = 2 * time.Second
	reservedFetchTimeout = 10 * time.Second
)

// signInGuard refuses OIDC sign-ins under the name of an agent, a service or
// another person, and main-issuer sign-ins under a name of an additional issuer.
// Policy rules, gates and assignments match callers by name, so two callers with
// one name would share their rights.
type signInGuard struct {
	next  flowauth.Validator
	names *reservedNames
	// external are the namespaces of the additional issuers.
	external []flowauth.Namespace
}

// Validate implements flowauth.Validator.
func (g *signInGuard) Validate(ctx context.Context, token string) (flowauth.Identity, error) {
	id, err := g.next.Validate(ctx, token)
	if err != nil {
		return id, err
	}
	// Also for agents: a mark in the token does not free an outside name.
	if !id.External {
		for _, name := range []string{id.Username, id.Subject} {
			if ownedName(g.external, name) {
				log.Warn("sign-in refused: the name is reserved for another sign-in issuer", "name", name, "subject", id.Subject, "username", id.Username, "agent", id.Agent)
				return flowauth.Identity{}, fmt.Errorf("%w: the name %q is reserved for people of another sign-in issuer; ask an administrator to rename your account", flowauth.ErrReservedName, name)
			}
		}
	}
	marked := id.External && ownUsername(g.external, id.Subject, id.Username)
	if id.External && !marked && ownedName(g.external, id.Username) {
		log.Warn("sign-in refused: the username looks like a name of another person of an additional issuer", "subject", id.Subject, "username", id.Username)
		return flowauth.Identity{}, fmt.Errorf("%w: the name %q is reserved for someone else; ask an administrator to rename your account", flowauth.ErrReservedName, id.Username)
	}
	if other, taken := g.names.takenBy(ctx, id, g.external); taken {
		log.Warn("sign-in refused: the username belongs to another person", "subject", id.Subject, "username", id.Username, "other", other, "external", id.External)
		return flowauth.Identity{}, fmt.Errorf("%w: the name %q belongs to another person; ask an administrator to rename your account", flowauth.ErrReservedName, id.Username)
	}
	if id.Agent {
		return id, nil
	}
	for _, name := range []string{id.Username, id.Subject} {
		if g.names.isReserved(ctx, name) {
			log.Warn("sign-in refused: the name belongs to an agent or service", "name", name, "subject", id.Subject, "username", id.Username, "external", id.External)
			return flowauth.Identity{}, fmt.Errorf("%w: the name %q belongs to an agent or service; ask an administrator to rename your account", flowauth.ErrReservedName, name)
		}
	}
	if id.External && !marked && !g.names.agentsLoaded(ctx) {
		// Nothing tells yet whether the username is someone else's.
		id.Username = ""
	}
	return id, nil
}

// reservedNames knows the names of people, agents and services: those in Hive's
// principal directory, the configured services, and Flow's own bots and system
// actors. API keys do not count, since people hold keys under their own names.
//
// While Hive cannot be reached it uses the last list it got. Without one,
// people can still sign in, and the gap is logged.
type reservedNames struct {
	services []string

	mu        sync.Mutex
	dir       domain.PrincipalDirectory
	known     knownNames
	fetchedAt time.Time     // of known; zero without a list
	triedAt   time.Time     // of the last attempt's end
	startedAt time.Time     // of the running attempt
	pending   chan struct{} // closed when the running attempt ends
}

// knownNames are the principals of one answer of Hive.
type knownNames struct {
	agents []string // IDs and usernames
	users  []domain.Principal
}

func newReservedNames(services []string) *reservedNames {
	return &reservedNames{services: services}
}

// setDirectory sets Hive's directory (nil without Hive).
func (r *reservedNames) setDirectory(dir domain.PrincipalDirectory) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dir = dir
}

func (r *reservedNames) isReserved(ctx context.Context, name string) bool {
	if name = strings.TrimSpace(name); name == "" {
		return false
	}
	if strings.HasPrefix(name, "bot_") || strings.HasPrefix(name, "system:") {
		return true
	}
	// Assignments and directory aliases ignore case, so this does too.
	return containsFold(r.services, name) || r.isAgent(ctx, name)
}

// isAgent reports whether name is an agent of Hive's directory.
func (r *reservedNames) isAgent(ctx context.Context, name string) bool {
	return containsFold(r.current(ctx).agents, name)
}

// takenBy returns the subject of another person of Hive's directory who has id's
// username as their username or subject, ignoring case. The mark of an agent in
// a token does not free the name of an external person.
func (r *reservedNames) takenBy(ctx context.Context, id flowauth.Identity, external []flowauth.Namespace) (string, bool) {
	name := strings.TrimSpace(id.Username)
	if name == "" {
		return "", false
	}
	for _, p := range r.current(ctx).users {
		if p.Principal == id.Subject || id.Agent && !ownedName(external, p.Principal) {
			continue
		}
		if containsFold([]string{p.Username, p.Principal}, name) {
			return p.Principal, true
		}
	}
	return "", false
}

// agentsLoaded reports whether Hive's list has loaded at least once,
// asking for it (and waiting a little) when it is due.
func (r *reservedNames) agentsLoaded(ctx context.Context) bool {
	if r == nil {
		return false
	}
	r.current(ctx)
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.fetchedAt.IsZero()
}

func containsFold(list []string, name string) bool {
	for _, s := range list {
		if strings.EqualFold(strings.TrimSpace(s), name) {
			return true
		}
	}
	return false
}

// current returns the known names, asking Hive in the background when
// the list is due and waiting for the answer only when there is no recent one.
func (r *reservedNames) current(ctx context.Context) knownNames {
	r.mu.Lock()
	if r.dir == nil {
		r.mu.Unlock()
		return knownNames{}
	}
	if r.pending == nil && time.Since(r.triedAt) >= reservedRefresh {
		r.pending, r.startedAt = make(chan struct{}), time.Now()
		go r.fetch(r.dir, r.pending)
	}
	known, pending, wait := r.known, r.pending, reservedWait-time.Since(r.startedAt)
	recent := !r.fetchedAt.IsZero() && time.Since(r.fetchedAt) < reservedMaxAge
	r.mu.Unlock()
	if pending == nil || recent {
		return known
	}

	// Each attempt holds sign-ins up for reservedWait at most.
	timer := time.NewTimer(max(wait, 0))
	defer timer.Stop()
	select {
	case <-pending:
	case <-timer.C:
		log.Warn("hive principal directory is slow; sign-in continues with the last known names", "agents", len(known.agents), "people", len(known.users))
	case <-ctx.Done():
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.known
}

func (r *reservedNames) fetch(dir domain.PrincipalDirectory, done chan struct{}) {
	ctx, cancel := context.WithTimeout(context.Background(), reservedFetchTimeout)
	defer cancel()
	list, err := dir.ListPrincipals(ctx)

	r.mu.Lock()
	defer r.mu.Unlock()
	defer close(done)
	r.pending, r.triedAt = nil, time.Now()
	if err != nil {
		if r.fetchedAt.IsZero() {
			log.Warn("hive principal directory unavailable: people can sign in, but not checked against the names of others", "err", err)
		} else {
			log.Warn("hive principal directory unavailable: checking sign-ins against the last known names", "err", err)
		}
		return
	}
	known := knownNames{}
	for _, p := range list {
		if p.Kind == "" || strings.EqualFold(p.Kind, "user") {
			known.users = append(known.users, p)
			continue
		}
		known.agents = append(known.agents, p.Principal)
		if p.Username != "" {
			known.agents = append(known.agents, p.Username)
		}
	}
	r.known, r.fetchedAt = known, r.triedAt
}
