// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// In local mode, workers and persistent agents run on the accounts that Hive
// allows for them, and on Flow's own agent providers when Hive names none that
// Flow can deliver. Hive only knows a worker once a key was minted for it, so
// the choice is made inside the launcher (see domain.AccountLauncher) and not,
// as on the cluster, before it is called.

// accountRetryInterval is how long a start that waits for a sign-in waits
// between two checks.
const accountRetryInterval = time.Minute

// errNoAccountImage says which image setting an account kind needs.
func errNoAccountImage(kind domain.AccountKind) error {
	flag := "--local-native-worker-image"
	if kind.Login {
		flag = "--local-worker-image"
	}
	return fmt.Errorf("%w: no worker image for accounts from Hive; set %s", domain.ErrValidation, flag)
}

// candidateKind returns the kind of a candidate that undeliverable accepted.
func candidateKind(c domain.RoutingCandidate) domain.AccountKind {
	k, _ := domain.AccountKindOf(c.Profile)
	return k
}

// accountLauncher returns the launcher if local workers get Hive's accounts,
// and nil otherwise.
func (s *Service) accountLauncher() domain.AccountLauncher {
	if !s.workersNeedProvider() {
		return nil
	}
	if r := s.workerDefaults().Routing; r == nil || r.Resolver == nil {
		return nil
	}
	al, _ := s.workers.launcher.(domain.AccountLauncher)
	if al == nil || !al.UsesAccounts() {
		return nil
	}
	return al
}

// usesHiveAccounts reports whether a work item's worker asks Hive for an
// account. It does not if the instance turns routing off, or if the item or
// instance names one of Flow's own providers, which is never replaced.
func (s *Service) usesHiveAccounts(cfg runtimeInstanceConfig, item *domain.WorkItem) bool {
	if s.accountLauncher() == nil || (cfg.Routing != nil && !*cfg.Routing) || strings.TrimSpace(cfg.AgentProvider) != "" {
		return false
	}
	ref, _, err := itemAgentOverride(item.Fields)
	return err == nil && ref == "" // providerSpec reports the error
}

// localAccounts are the candidates of an agent that Flow can deliver.
type localAccounts struct {
	set    *domain.CandidateSet
	usable []domain.RoutingCandidate
}

// hiveAccounts asks Hive for an agent's candidates and drops those whose
// credential Flow cannot deliver to a local worker: for now, everything but the
// keepers' sign-in folders: for adjutant-native, and for Claude and
// Antigravity under adjutant-acp.
func (s *Service) hiveAccounts(ctx context.Context, agent, model string) (localAccounts, error) {
	set, err := s.workerDefaults().Routing.Resolver.ResolveCandidates(ctx, domain.CandidateRequest{Agent: agent, Model: model})
	if err != nil {
		return localAccounts{}, fmt.Errorf("resolve accounts of agent %q: %w", agent, err)
	}
	a := localAccounts{set: set}
	for _, c := range set.Candidates {
		if reason := undeliverable(s.accountLauncher(), c); reason != "" {
			log.Warn("account from Hive skipped", "agent", agent, "candidate", c.ID, "reason", reason)
			continue
		}
		a.usable = append(a.usable, c)
	}
	return a, nil
}

// undeliverable says why a local worker cannot run on a candidate, or returns
// "" if it can. al may be nil.
func undeliverable(al domain.AccountLauncher, c domain.RoutingCandidate) string {
	if c.CredentialSource != domain.CredentialSourceAuthShare {
		return fmt.Sprintf("local workers cannot get credentials from %q yet", c.CredentialSource)
	}
	kind, ok := domain.AccountKindOf(c.Profile)
	if !ok {
		return fmt.Sprintf("local workers cannot use a sign-in folder with runtime %q and harness %q", c.Profile.Runtime, c.Profile.Harness)
	}
	if !domain.ValidCredentialRef(c.Profile.CredentialRef) {
		return fmt.Sprintf("credential_ref %q is not a valid folder name", c.Profile.CredentialRef)
	}
	if al != nil {
		if flag, set := al.AccountSetting(kind); !set {
			return fmt.Sprintf("%s is not set, and this account's folder is below it", flag)
		}
	}
	return ""
}

func workerAccount(c domain.RoutingCandidate, skipped domain.SignInShares) *domain.WorkerAccount {
	return &domain.WorkerAccount{CandidateID: c.ID, CredentialRef: c.Profile.CredentialRef, Harness: candidateKind(c).Harness, RejectedAt: skipped[c.Profile.CredentialRef]}
}

// ranked puts the candidate that routing selects first and keeps Hive's order
// for the others, which are only used if the ones before need a sign-in.
func (s *Service) ranked(ctx context.Context, a localAccounts, project string, priority domain.Priority, subject string) ([]domain.RoutingCandidate, []domain.WorkerRouting, error) {
	winner, route, err := s.selectCandidate(ctx, a.set, a.usable, project, priority, subject)
	if err != nil {
		return nil, nil, err
	}
	order, routes := []domain.RoutingCandidate{winner}, []domain.WorkerRouting{route}
	for _, c := range a.usable {
		if c.ID != winner.ID {
			order = append(order, c)
			routes = append(routes, candidateRoute(c, domain.WorkerRouting{Strategy: a.set.Strategy, Verdict: domain.VerdictFailOpen,
				Reason: "the accounts before it need a sign-in"}))
		}
	}
	return order, routes, nil
}

// noAccountError means that Hive names no account to use and Flow has no
// provider of its own either.
type noAccountError struct {
	hive     string
	provider *missingProviderError
}

func (e *noAccountError) Error() string              { return e.hive + ", and " + e.provider.Error() }
func (e *noAccountError) waitsFor() domain.SpawnWait { return e.provider.waitsFor() }

// withoutAccounts explains a fallback to Flow's own providers. err is Hive's.
func withoutAccounts(agent string, err error) string {
	reason := "Hive has no account that a local worker can use"
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		reason = "Hive could not be asked for accounts"
	}
	log.Info("no account from Hive; using Flow's own agent providers", "agent", agent, "reason", reason, "err", err)
	return reason
}

// workerChoices returns the specs to try for a work item's worker, best first:
// one per account from Hive or, without any, the one of Flow's own provider.
func (s *Service) workerChoices(ctx context.Context, base domain.WorkerSpec) ([]domain.WorkerSpec, error) {
	item, inst, _, cfg, _, err := s.itemWorkerContext(ctx, base.WorkItemID)
	if err != nil {
		return nil, err
	}
	agent, model := accountRequest(cfg, item)
	accounts, err := s.hiveAccounts(ctx, agent, model)
	if err != nil || len(accounts.usable) == 0 {
		reason := withoutAccounts(agent, err)
		spec, err := s.providerSpec(ctx, cfg, inst, item, base)
		var missing *missingProviderError
		if errors.As(err, &missing) {
			return nil, &noAccountError{hive: reason, provider: missing}
		}
		return []domain.WorkerSpec{spec}, err
	}
	if accounts.usable, err = s.withImage(agent, cfg, accounts.usable); err != nil {
		return nil, err
	}
	cooldowns := s.accountCooldowns(ctx, item)
	var cooledUntil time.Time // as in routeSpec
	accounts.usable = slices.DeleteFunc(accounts.usable, func(c domain.RoutingCandidate) bool {
		until := cooldowns.of(c)
		cooledUntil = earliest(cooledUntil, until)
		return !until.IsZero() || slices.Contains(base.ExcludedCandidates, c.ID)
	})
	if len(accounts.usable) == 0 {
		return nil, &budgetWaitError{reason: fmt.Sprintf("every account of agent %q has used up its quota", agent), resetsAt: cooledUntil}
	}
	order, routes, err := s.ranked(ctx, accounts, s.projectName(ctx, inst), item.Priority, item.ID)
	var budget *budgetWaitError
	if errors.As(err, &budget) {
		budget.resetsAt = earliest(budget.resetsAt, cooledUntil)
	}
	if err != nil {
		return nil, err
	}
	specs := make([]domain.WorkerSpec, 0, len(order))
	for i, c := range order {
		spec := s.workerSpec(cfg, inst, item, nil)
		copyRequest(&spec, base)
		spec.Image = s.accountImage(cfg, candidateKind(c))
		spec.Env = accountEnv(spec.Env, c)
		spec.HostGateway = true
		spec.Account, spec.Routing = workerAccount(c, base.SignInShares), &routes[i]
		if spec, err = s.withNetwork(ctx, spec); err != nil {
			return nil, err
		}
		specs = append(specs, spec)
	}
	return specs, nil
}

// copyRequest copies to spec what a start was asked for, beyond what follows
// from the work item and its instance.
func copyRequest(spec *domain.WorkerSpec, from domain.WorkerSpec) {
	spec.RunID = from.RunID
	spec.KeepWorkspace, spec.WorkspaceNode = from.KeepWorkspace, from.WorkspaceNode
	spec.ExcludedCandidates, spec.ReadmittedCandidates, spec.SignInShares = from.ExcludedCandidates, from.ReadmittedCandidates, from.SignInShares
}

// accountRequest returns the Hive agent and model to ask accounts for. The
// agent is the identity that the worker's keys are minted for, unless the
// instance names another one.
func accountRequest(cfg runtimeInstanceConfig, item *domain.WorkItem) (agent, model string) {
	_, model, _ = itemAgentOverride(item.Fields)
	return cmp.Or(strings.TrimSpace(cfg.RoutingAgent), domain.LocalWorkerPrincipal(item.ID)), cmp.Or(model, strings.TrimSpace(cfg.AgentModel))
}

// accountImage returns the image of an account's worker: an instance's own
// image, else adjutant-native's for native accounts and Flow's sign-in
// providers' (adjutant-acp, --local-worker-image) for login accounts.
func (s *Service) accountImage(cfg runtimeInstanceConfig, kind domain.AccountKind) string {
	image := s.workerDefaults().AgentProviders.APIImage
	if kind.Login {
		image = s.workerDefaults().Image
	}
	return cmp.Or(strings.TrimSpace(cfg.Image), image)
}

// withImage drops the candidates whose kind has no worker image, so that a
// missing image only holds up the accounts that need it. It is an error if
// none is left.
func (s *Service) withImage(agent string, cfg runtimeInstanceConfig, usable []domain.RoutingCandidate) ([]domain.RoutingCandidate, error) {
	var out []domain.RoutingCandidate
	var missing error
	for _, c := range usable {
		if kind := candidateKind(c); s.accountImage(cfg, kind) == "" {
			missing = errNoAccountImage(kind)
			log.Warn("account from Hive skipped", "agent", agent, "candidate", c.ID, "reason", missing)
			continue
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		return nil, missing
	}
	return out, nil
}

// accountEnv returns env with the settings of an account's worker.
// It finds the token through the credential_ref in the profile.
func accountEnv(env map[string]string, c domain.RoutingCandidate) map[string]string {
	env = profileEnv(env, c)
	if candidateKind(c).Login {
		// Nothing may make the program write a sign-in of its own, whether the
		// operator, the instance or a wake spec set it. The profile decides the
		// mode (profileEnv dropped ADJUTANT_ACP_MODE).
		for _, k := range domain.SignInStrippedEnv {
			delete(env, k)
		}
	}
	env["ADJUTANT_LOCAL_MODE"] = "true"
	return env
}

// launchWorker starts a worker and returns the spec it runs with, which for
// HiveAccounts is only known afterwards. runningVM is the VM of the item's worker
// if that is known to run already; see addPendingRun.
func (s *Service) launchWorker(ctx context.Context, spec domain.WorkerSpec, runningVM string) (domain.WorkerHandle, domain.WorkerSpec, error) {
	defer s.beginLaunch(ctx, spec)()
	spec, err := s.withResources(ctx, spec)
	if err != nil {
		return domain.WorkerHandle{}, spec, err
	}
	if spec.RunID == "" {
		spec.RunID = newWorkerRunID()
	}
	spec.TeamID = s.canonicalTeam(ctx, spec)
	if spec, err = s.addPendingRun(ctx, spec, runningVM); err != nil {
		return domain.WorkerHandle{}, spec, err
	}
	spec = withSpawnAttempt(s.withRecovery(ctx, spec))
	started, attempt := false, spec.SpawnAttemptID
	spec.BeforeStart = func(ctx context.Context, at domain.WorkerPlacement) {
		started = true
		s.recordRunNode(ctx, spec.WorkItemID, spec.RunID, at.NodeURL)
		s.grantLease(ctx, spec, attempt, at)
		s.recordStartingAttempt(ctx, spec.WorkItemID, attempt)
	}
	trace := s.beginTrace(ctx, spec)
	h, used, err := s.launchTraced(ctx, spec, trace)
	if trace != nil && errors.Is(err, domain.ErrSecretFilesRefused) {
		// A trace never costs a start: the worker does without.
		log.Warn("the runtime can't deliver the worker's trace capability; no trace is captured", "work_item", spec.WorkItemID, "err", err)
		s.settleTrace(ctx, trace, used, err)
		var first *domain.WorkerSpawnError
		errors.As(err, &first)
		trace = nil
		h, used, err = s.launchTraced(ctx, spec, nil)
		if first != nil {
			h, err = withRolledBack(first.Clones, h, err)
		}
	}
	// A choice was built from the instance as it was read later.
	used.RunID, used.ProjectID, used.TeamID = spec.RunID, spec.ProjectID, spec.TeamID
	if !started {
		used.SpawnAttemptID = "" // no worker got it; see recordWorkerAttempt
	}
	if err != nil && started {
		_ = s.endLeases(ctx, spec.WorkItemID)
	}
	used = s.settleTrace(ctx, trace, used, err)
	return h, used, err
}

// withRolledBack adds the secrets clones of an earlier try of the same start to
// its outcome.
func withRolledBack(clones []domain.SecretsClone, h domain.WorkerHandle, err error) (domain.WorkerHandle, error) {
	if err == nil {
		h.RolledBackClones = slices.Concat(clones, h.RolledBackClones)
		return h, nil
	}
	var last *domain.WorkerSpawnError
	if errors.As(err, &last) {
		clones = slices.Concat(clones, last.Clones)
	}
	return h, &domain.WorkerSpawnError{Clones: clones, Err: err}
}

// launchTraced starts the worker. Every spec it starts goes through trace, so
// only a worker whose image is allowlisted gets a trace config, and through
// withRunOf, so that nothing configured can name another run.
func (s *Service) launchTraced(ctx context.Context, spec domain.WorkerSpec, trace *traceLaunch) (domain.WorkerHandle, domain.WorkerSpec, error) {
	al := s.accountLauncher()
	if !spec.HiveAccounts || al == nil {
		spec = withRunOf(trace.apply(spec), spec)
		h, err := s.workers.launcher.SpawnWorker(ctx, spec)
		return h, spec, err
	}
	h, used, err := al.SpawnWorkerWithAccount(ctx, spec, func(ctx context.Context) ([]domain.WorkerSpec, error) {
		specs, err := s.workerChoices(ctx, spec)
		for i := range specs {
			specs[i] = withRunOf(trace.apply(withAttemptOf(specs[i], spec)), spec)
		}
		return specs, err
	})
	var signIn *domain.AccountSignInError
	if errors.As(err, &signIn) {
		return h, spec, accountSignInError{signIn}
	}
	if err != nil {
		return h, spec, err
	}
	if used.HiveAccounts { // it was running already, so nothing was chosen
		used = s.adoptedSpec(ctx, spec, h)
	}
	return h, used, nil
}

// adoptedSpec returns spec with what is known about the account or provider of
// a worker that was already running.
func (s *Service) adoptedSpec(ctx context.Context, spec domain.WorkerSpec, h domain.WorkerHandle) domain.WorkerSpec {
	if h.CandidateID != "" {
		spec.Account = &domain.WorkerAccount{CandidateID: h.CandidateID, CredentialRef: h.CredentialRef}
		spec.Routing = &domain.WorkerRouting{CandidateID: h.CandidateID, Reason: "the worker was already running"}
		return spec
	}
	item, inst, _, cfg, _, err := s.itemWorkerContext(ctx, spec.WorkItemID)
	if err != nil {
		return spec
	}
	if own, err := s.providerSpec(ctx, cfg, inst, item, spec); err == nil {
		return own
	}
	return spec
}

// waitsForAccount is waitsForProvider for a start that asks Hive for accounts.
// Only a start that already waits for an account or provider is looked at; it
// is tried again once that could make a difference, and not before, because
// each try mints keys.
func (s *Service) waitsForAccount(ctx context.Context, q *domain.QueuedSpawn, cfg runtimeInstanceConfig, inst *domain.WorkflowInstance, item *domain.WorkItem, blocked map[string]bool) bool {
	if !q.WaitingFor.ForProvider() && q.WaitingFor != domain.SpawnWaitAccount {
		return false
	}
	var over bool
	if q.WaitingFor == domain.SpawnWaitAccount {
		over = s.signInWaitOver(ctx, q, cfg, item)
	} else {
		over = s.accountWaitOver(ctx, q, cfg, inst, item)
	}
	if !over || len(blocked) > 0 { // it must not overtake those that wait for a slot
		s.notifyWaiting(ctx, q)
		return true
	}
	q.NextRetryAt = s.workers.now().UTC() // try it in this pass
	return false
}

// accountWaitOver reports whether a start that waits for an agent provider may
// work now: with an account from Hive or with Flow's own provider.
func (s *Service) accountWaitOver(ctx context.Context, q *domain.QueuedSpawn, cfg runtimeInstanceConfig, inst *domain.WorkflowInstance, item *domain.WorkItem) bool {
	_, err := s.providerSpec(ctx, cfg, inst, item, domain.WorkerSpec{})
	var unusable unusableProviderError
	if !errors.As(err, &unusable) || unusable.waitsFor() != q.WaitingFor {
		return true
	}
	agent, model := accountRequest(cfg, item)
	accounts, err := s.hiveAccounts(ctx, agent, model)
	if errors.Is(err, domain.ErrNotFound) {
		// Hive may have forgotten the worker. The next try mints a new key.
		return !q.NextRetryAt.After(s.workers.now())
	}
	return err == nil && len(accounts.usable) > 0
}

// signInWaitOver reports whether one of the accounts that a start waits for is
// signed in now.
func (s *Service) signInWaitOver(ctx context.Context, q *domain.QueuedSpawn, cfg runtimeInstanceConfig, item *domain.WorkItem) bool {
	agent, model := accountRequest(cfg, item)
	accounts, err := s.hiveAccounts(ctx, agent, model)
	if err == nil {
		accounts.usable, _ = s.withImage(agent, cfg, accounts.usable) // a start reports the error
	}
	switch {
	case errors.Is(err, domain.ErrNotFound), err == nil && len(accounts.usable) == 0:
		return true // no longer a matter of signing in
	case err != nil:
		log.Debug("accounts of a waiting worker start not read; will retry", "work_item", q.WorkItemID, "err", err)
	}
	quota := 0
	checked := map[string]bool{} // an account may have several candidates
	for _, c := range accounts.usable {
		if slices.Contains(q.ExcludedCandidates, c.ID) {
			quota++
			continue
		}
		if checked[c.Profile.CredentialRef] {
			continue
		}
		checked[c.Profile.CredentialRef] = true
		ok, err := s.accountLauncher().AccountSignedIn(ctx, s.accountImage(cfg, candidateKind(c)), *workerAccount(c, q.SignInShares))
		if err != nil {
			log.Warn("account sign-in not checked; will retry", "work_item", q.WorkItemID, "candidate", c.ID, "err", err)
		}
		if ok {
			return true
		}
	}
	if quota > 0 && quota == len(accounts.usable) {
		return true // it waits for quota instead
	}
	q.NextRetryAt = s.workers.now().UTC().Add(accountRetryInterval)
	if err := s.store.UpdateQueuedSpawn(ctx, q); err != nil {
		log.Warn("queued worker start not updated", "work_item", q.WorkItemID, "err", err)
	}
	return false
}

// agentChoices is workerChoices for a persistent agent. If the agent has a
// container that is only stopped, Flow's own provider does not stand in for
// accounts that Hive could not be asked for: that would replace the container.
// Unlike a worker, an agent does not wait for quota: if Allot allows no account,
// Hive's order counts.
func (s *Service) agentChoices(ctx context.Context, agentID string, ws *domain.AgentWakeSpec, stopped bool) ([]domain.AgentContainerSpec, error) {
	accounts, err := s.hiveAccounts(ctx, agentID, "")
	if stopped && err != nil && !errors.Is(err, domain.ErrNotFound) {
		return nil, &accountsUnknownError{err}
	}
	if err != nil || len(accounts.usable) == 0 {
		reason := withoutAccounts(agentID, err)
		p, err := s.defaultAgentProvider(ctx)
		var missing *missingProviderError
		if errors.As(err, &missing) {
			return nil, &noAccountError{hive: reason, provider: missing}
		}
		if err != nil {
			return nil, err
		}
		cs, err := s.agentContainerSpec(ctx, agentID, ws, p, nil)
		return []domain.AgentContainerSpec{cs}, err
	}
	if accounts.usable, err = s.withImage(agentID, runtimeInstanceConfig{}, accounts.usable); err != nil {
		return nil, err
	}
	order, _, err := s.ranked(ctx, accounts, "", domain.PriorityNormal, agentID)
	var budget *budgetWaitError
	if errors.As(err, &budget) {
		// Nothing would start the agent once there is quota again, and its runner
		// waits for quota by itself.
		log.Info("no account has quota left; the agent starts on Hive's first", "agent", agentID, "reason", budget)
		order, err = accounts.usable, nil
	}
	if err != nil {
		return nil, err
	}
	specs := make([]domain.AgentContainerSpec, 0, len(order))
	for _, c := range order {
		cs, err := s.agentContainerSpec(ctx, agentID, ws, nil, &c)
		if err != nil {
			return nil, err
		}
		specs = append(specs, cs)
	}
	return specs, nil
}
