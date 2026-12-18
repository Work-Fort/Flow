// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Quota-aware routing picks, for each worker start, one of the accounts/models
// (candidates) Hive allows for the item's agent, asks Allot which of them has
// quota to spare, and starts the worker with that candidate's dispatch profile
// and credential. Flow knows nothing about policy, tiers or quota: Hive filters
// and orders the candidates, Allot chooses. A worker whose account runs out
// (exit WorkerExitLimitReached) is started again on the next candidate in the
// same workspace.

// Worker env set from the chosen candidate (Adjutant v0.54.0).
const (
	envDispatchProfile = "ADJUTANT_DISPATCH_PROFILE_JSON"
	envAllotAccount    = "ALLOT_ACCOUNT"
	envACPMode         = "ADJUTANT_ACP_MODE"
)

// WorkerStateWaitingBudget is the WorkerInfo state of a work item whose worker
// waits until a routing candidate has quota again.
const WorkerStateWaitingBudget = "waiting_for_budget"

// maxRoutingFailovers bounds how many candidates in a row one item may use up
// before it waits for a quota reset instead of moving on at once.
const maxRoutingFailovers = 8

// budgetRetryFallback is the wait for quota when Allot does not say when it
// returns (or names a time that has passed).
const budgetRetryFallback = 15 * time.Minute

// RoutingDefaults enables quota-aware routing of worker starts.
type RoutingDefaults struct {
	// Resolver resolves an agent's candidates (Hive). Routing is off without it.
	Resolver domain.CandidateResolver
	// Selector picks a candidate with quota (Allot). Without it, or when it
	// fails, Flow takes Hive's first candidate ("fail open").
	Selector domain.QuotaSelector
}

// budgetWaitError means no candidate may be used now; the start waits until
// resetsAt (or budgetRetryFallback when that is unknown).
type budgetWaitError struct {
	reason   string
	resetsAt time.Time
}

func (e *budgetWaitError) Error() string { return e.reason }

// retryAt is when to look for quota again.
func (e *budgetWaitError) retryAt(now time.Time) time.Time {
	if e.resetsAt.After(now) {
		return e.resetsAt.UTC()
	}
	return now.Add(budgetRetryFallback).UTC()
}

// routingAgent names the Hive agent whose candidates an item's worker routes
// over, or "" when routing is off for it: no resolver, the instance's
// "routing": false, local agent providers, or no agent and no repository.
//
// The agent is, in order: the instance's routing_agent; its worker_identity
// when that lists exactly one name (instances that share one worker identity
// across repositories); otherwise <repo>-dev.
func (s *Service) routingAgent(cfg runtimeInstanceConfig, inst *domain.WorkflowInstance, item *domain.WorkItem) string {
	if s.workers == nil {
		return ""
	}
	r := s.workers.defaults.Routing
	if r == nil || r.Resolver == nil || (cfg.Routing != nil && !*cfg.Routing) || s.workersNeedProvider() {
		return ""
	}
	if a := strings.TrimSpace(cfg.RoutingAgent); a != "" {
		return a
	}
	if len(cfg.WorkerIdentity) == 1 {
		if a := strings.TrimSpace(cfg.WorkerIdentity[0]); a != "" {
			return a
		}
	}
	if repo := workerRepo(cfg, inst, item); repo != "" {
		return repo + "-dev"
	}
	return ""
}

// routeSpec chooses the candidate a worker starts on and applies it to spec.
// Without routing spec is returned as it is. A *budgetWaitError means the
// start has to wait for quota; an error wrapping ErrRuntimeUnavailable that
// Hive could not be asked.
func (s *Service) routeSpec(ctx context.Context, spec domain.WorkerSpec) (domain.WorkerSpec, error) {
	item, inst, _, cfg, _, err := s.itemWorkerContext(ctx, spec.WorkItemID)
	if err != nil {
		return spec, err
	}
	agent := s.routingAgent(cfg, inst, item)
	if agent == "" {
		return spec, nil
	}
	r := s.workers.defaults.Routing
	_, model, _ := itemAgentOverride(item.Fields)
	model = cmp.Or(model, strings.TrimSpace(cfg.AgentModel))
	set, err := r.Resolver.ResolveCandidates(ctx, domain.CandidateRequest{Agent: agent, Model: model})
	if errors.Is(err, domain.ErrNotFound) {
		log.Warn("routing: Hive does not know the agent; the worker starts without routing", "work_item", item.ID, "agent", agent, "err", err)
		return spec, nil
	}
	if err != nil {
		return spec, fmt.Errorf("resolve routing candidates of agent %q: %w", agent, err)
	}
	if len(set.Candidates) == 0 {
		return spec, fmt.Errorf("%w: Hive allows no routing candidate for agent %q", domain.ErrValidation, agent)
	}

	resources := s.workers.defaults.Resources
	var usable []domain.RoutingCandidate
	for _, c := range set.Candidates {
		if slices.Contains(spec.ExcludedCandidates, c.ID) {
			continue
		}
		if share := s.candidateShare(cfg, c); share != "" && resources != nil {
			if err := resources.CheckShare(spec.ProjectID, share); err != nil {
				log.Warn("routing: candidate skipped; its credential share may not be used by the project", "work_item", item.ID, "candidate", c.ID, "err", err)
				continue
			}
		}
		usable = append(usable, c)
	}
	if len(usable) == 0 {
		if len(spec.ExcludedCandidates) > 0 {
			return spec, &budgetWaitError{reason: fmt.Sprintf("every routing candidate of agent %q has used up its quota", agent)}
		}
		return spec, fmt.Errorf("%w: no routing candidate of agent %q may be used by project %q", domain.ErrPermissionDenied, agent, spec.ProjectID)
	}

	winner := usable[0]
	route := domain.WorkerRouting{Strategy: set.Strategy, Verdict: domain.VerdictFailOpen}
	if r.Selector == nil {
		route.Reason = "allot is not configured"
	} else {
		priority := cmp.Or(item.Priority, domain.PriorityNormal)
		sel, err := r.Selector.Select(ctx, domain.QuotaSelectRequest{
			Project: s.projectName(ctx, inst), Priority: string(priority),
			Strategy: set.Strategy, AvoidColdStart: set.AvoidColdStart, Candidates: usable,
		})
		switch {
		case err != nil:
			// Quota tracking must not stop the work: take Hive's order.
			log.Warn("routing: Allot unavailable; taking Hive's first candidate", "work_item", item.ID, "err", err)
			route.Reason = "allot unavailable: " + err.Error()
		case !sel.Allow || sel.Selected == "":
			return spec, &budgetWaitError{reason: "no model quota left: " + cmp.Or(sel.Reason, "allot allows no candidate now"), resetsAt: sel.ResetsAt}
		default:
			i := slices.IndexFunc(usable, func(c domain.RoutingCandidate) bool { return c.ID == sel.Selected })
			if i < 0 {
				log.Warn("routing: Allot chose an unknown candidate; taking Hive's first", "work_item", item.ID, "selected", sel.Selected)
				route.Reason = fmt.Sprintf("allot selected unknown candidate %q", sel.Selected)
				break
			}
			winner = usable[i]
			route.Verdict, route.Reason, route.Fresh, route.Stale = sel.Verdict, sel.Reason, sel.Fresh, sel.Stale
		}
	}
	route.CandidateID, route.Tier = winner.ID, winner.Tier
	route.Provider, route.Account, route.Group = winner.Allot.Provider, winner.Allot.Account, winner.Allot.Group
	route.Model, route.Runtime = winner.Profile.Model, winner.Profile.Runtime
	return s.applyCandidate(spec, cfg, set.Candidates, winner, route), nil
}

// candidateShare is the host share that holds a candidate's credential: the
// instance's credential_source_shares entry for its credential_ref, else the
// daemon's --nexus-credential-source-shares entry, or else for an auth_share
// candidate the credential_ref itself. An entry of "" means no share; so does
// the result "".
func (s *Service) candidateShare(cfg runtimeInstanceConfig, c domain.RoutingCandidate) string {
	ref := strings.TrimSpace(c.Profile.CredentialRef)
	if ref == "" {
		return ""
	}
	if share, ok := cfg.CredentialSourceShares[ref]; ok {
		return strings.TrimSpace(share)
	}
	if s.workers != nil {
		if share, ok := s.workers.defaults.CredentialSourceShares[ref]; ok {
			return strings.TrimSpace(share)
		}
	}
	if c.CredentialSource == domain.CredentialSourceAuthShare {
		return ref
	}
	return ""
}

// applyCandidate makes spec start on winner: its dispatch profile and Allot
// account in the env, its runtime's image, and only its credential share. all
// are every candidate Hive returned; their credential shares are not mounted
// for another winner.
func (s *Service) applyCandidate(spec domain.WorkerSpec, cfg runtimeInstanceConfig, all []domain.RoutingCandidate, winner domain.RoutingCandidate, route domain.WorkerRouting) domain.WorkerSpec {
	env := maps.Clone(spec.Env)
	if env == nil {
		env = map[string]string{}
	}
	delete(env, envACPMode)
	profile := winner.ProfileJSON
	if len(profile) == 0 {
		profile, _ = json.Marshal(winner.Profile)
	}
	env[envDispatchProfile] = string(profile)
	if acct := strings.TrimSpace(winner.Allot.Account); acct != "" {
		env[envAllotAccount] = acct
	} else {
		delete(env, envAllotAccount)
	}
	spec.Env = env

	if rt := strings.TrimSpace(winner.Profile.Runtime); rt != "" {
		if img := strings.TrimSpace(cmp.Or(cfg.ImageByRuntime[rt], s.workers.defaults.ImageByRuntime[rt])); img != "" {
			spec.Image = img
		}
	}

	credential := map[string]bool{}
	for _, c := range all {
		if share := s.candidateShare(cfg, c); share != "" {
			credential[share] = true
		}
	}
	// Base shares: the instance's routing_shares, else the daemon's
	// --nexus-routing-shares, else the worker's usual shares.
	base := spec.Shares
	switch {
	case cfg.RoutingShares != nil:
		base = cfg.RoutingShares
	case s.workers.defaults.RoutingShares != nil:
		base = s.workers.defaults.RoutingShares
	}
	var shares []string
	for _, sh := range base {
		if sh = strings.TrimSpace(sh); sh != "" && !credential[sh] && !slices.Contains(shares, sh) {
			shares = append(shares, sh)
		}
	}
	if share := s.candidateShare(cfg, winner); share != "" && !slices.Contains(shares, share) {
		shares = append(shares, share)
	}
	spec.Shares = shares
	spec.Routing = &route
	return spec
}

// projectName names the instance's project for Allot: its name, else its ID.
func (s *Service) projectName(ctx context.Context, inst *domain.WorkflowInstance) string {
	if inst == nil || inst.ProjectID == "" {
		return ""
	}
	if p, err := s.store.GetProject(context.WithoutCancel(ctx), inst.ProjectID); err == nil && p != nil && p.Name != "" {
		return p.Name
	}
	return inst.ProjectID
}

// routingAudit returns the worker_spawned fields of a routed spec.
func routingAudit(spec domain.WorkerSpec) map[string]any {
	r := spec.Routing
	if r == nil {
		return nil
	}
	out := map[string]any{
		"candidate_id": r.CandidateID, "provider": r.Provider, "account": r.Account, "group": r.Group,
		"model": r.Model, "runtime": r.Runtime, "tier": r.Tier, "strategy": r.Strategy,
		"verdict": r.Verdict, "reason": r.Reason,
	}
	if len(r.Fresh) > 0 {
		out["fresh"] = r.Fresh
	}
	if len(r.Stale) > 0 {
		out["stale"] = r.Stale
	}
	if len(spec.ExcludedCandidates) > 0 {
		out["excluded_candidates"] = spec.ExcludedCandidates
	}
	return out
}

// spawnedRoute is what a worker_spawned event recorded about routing.
type spawnedRoute struct {
	CandidateID string   `json:"candidate_id"`
	Account     string   `json:"account"`
	Excluded    []string `json:"excluded_candidates"`
}

func spawnedRouting(spawned *domain.AuditEvent) spawnedRoute {
	var r spawnedRoute
	if spawned != nil {
		_ = json.Unmarshal(spawned.Payload, &r)
	}
	return r
}

// routingNotPossible handles a routeSpec error of a start that has not been
// queued: a wait for quota or for Hive is queued, anything else has failed.
func (s *Service) routingNotPossible(ctx context.Context, inst *domain.WorkflowInstance, spec domain.WorkerSpec, transitionID string, err error) {
	var budget *budgetWaitError
	if errors.As(err, &budget) || errors.Is(err, domain.ErrRuntimeUnavailable) {
		qerr := s.enqueueSpawn(ctx, inst, spec, transitionID, err)
		if qerr == nil {
			return
		}
		err = fmt.Errorf("%w (and the start could not be queued: %v)", err, qerr)
	}
	s.spawnFailed(ctx, inst, spec, transitionID, err)
}

// noteBudgetWait makes a queued start wait for quota. excluded are the
// candidates its routing skipped.
func (s *Service) noteBudgetWait(ctx context.Context, q *domain.QueuedSpawn, budget *budgetWaitError, excluded []string) {
	ctx = context.WithoutCancel(ctx)
	if q.WaitingFor != domain.SpawnWaitBudget {
		q.Notified = false // an earlier notice was about something else
	}
	q.WaitingFor, q.LastError = domain.SpawnWaitBudget, budget.Error()
	q.NextRetryAt = budget.retryAt(s.workers.now())
	q.ExcludedCandidates = excluded
	log.Info("worker start waits for model quota", "work_item", q.WorkItemID, "next_retry_at", q.NextRetryAt, "reason", q.LastError)
	if err := s.store.UpdateQueuedSpawn(ctx, q); err != nil {
		log.Warn("queued worker start not updated", "work_item", q.WorkItemID, "err", err)
		return
	}
	s.notifyWaiting(ctx, q)
}

// failoverExhaustedWorker handles the death of a routed worker whose account
// ran out of quota: its VM is released with the workspace kept, the candidate
// is excluded for the item, and the worker starts again at once on the next
// candidate (or waits for quota). It runs on the item's op queue.
func (s *Service) failoverExhaustedWorker(ctx context.Context, inst *domain.WorkflowInstance, cfg runtimeInstanceConfig, item *domain.WorkItem, p deathPayload, route spawnedRoute) {
	excluded := slices.Clone(route.Excluded)
	if !slices.Contains(excluded, route.CandidateID) {
		excluded = append(excluded, route.CandidateID)
	}
	spec := s.workerSpec(cfg, inst, item, nil)
	spec.KeepWorkspace = true
	spec.ExcludedCandidates = excluded
	var cause error
	if len(excluded) >= maxRoutingFailovers {
		cause = &budgetWaitError{reason: fmt.Sprintf("no model quota left: %d routing candidates in a row used up their quota", len(excluded))}
	}

	// Queue the start first: from then on nothing removes the workspace, even
	// if Flow stops before the rest is done.
	q, err := s.putQueuedSpawn(ctx, spec, cause)
	if err != nil {
		log.Warn("worker start not queued; will retry", "work_item", item.ID, "err", err)
		return // nothing is recorded yet, so the sweep comes back
	}
	rec := s.putTeardown(ctx, item, cfg.NodeURL, true)
	p.ExhaustedCandidate = route.CandidateID
	s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventWorkerExited, WorkflowID: inst.ID, Payload: mustMarshalJSON(p)})
	log.Warn("worker's account used up its quota; failing over", "work_item", item.ID, "candidate", route.CandidateID, "excluded", len(excluded), "waits", cause != nil)
	s.spawnQueued(ctx, inst, q, "", cause)
	if cause == nil {
		account := cmp.Or(route.Account, route.CandidateID)
		s.postWorkerMessage(ctx, inst, p.NotifyChannel, item, nil, fmt.Sprintf(
			"🔁 Flow worker for %s stopped: account `%s` used up its quota. Flow restarts it on another account; its workspace is kept.\nStatus: `flow items worker inspect %s`",
			itemLabel(item), account, item.ID))
	}
	_ = s.attemptTeardown(ctx, inst, rec, "")
	s.retryQueuedSpawns(spawnWake{})
}
