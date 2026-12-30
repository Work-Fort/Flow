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

	hivev1 "github.com/Work-Fort/Proto/gen/go/workfort/hive/v1"
	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Quota-aware routing picks, for each worker start, one of the accounts/models
// (candidates) Hive allows for the item's agent, asks Allot which of them has
// quota to spare, and starts the worker with that candidate's dispatch profile
// and credential. Flow knows nothing about policy, tiers or quota: Hive filters
// and orders the candidates, Allot chooses. A worker whose account runs out
// (exit WorkerExitLimitReached) is started again on the next candidate in the
// same workspace, and no other worker starts on that account for a while
// (accountCooldown).

// Worker env set from the chosen candidate (Adjutant v0.54.0).
const (
	envDispatchProfile = "ADJUTANT_DISPATCH_PROFILE_JSON"
	envAllotAccount    = "ALLOT_ACCOUNT"
	envACPMode         = "ADJUTANT_ACP_MODE"
	// EnvHoldTarget is the hold target of a worker or local persistent agent
	// ("worker:wkr_<item ID>" or "agent:<Hive agent ID>"). The runner copies it
	// into Sharkfin messages as a hint; Flow never trusts it.
	EnvHoldTarget = "FLOW_HOLD_TARGET"
)

// WorkerStateWaitingBudget is the WorkerInfo state of a work item whose worker
// waits until a routing candidate has quota again.
const WorkerStateWaitingBudget = "waiting_for_budget"

// WorkerStateWaitingDevice is the WorkerInfo state of a work item whose worker
// waits for a remote device that is leased to someone else.
const WorkerStateWaitingDevice = "waiting_for_device"

// WorkerStateWaitingImage is the WorkerInfo state of a work item whose worker
// waits because Hive has no image for its profile's runtime and tool set.
const WorkerStateWaitingImage = "waiting_for_image"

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
	// Limits is told of accounts that ran out of quota (Supply Depot). Optional:
	// Flow's own cooldown does not depend on it.
	Limits domain.QuotaLimitReporter
	// Images picks the image of the chosen candidate's runtime (Hive). Without
	// it workers use their usual image.
	Images RuntimeImageResolver
	// Teams lists Hive's teams for the implicit team rule (grantShare). Without
	// it every credential share needs an owner.
	Teams domain.TeamDirectory
}

// RuntimeImageResolver asks Hive, which owns the map of runtimes and tool sets
// to images, for one image. The error wraps domain.ErrNotFound when Hive
// answered that no image fits.
type RuntimeImageResolver interface {
	ResolveRuntimeImage(ctx context.Context, req *hivev1.ResolveRuntimeImageRequest) (*hivev1.RuntimeImage, error)
}

// imageRecheckInterval is how often a start that waits for an image asks Hive
// again.
const imageRecheckInterval = 15 * time.Minute

// excludedNoImage is the reason recorded for a candidate that was skipped
// because Hive has no image for its runtime.
const excludedNoImage = "no_image"

// noImageError means that Hive has no image for the runtimes and the worker's
// tool set. Their candidates are skipped, and with no other candidate the start
// waits: any other image would not serve the runtime.
type noImageError struct {
	runtimes []string
	toolSet  string
}

func (e *noImageError) Error() string {
	// Sorted, so that Allot's order does not make it look like a new reason.
	runtimes := strings.Join(slices.Sorted(slices.Values(e.runtimes)), " or ")
	if e.toolSet == "" {
		return fmt.Sprintf("no %s image for the tool set of the instance's usual image", runtimes)
	}
	return fmt.Sprintf("no %s image for tool set %s", runtimes, e.toolSet)
}

// accountRecheckInterval is how often a start that waits for an account's
// sign-in asks Hive whether another account can be used by now.
const accountRecheckInterval = 15 * time.Minute

// accountSignInError means that every account the item could still use needs a
// sign-in. Work waits for it instead of moving to one of Flow's own providers.
type accountSignInError struct{ *domain.AccountSignInError }

func (accountSignInError) waitsFor() domain.SpawnWait { return domain.SpawnWaitAccount }

// signInNeeded names the accounts of shares and what they lack.
func signInNeeded(shares []string) string {
	return (&domain.AccountSignInError{Accounts: shares}).Error()
}

// addShare returns list with share, without changing list.
func addShare(list []string, share string) []string {
	if slices.Contains(list, share) {
		return list
	}
	return append(slices.Clone(list), share)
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
	r := s.workerDefaults().Routing
	if r == nil || r.Resolver == nil || (cfg.Routing != nil && !*cfg.Routing) || s.workersNeedProvider() {
		return ""
	}
	return workerPrincipal(cfg, inst, item)
}

// routeSpec chooses the candidate a worker starts on and applies it to spec.
// Candidates whose runtime has no image are skipped. Without routing spec is
// returned as it is. A *budgetWaitError means the start has to wait for quota;
// a *noImageError that it has to wait for an image; an error wrapping
// ErrRuntimeUnavailable that Hive could not be asked, or that the import of
// worker resources, which every start needs, is not done.
func (s *Service) routeSpec(ctx context.Context, spec domain.WorkerSpec) (domain.WorkerSpec, error) {
	item, inst, _, cfg, _, err := s.itemWorkerContext(ctx, spec.WorkItemID)
	if err != nil {
		return spec, err
	}
	if s.workers.importPending.Load() && keepsResourcesInScope(inst) {
		return spec, fmt.Errorf("the owners of worker shares and drives are not imported yet, because Nexus or Hive did not answer: %w", domain.ErrRuntimeUnavailable)
	}
	agent := s.routingAgent(cfg, inst, item)
	if agent == "" {
		return spec, nil
	}
	set, err := s.routingCandidates(ctx, cfg, item, agent)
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

	resources, err := s.workerResources(ctx, inst)
	if err != nil {
		return spec, fmt.Errorf("look up the instance's shares: %w", err)
	}
	var usable []domain.RoutingCandidate
	var signIn []string // folders of accounts skipped for want of a sign-in
	exhausted := false
	cooldowns := s.accountCooldowns(ctx, item)
	var cooledUntil time.Time // when the first account left out for its quota may be used again
	grants := map[string]shareGrant{}
	team := s.newTeamRule(inst, set.AgentID)
	for _, c := range set.Candidates {
		grant, err := s.grantShare(ctx, cfg, resources, team, c)
		share := grant.share
		if err != nil {
			log.Warn("routing: candidate skipped", "work_item", item.ID, "candidate", c.ID, "err", err)
			continue
		}
		if share != "" && spec.SignInShares.Has(share) {
			signIn = addShare(signIn, share)
			continue
		}
		if slices.Contains(spec.ExcludedCandidates, c.ID) {
			exhausted = true
			cooledUntil = earliest(cooledUntil, cooldowns.of(c))
			continue
		}
		if grant.refused != nil {
			log.Warn("routing: candidate skipped; its credential share may not be used by the instance", "work_item", item.ID, "candidate", c.ID, "err", grant.refused)
			continue
		}
		if until := cooldowns.of(c); !until.IsZero() {
			log.Info("routing: candidate skipped; its account used up its quota a short time ago", "work_item", item.ID, "candidate", c.ID, "until", until)
			exhausted = true
			cooledUntil = earliest(cooledUntil, until)
			continue
		}
		grants[c.ID] = grant
		usable = append(usable, c)
	}
	if len(usable) == 0 {
		switch {
		case exhausted && len(signIn) > 0:
			return spec, &budgetWaitError{reason: fmt.Sprintf("no routing candidate of agent %q can be used now: %s, and the others have used up their quota", agent, signInNeeded(signIn)), resetsAt: cooledUntil}
		case len(signIn) > 0:
			return spec, accountSignInError{&domain.AccountSignInError{Accounts: signIn}}
		case exhausted || len(spec.ExcludedCandidates) > 0:
			return spec, &budgetWaitError{reason: fmt.Sprintf("every routing candidate of agent %q has used up its quota", agent), resetsAt: cooledUntil}
		}
		return spec, fmt.Errorf("%w: no routing candidate of agent %q may be used by this instance", domain.ErrPermissionDenied, agent)
	}

	project := s.projectName(ctx, inst)
	var missing *noImageError // every runtime without an image so far
	var skipped []string      // their candidates
	for {
		winner, route, err := s.selectCandidate(ctx, set, usable, project, item.Priority, item.ID)
		if err != nil {
			var budget *budgetWaitError
			if errors.As(err, &budget) {
				// An account in its cooldown may be back before those Allot was asked about.
				budget.resetsAt = earliest(budget.resetsAt, cooledUntil)
				if len(signIn) > 0 {
					budget.reason += "; " + signInNeeded(signIn)
				}
				if missing != nil {
					// An image may be there long before the quota is back.
					budget.reason += fmt.Sprintf("; the others have %s, which Flow asks Hive for again every %d minutes", missing, int(imageRecheckInterval.Minutes()))
					if soon := s.workers.now().Add(imageRecheckInterval); budget.resetsAt.After(soon) {
						budget.resetsAt = soon
					}
				}
			}
			return spec, err
		}
		image, fallback, err := s.runtimeImage(ctx, cfg, spec, winner)
		var noImage *noImageError
		if errors.As(err, &noImage) {
			if missing == nil {
				missing = noImage
			} else {
				missing.runtimes = append(missing.runtimes, noImage.runtimes...)
			}
			// All candidates of the runtime go, so Hive is asked once for each.
			usable = slices.DeleteFunc(usable, func(c domain.RoutingCandidate) bool {
				same := slices.Contains(noImage.runtimes, strings.TrimSpace(c.Profile.Runtime))
				if same {
					skipped = append(skipped, c.ID)
				}
				return same
			})
			if len(usable) == 0 {
				return spec, missing
			}
			log.Info("routing: candidates skipped; Hive has no image for their runtime", "work_item", item.ID, "runtime", winner.Profile.Runtime, "left", len(usable))
			continue
		}
		if err != nil {
			return spec, err
		}
		spec.Image, route.ImageFallback, route.NoImage = image, fallback, skipped
		spec.ExcludedCandidates = slices.Concat(spec.ExcludedCandidates, skipped)
		return s.applyCandidate(spec, cfg, set.Candidates, winner, grants[winner.ID], route), nil
	}
}

// routingCandidates asks Hive for the candidates of an item's agent.
func (s *Service) routingCandidates(ctx context.Context, cfg runtimeInstanceConfig, item *domain.WorkItem, agent string) (*domain.CandidateSet, error) {
	_, model, _ := itemAgentOverride(item.Fields)
	model = cmp.Or(model, strings.TrimSpace(cfg.AgentModel))
	return s.workerDefaults().Routing.Resolver.ResolveCandidates(ctx, domain.CandidateRequest{Agent: agent, Model: model})
}

// readmitCandidates drops from q's excluded candidates those that have quota
// again, so that a start waiting for an image can go to them instead. They
// still count as failovers. Unless Allot says that a candidate has quota, and
// its account's cooldown is over, it stays excluded.
func (s *Service) readmitCandidates(ctx context.Context, q *domain.QueuedSpawn, cfg runtimeInstanceConfig, inst *domain.WorkflowInstance, item *domain.WorkItem) {
	if len(q.ExcludedCandidates) == 0 {
		return
	}
	agent := s.routingAgent(cfg, inst, item)
	if agent == "" {
		return
	}
	set, err := s.routingCandidates(ctx, cfg, item, agent)
	if err != nil {
		return // routeSpec, which asks again, reports it
	}
	project := s.projectName(ctx, inst)
	cooldowns := s.accountCooldowns(ctx, item)
	var left []string
	for _, id := range q.ExcludedCandidates {
		i := slices.IndexFunc(set.Candidates, func(c domain.RoutingCandidate) bool { return c.ID == id })
		if i < 0 || !cooldowns.of(set.Candidates[i]).IsZero() {
			left = append(left, id)
			continue
		}
		// Asked one by one, as Allot names only its first choice.
		_, route, err := s.selectCandidate(ctx, set, set.Candidates[i:i+1], project, item.Priority, item.ID)
		if err != nil || route.Verdict == domain.VerdictFailOpen {
			left = append(left, id)
			continue
		}
		log.Info("routing: candidate has quota again", "work_item", item.ID, "candidate", id)
	}
	q.ReadmittedCandidates += len(q.ExcludedCandidates) - len(left)
	q.ExcludedCandidates = left
}

// quotaExcluded returns the excluded candidates of spec that ran out of quota.
// Only these stay excluded for the item's next start: Hive may have an image
// for the others by then.
func quotaExcluded(spec domain.WorkerSpec) []string {
	if spec.Routing == nil || len(spec.Routing.NoImage) == 0 {
		return spec.ExcludedCandidates
	}
	return slices.DeleteFunc(slices.Clone(spec.ExcludedCandidates), func(id string) bool { return slices.Contains(spec.Routing.NoImage, id) })
}

// runtimeImage returns Hive's image for winner's runtime and the instance's
// tool set, which without a tool_set setting is that of the usual image. When
// Hive cannot say, it is the usual image, and fallback says why. A
// *noImageError means that no image fits.
func (s *Service) runtimeImage(ctx context.Context, cfg runtimeInstanceConfig, spec domain.WorkerSpec, winner domain.RoutingCandidate) (image, fallback string, err error) {
	images := s.workerDefaults().Routing.Images
	req := &hivev1.ResolveRuntimeImageRequest{Runtime: strings.TrimSpace(winner.Profile.Runtime), ToolSet: strings.TrimSpace(cfg.ToolSet)}
	if req.ToolSet == "" {
		req.CurrentImage = spec.Image
	}
	if images == nil || req.Runtime == "" || req.ToolSet == "" && req.CurrentImage == "" {
		return spec.Image, "", nil
	}
	img, err := images.ResolveRuntimeImage(ctx, req)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		log.Warn("routing: Hive has no image for the worker", "work_item", spec.WorkItemID, "runtime", req.Runtime, "tool_set", req.ToolSet, "current_image", req.CurrentImage, "err", err)
		return "", "", &noImageError{runtimes: []string{req.Runtime}, toolSet: req.ToolSet}
	case err == nil && img.GetImage() == "":
		err = errors.New("hive answered without an image")
	}
	if err != nil {
		log.Warn("routing: Hive could not name the worker's image; using the usual one, which may not serve the runtime", "work_item", spec.WorkItemID, "runtime", req.Runtime, "tool_set", req.ToolSet, "image", spec.Image, "err", err)
		return spec.Image, err.Error(), nil
	}
	return img.GetImage(), "", nil
}

// selectCandidate lets Allot choose one of usable, and takes the first when
// Allot cannot say. subject is the work item or agent, for the log. A
// *budgetWaitError means that none has quota now.
func (s *Service) selectCandidate(ctx context.Context, set *domain.CandidateSet, usable []domain.RoutingCandidate, project string, priority domain.Priority, subject string) (domain.RoutingCandidate, domain.WorkerRouting, error) {
	winner := usable[0]
	route := domain.WorkerRouting{Strategy: set.Strategy, Verdict: domain.VerdictFailOpen}
	selector := s.workerDefaults().Routing.Selector
	if selector == nil {
		route.Reason = "allot is not configured"
		return winner, candidateRoute(winner, route), nil
	}
	sel, err := selector.Select(ctx, domain.QuotaSelectRequest{
		Project: project, Priority: string(cmp.Or(priority, domain.PriorityNormal)),
		Strategy: set.Strategy, AvoidColdStart: set.AvoidColdStart, Candidates: usable,
	})
	switch {
	case err != nil:
		// Quota tracking must not stop the work: take Hive's order.
		log.Warn("routing: Allot unavailable; taking Hive's first candidate", "for", subject, "err", err)
		route.Reason = "allot unavailable: " + err.Error()
	case !sel.Allow || sel.Selected == "":
		return winner, route, &budgetWaitError{reason: "no model quota left: " + cmp.Or(sel.Reason, "allot allows no candidate now"), resetsAt: sel.ResetsAt}
	default:
		i := slices.IndexFunc(usable, func(c domain.RoutingCandidate) bool { return c.ID == sel.Selected })
		if i < 0 {
			log.Warn("routing: Allot chose an unknown candidate; taking Hive's first", "for", subject, "selected", sel.Selected)
			route.Reason = fmt.Sprintf("allot selected unknown candidate %q", sel.Selected)
			break
		}
		winner = usable[i]
		route.Verdict, route.Reason, route.Fresh, route.Stale = sel.Verdict, sel.Reason, &sel.Fresh, &sel.Stale
	}
	return winner, candidateRoute(winner, route), nil
}

// candidateRoute adds to route which candidate it is about.
func candidateRoute(c domain.RoutingCandidate, route domain.WorkerRouting) domain.WorkerRouting {
	route.CandidateID, route.Tier = c.ID, c.Tier
	route.Provider, route.Account, route.Group = c.Allot.Provider, c.Allot.Account, c.Allot.Group
	route.Model, route.Runtime = c.Profile.Model, c.Profile.Runtime
	return route
}

// profileShare is the credential share that Hive names for an auth_share
// candidate, or "" when it names none.
func profileShare(c domain.RoutingCandidate) string {
	if c.CredentialSource != domain.CredentialSourceAuthShare {
		return ""
	}
	return c.CredentialShare
}

// configuredShare is the host share that holds a candidate's credential by Flow's
// settings, which count for every share but an implicit one (grantShare): the
// instance's credential_source_shares entry for its credential_ref, else the
// daemon's --nexus-credential-source-shares entry, or else for an auth_share
// candidate its folder of --nexus-auth-parent-share, or without that setting
// the credential_ref itself. An entry of "" means no share; so does the result
// "". A candidate with an error must not be used.
func (s *Service) configuredShare(cfg runtimeInstanceConfig, c domain.RoutingCandidate) (string, error) {
	parent := ""
	if s.workers != nil {
		parent = s.workerDefaults().AuthParentShare
	}
	share, mapped := s.mappedShare(cfg, c)
	switch {
	case mapped && share != "" && share == parent:
		return "", fmt.Errorf("its credential share is the whole parent share %q: %w", parent, domain.ErrValidation)
	case mapped, c.CredentialSource != domain.CredentialSourceAuthShare, c.Profile.CredentialRef == "":
		return share, nil
	case parent == "":
		return strings.TrimSpace(c.Profile.CredentialRef), nil
	case !domain.ValidCredentialRef(c.Profile.CredentialRef):
		return "", fmt.Errorf("credential_ref %q cannot name a folder: %w", truncate(c.Profile.CredentialRef, 140), domain.ErrValidation)
	}
	return parent + "/" + c.Profile.CredentialRef, nil
}

// mappedShare returns the explicit entry for a candidate's credential_ref.
func (s *Service) mappedShare(cfg runtimeInstanceConfig, c domain.RoutingCandidate) (string, bool) {
	ref := strings.TrimSpace(c.Profile.CredentialRef)
	if ref == "" {
		return "", false
	}
	if share, ok := cfg.CredentialSourceShares[ref]; ok {
		return strings.TrimSpace(share), true
	}
	if s.workers != nil {
		if share, ok := s.workerDefaults().CredentialSourceShares[ref]; ok {
			return strings.TrimSpace(share), true
		}
	}
	return "", false
}

// profileEnv returns env with a candidate's dispatch profile and Allot account,
// and without a runtime that would contradict the profile.
func profileEnv(env map[string]string, c domain.RoutingCandidate) map[string]string {
	env = maps.Clone(env)
	if env == nil {
		env = map[string]string{}
	}
	delete(env, envACPMode)
	profile := c.ProfileJSON
	if len(profile) == 0 {
		profile, _ = json.Marshal(c.Profile)
	}
	env[envDispatchProfile] = string(profile)
	if acct := strings.TrimSpace(c.Allot.Account); acct != "" {
		env[envAllotAccount] = acct
	} else {
		delete(env, envAllotAccount)
	}
	return env
}

// applyCandidate makes spec start on winner: its dispatch profile and Allot
// account in the env, and only its credential share, as granted. all are every
// candidate Hive returned; their credential shares are not mounted for another
// winner, and neither is anything else of the parent auth share.
func (s *Service) applyCandidate(spec domain.WorkerSpec, cfg runtimeInstanceConfig, all []domain.RoutingCandidate, winner domain.RoutingCandidate, grant shareGrant, route domain.WorkerRouting) domain.WorkerSpec {
	spec.Env = profileEnv(spec.Env, winner)

	// For an implicit share, what Hive names is left out besides what Flow's
	// settings name, as both hold the accounts' credentials, and so is the parent
	// of Hive's shares.
	credential := map[string]bool{}
	parents := map[string]bool{}
	if p := s.workerDefaults().AuthParentShare; p != "" {
		parents[p] = true
	}
	for _, c := range all {
		if share, err := s.configuredShare(cfg, c); err == nil {
			credential[share] = true
		}
		if !grant.implicit {
			continue
		}
		credential[profileShare(c)] = true
		if parent, _, ok := strings.Cut(profileShare(c), "/"); ok {
			parents[parent] = true
		}
	}
	accountFolder := func(share string) bool {
		parent, _, ok := strings.Cut(share, "/")
		return ok && parents[parent]
	}
	// Base shares: the instance's routing_shares, else the daemon's
	// --nexus-routing-shares, else the worker's usual shares.
	base := spec.Shares
	switch {
	case cfg.RoutingShares != nil:
		base = cfg.RoutingShares
	case s.workerDefaults().RoutingShares != nil:
		base = s.workerDefaults().RoutingShares
	}
	var shares []string
	for _, sh := range base {
		if sh = strings.TrimSpace(sh); sh != "" && !credential[sh] && !parents[sh] && !accountFolder(sh) && !slices.Contains(shares, sh) {
			shares = append(shares, sh)
		}
	}
	share := grant.share
	if share != "" && !slices.Contains(shares, share) {
		shares = append(shares, share)
	}
	spec.CredentialShare, spec.ProfileShare = "", ""
	if accountFolder(share) {
		spec.CredentialShare = share
	}
	hive := profileShare(winner)
	if grant.implicit {
		spec.ProfileShare = share
	}
	if own, mapped := s.mappedShare(cfg, winner); share != "" && hive != "" && (hive != share || mapped && own != share) {
		log.Warn("routing: Hive and Flow's settings name different credential shares", "work_item", spec.WorkItemID, "candidate", winner.ID, "hive", hive, "flow", own, "using", share)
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
	if r.ImageFallback != "" {
		out["image_fallback"] = r.ImageFallback
	}
	if r.Fresh != nil {
		out["fresh"] = *r.Fresh
	}
	if r.Stale != nil {
		out["stale"] = *r.Stale
	}
	if len(spec.ExcludedCandidates) > 0 {
		out["excluded_candidates"] = spec.ExcludedCandidates
	}
	if spec.ReadmittedCandidates > 0 {
		out["readmitted_candidates"] = spec.ReadmittedCandidates
	}
	if len(r.NoImage) > 0 {
		reasons := map[string]string{}
		for _, id := range r.NoImage {
			reasons[id] = excludedNoImage
		}
		out["excluded_reasons"] = reasons
	}
	if spec.CredentialShare != "" {
		out["credential_share"] = spec.CredentialShare
	} else if spec.Account != nil && spec.Account.CredentialRef != "" {
		out["credential_share"] = spec.Account.CredentialRef
	}
	if len(spec.SignInShares) > 0 {
		out["sign_in_shares"] = spec.SignInShares
	}
	return out
}

// spawnedRoute is what a worker_spawned event recorded about routing.
type spawnedRoute struct {
	// Node is the worker's node. Releasing the worker there does not depend on
	// the other nodes.
	Node        string `json:"node"`
	CandidateID string `json:"candidate_id"`
	Provider    string `json:"provider"`
	Account     string `json:"account"`
	Model       string `json:"model"`
	WorkerRunID string `json:"worker_run_id"`
	// Excluded are the candidates that ran out of quota, without those that
	// ExcludedReasons gives another reason for.
	Excluded        []string          `json:"excluded_candidates"`
	ExcludedReasons map[string]string `json:"excluded_reasons"`
	// Readmitted is domain.WorkerSpec.ReadmittedCandidates.
	Readmitted int `json:"readmitted_candidates"`
	// CredentialShare is the folder of an account that Flow delivers from the
	// parent share or the keeper's folder; see domain.SignInShares.
	CredentialShare string              `json:"credential_share"`
	SignInShares    domain.SignInShares `json:"sign_in_shares"`
}

func spawnedRouting(spawned *domain.AuditEvent) spawnedRoute {
	var r spawnedRoute
	if spawned != nil {
		_ = json.Unmarshal(spawned.Payload, &r)
		r.Excluded = slices.DeleteFunc(r.Excluded, func(id string) bool { return r.ExcludedReasons[id] == excludedNoImage })
	}
	return r
}

// routingNotPossible handles a routeSpec error of a start that has not been
// queued: a wait for quota, an image or Hive is queued, anything else has failed.
func (s *Service) routingNotPossible(ctx context.Context, inst *domain.WorkflowInstance, spec domain.WorkerSpec, transitionID string, err error) {
	var budget *budgetWaitError
	var noImage *noImageError
	if errors.As(err, &budget) || errors.As(err, &noImage) || errors.Is(err, domain.ErrRuntimeUnavailable) {
		qerr := s.enqueueSpawn(ctx, inst, spec, transitionID, err)
		if qerr == nil {
			return
		}
		err = fmt.Errorf("%w (and the start could not be queued: %v)", err, qerr)
	}
	s.spawnFailed(ctx, inst, spec, transitionID, err)
}

// noteBudgetWait makes a queued start wait for quota. base holds the candidates
// its routing skipped.
func (s *Service) noteBudgetWait(ctx context.Context, q *domain.QueuedSpawn, budget *budgetWaitError, base domain.WorkerSpec) {
	ctx = context.WithoutCancel(ctx)
	if q.WaitingFor != domain.SpawnWaitBudget {
		q.Notified = false // an earlier notice was about something else
	}
	q.WaitingFor, q.LastError = domain.SpawnWaitBudget, budget.Error()
	q.NextRetryAt = budget.retryAt(s.workers.now())
	q.ExcludedCandidates, q.ReadmittedCandidates = base.ExcludedCandidates, base.ReadmittedCandidates
	log.Info("worker start waits for model quota", "work_item", q.WorkItemID, "next_retry_at", q.NextRetryAt, "reason", q.LastError)
	if err := s.store.UpdateQueuedSpawn(ctx, q); err != nil {
		log.Warn("queued worker start not updated", "work_item", q.WorkItemID, "err", err)
		return
	}
	s.notifyWaiting(ctx, q)
}

// noteImageWait makes a queued start wait until Hive has an image for it.
// base holds the candidates its routing skipped.
func (s *Service) noteImageWait(ctx context.Context, q *domain.QueuedSpawn, reason string, base domain.WorkerSpec) {
	ctx = context.WithoutCancel(ctx)
	if q.WaitingFor != domain.SpawnWaitImage || q.LastError != reason {
		q.Notified = false // an earlier notice was about something else
	}
	q.WaitingFor, q.LastError = domain.SpawnWaitImage, reason
	q.NextRetryAt = s.workers.now().Add(imageRecheckInterval).UTC()
	q.ExcludedCandidates, q.ReadmittedCandidates = base.ExcludedCandidates, base.ReadmittedCandidates
	log.Info("worker start waits for an image", "work_item", q.WorkItemID, "next_retry_at", q.NextRetryAt, "reason", q.LastError)
	if err := s.store.UpdateQueuedSpawn(ctx, q); err != nil {
		log.Warn("queued worker start not updated", "work_item", q.WorkItemID, "err", err)
		return
	}
	s.notifyWaiting(ctx, q)
}

// noteAccountWait makes a queued start wait after a try that found no usable
// account or, in local mode, no provider either. Waiting for the same thing
// again posts no second notice.
func (s *Service) noteAccountWait(ctx context.Context, q *domain.QueuedSpawn, waitsFor domain.SpawnWait, reason string) {
	ctx = context.WithoutCancel(ctx)
	if q.WaitingFor != waitsFor && waitsFor != domain.SpawnWaitProvider {
		q.Notified = false // an earlier notice was about something else
	}
	q.WaitingFor, q.LastError = waitsFor, reason
	wait := accountRecheckInterval
	if s.accountLauncher() != nil {
		q.Attempts++
		wait = spawnRetryDelay(q.Attempts)
	}
	q.NextRetryAt = s.workers.now().Add(wait).UTC()
	log.Info("worker start waits for an account or agent provider", "work_item", q.WorkItemID, "waiting_for", waitsFor, "reason", reason)
	if err := s.store.UpdateQueuedSpawn(ctx, q); err != nil {
		log.Warn("queued worker start not updated", "work_item", q.WorkItemID, "err", err)
		return
	}
	s.notifyWaiting(ctx, q)
}

// noteRefusedAccount records that the runtime could not mount the folder of
// spec's account, and that the start goes on without it.
func (s *Service) noteRefusedAccount(ctx context.Context, inst *domain.WorkflowInstance, spec domain.WorkerSpec, transitionID string, err error) {
	log.Warn("routing: the account's folder was not mounted; it probably needs a sign-in", "work_item", spec.WorkItemID, "share", spec.CredentialShare, "err", err)
	s.recordAudit(context.WithoutCancel(ctx), inst, domain.AuditEvent{Type: domain.AuditEventWorkerSpawnQueued, WorkflowID: spec.InstanceID,
		Payload: mustMarshalJSON(map[string]any{"work_item_id": spec.WorkItemID, "transition_id": transitionID,
			"sign_in_share": spec.CredentialShare, "error": err.Error()})})
}

// failoverSignIn handles the death of a worker whose account, which Flow
// delivered as a folder, has no valid sign-in: the worker starts again on
// another account, or waits. Each account is tried once per sign-in, so this
// cannot loop. It runs on the item's op queue.
func (s *Service) failoverSignIn(ctx context.Context, inst *domain.WorkflowInstance, cfg runtimeInstanceConfig, item *domain.WorkItem, typ domain.AuditEventType, p deathPayload, route spawnedRoute) {
	spec := s.workerSpec(cfg, inst, item, nil)
	spec.KeepWorkspace = s.workers.releaser != nil
	spec.ExcludedCandidates, spec.ReadmittedCandidates = route.Excluded, route.Readmitted
	var rejectedAt time.Time
	if s.accountLauncher() != nil { // it can tell whether the token was renewed since
		rejectedAt = s.workers.now().UTC()
		if p.StoppedAt != nil {
			rejectedAt = p.StoppedAt.UTC()
		}
	}
	spec.SignInShares = route.SignInShares.With(route.CredentialShare, rejectedAt)
	// Queued first, so the start is not lost if Flow stops before the rest is
	// done.
	q, err := s.putQueuedSpawn(ctx, spec, nil)
	if err != nil {
		log.Warn("worker start not queued; will retry", "work_item", item.ID, "err", err)
		return // nothing is recorded yet, so the sweep comes back
	}
	// KeepWorkspace also keeps the queued start; a runtime that cannot keep a
	// workspace removes it all the same.
	rec := s.putTeardown(ctx, item, s.workerNode(ctx, item, cfg, nil), true)
	p.SignInShare = route.CredentialShare
	s.recordWorkerDeath(ctx, inst, typ, p)
	log.Warn("worker's account needs a sign-in; failing over", "work_item", item.ID, "candidate", route.CandidateID, "share", route.CredentialShare)
	s.spawnQueued(ctx, inst, q, "", nil)
	_ = s.attemptTeardown(ctx, inst, rec, "")
	s.retryQueuedSpawns(spawnWake{})
}

// failoverExhaustedWorker handles the death of a routed worker whose account
// ran out of quota: its VM is released with the workspace kept, the candidate
// is excluded for the item, and the worker starts again at once on the next
// candidate (or waits for quota). It runs on the item's op queue.
func (s *Service) failoverExhaustedWorker(ctx context.Context, inst *domain.WorkflowInstance, cfg runtimeInstanceConfig, item *domain.WorkItem, typ domain.AuditEventType, p deathPayload, route spawnedRoute) {
	excluded := slices.Clone(route.Excluded)
	if !slices.Contains(excluded, route.CandidateID) {
		excluded = append(excluded, route.CandidateID)
	}
	spec := s.workerSpec(cfg, inst, item, nil)
	spec.KeepWorkspace = true
	spec.ExcludedCandidates, spec.ReadmittedCandidates, spec.SignInShares = excluded, route.Readmitted, route.SignInShares
	var cause error
	if failovers := len(excluded) + route.Readmitted; failovers >= maxRoutingFailovers {
		cause = &budgetWaitError{reason: fmt.Sprintf("no model quota left: routing candidates used up their quota %d times in a row", failovers)}
	}

	// Queue the start first: from then on nothing removes the workspace, even
	// if Flow stops before the rest is done.
	q, err := s.putQueuedSpawn(ctx, spec, cause)
	if err != nil {
		log.Warn("worker start not queued; will retry", "work_item", item.ID, "err", err)
		return // nothing is recorded yet, so the sweep comes back
	}
	rec := s.putTeardown(ctx, item, s.workerNode(ctx, item, cfg, nil), true)
	p.ExhaustedCandidate = route.CandidateID
	s.recordWorkerDeath(ctx, inst, typ, p)
	s.reportLimit(ctx, item, p, route)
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
