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

// signInGuard refuses OIDC sign-ins under the name of an agent or service, and
// main-issuer sign-ins under a name of an additional issuer. Policy rules,
// gates and assignments match callers by name, so two callers with one name
// would share their rights.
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
	if id.Agent {
		return id, nil
	}
	for _, name := range []string{id.Username, id.Subject} {
		if g.names.isReserved(ctx, name) {
			log.Warn("sign-in refused: the name belongs to an agent or service", "name", name, "subject", id.Subject, "username", id.Username, "external", id.External)
			return flowauth.Identity{}, fmt.Errorf("%w: the name %q belongs to an agent or service; ask an administrator to rename your account", flowauth.ErrReservedName, name)
		}
	}
	return id, nil
}

// reservedNames knows the names of agents and services: the agents in Hive's
// principal directory, the configured services, and Flow's own bots and system
// actors. API keys do not count, since people hold keys under their own names.
//
// While Hive cannot be reached it uses the last list it got. Without one,
// people can still sign in, and the gap is logged.
type reservedNames struct {
	services []string

	mu        sync.Mutex
	dir       domain.PrincipalDirectory
	agents    []string
	fetchedAt time.Time     // of agents; zero without a list
	triedAt   time.Time     // of the last attempt's end
	startedAt time.Time     // of the running attempt
	pending   chan struct{} // closed when the running attempt ends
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
	return containsFold(r.currentAgents(ctx), name)
}

// agentsLoaded reports whether Hive's agent list has loaded at least once,
// asking for it (and waiting a little) when it is due.
func (r *reservedNames) agentsLoaded(ctx context.Context) bool {
	if r == nil {
		return false
	}
	r.currentAgents(ctx)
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

// currentAgents returns the agents' names, asking Hive in the background when
// the list is due and waiting for the answer only when there is no recent one.
func (r *reservedNames) currentAgents(ctx context.Context) []string {
	r.mu.Lock()
	if r.dir == nil {
		r.mu.Unlock()
		return nil
	}
	if r.pending == nil && time.Since(r.triedAt) >= reservedRefresh {
		r.pending, r.startedAt = make(chan struct{}), time.Now()
		go r.fetch(r.dir, r.pending)
	}
	agents, pending, wait := r.agents, r.pending, reservedWait-time.Since(r.startedAt)
	recent := !r.fetchedAt.IsZero() && time.Since(r.fetchedAt) < reservedMaxAge
	r.mu.Unlock()
	if pending == nil || recent {
		return agents
	}

	// Each attempt holds sign-ins up for reservedWait at most.
	timer := time.NewTimer(max(wait, 0))
	defer timer.Stop()
	select {
	case <-pending:
	case <-timer.C:
		log.Warn("hive principal directory is slow; sign-in continues with the last known agent names", "known", len(agents))
	case <-ctx.Done():
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.agents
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
			log.Warn("hive principal directory unavailable: people can sign in, but not checked against agent names", "err", err)
		} else {
			log.Warn("hive principal directory unavailable: checking sign-ins against the last known agent names", "err", err)
		}
		return
	}
	agents := []string{}
	for _, p := range list {
		if p.Kind != "" && p.Kind != "user" {
			agents = append(agents, p.Principal)
			if p.Username != "" {
				agents = append(agents, p.Username)
			}
		}
	}
	r.agents, r.fetchedAt = agents, r.triedAt
}
