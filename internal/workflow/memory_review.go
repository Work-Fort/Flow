// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// A memory review is a run of work items, one per reviewer, that the
// memory_review rule action creates in the rule's instance: agents, then teams
// (one owner each), then projects, then the organization. Each level is
// blocked_by the one below. Flow only orchestrates: it posts in the run's
// channel, mentioning the assignee, when an item is ready (at the start, or when its last blocker is
// done), once when an item takes too long, and a summary when the
// organization's item is done. The review itself is the agents' work in Hive.
//
// Who reviews what comes from Hive's directory when the run starts. An agent
// without memory gets no item, and that of a one-shot worker goes to its Lead,
// so that nobody waits for a review that no one does. Items that
// became ready without a post, because the chat failed or Flow stopped, are
// posted by the stale sweep.

// Item fields of a memory review.
const (
	reviewFieldRun      = "memory_review_run"
	reviewFieldLevel    = "memory_review_level"
	reviewFieldOwner    = "memory_review_owner"
	reviewFieldAssignee = "memory_review_assignee"
	reviewFieldAbove    = "memory_review_above"
	reviewFieldAccount  = "memory_review_account"
	reviewFieldReadyAt  = "memory_review_ready_at"
	reviewFieldLateAt   = "memory_review_late_at"
	// reviewFieldReadyError is why the last ready post failed.
	reviewFieldReadyError = "memory_review_ready_error"
)

// Transition keys a memory review's template has out of its first step.
const (
	reviewDone = "done"
	reviewSkip = "skip"
)

const (
	defaultReviewTimeout = 2 * time.Hour
	maxReviewTimeout     = 7 * 24 * time.Hour
	// reviewPostGrace is how old an item without a ready post must be before
	// the sweep posts it: a run that is starting links its items first.
	reviewPostGrace = 5 * time.Minute
)

var reviewLevels = []string{domain.MemoryReviewAgent, domain.MemoryReviewTeam, domain.MemoryReviewProject, domain.MemoryReviewOrg}

// memoryReviewConfig is memory_review of an instance's runtime config.
type memoryReviewConfig struct {
	// Channel is where the run is posted and discussed.
	Channel string `json:"channel"`
	// SkillDoc is the Hive document with the procedure.
	SkillDoc string `json:"skill_doc"`
	// Scope limits the run; empty is every team and project.
	Scope struct {
		// Org names the organization in the items.
		Org      string   `json:"org"`
		Projects []string `json:"projects"`
		Teams    []string `json:"teams"`
	} `json:"scope"`
	// SummaryOwner is the agent that reviews the organization's memory.
	SummaryOwner string `json:"summary_owner"`
	// TeamOwners are the agents that review a team's memory, by team slug or
	// ID. See teamReviewer for the teams it leaves out.
	TeamOwners map[string]string `json:"team_owners"`
	// Timeouts are Go durations by level; the default is 2h.
	Timeouts map[string]string `json:"timeouts"`
}

func parseMemoryReview(raw json.RawMessage) (memoryReviewConfig, error) {
	var c memoryReviewConfig
	bad := func(format string, args ...any) (memoryReviewConfig, error) {
		return c, fmt.Errorf("%w: runtime config: memory_review: %s", domain.ErrValidation, fmt.Sprintf(format, args...))
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return bad("%v", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return bad("more than one value")
	}
	c.Channel = strings.TrimPrefix(strings.TrimSpace(c.Channel), "#")
	c.SkillDoc = strings.TrimSpace(c.SkillDoc)
	c.SummaryOwner = strings.TrimPrefix(strings.TrimSpace(c.SummaryOwner), "@")
	words := []struct{ name, value string }{
		{"channel", c.Channel}, {"skill_doc", c.SkillDoc}, {"summary_owner", c.SummaryOwner},
	}
	for _, team := range slices.Sorted(maps.Keys(c.TeamOwners)) {
		if strings.TrimSpace(team) == "" {
			return bad("team_owners has an empty team")
		}
		c.TeamOwners[team] = strings.TrimPrefix(strings.TrimSpace(c.TeamOwners[team]), "@")
		words = append(words, struct{ name, value string }{"team_owners." + team, c.TeamOwners[team]})
	}
	for _, f := range words {
		if f.value == "" || strings.ContainsFunc(f.value, func(r rune) bool { return r <= ' ' || r == '`' }) {
			return bad("%s must be one word", f.name)
		}
	}
	for _, n := range append(slices.Clone(c.Scope.Projects), c.Scope.Teams...) {
		if strings.TrimSpace(n) == "" {
			return bad("scope has an empty name")
		}
	}
	for level, v := range c.Timeouts {
		if !slices.Contains(reviewLevels, level) {
			return bad("timeouts has no level %q (one of %s)", level, strings.Join(reviewLevels, ", "))
		}
		if d, err := time.ParseDuration(v); err != nil || d <= 0 || d > maxReviewTimeout {
			return bad("timeouts.%s must be a duration up to 168h, such as 2h", level)
		}
	}
	return c, nil
}

func (c memoryReviewConfig) timeout(level string) time.Duration {
	if d, err := time.ParseDuration(c.Timeouts[level]); err == nil && d > 0 {
		return d
	}
	return defaultReviewTimeout
}

// CheckInstanceMemoryReview refuses an invalid memory_review in a runtime config.
func (s *Service) CheckInstanceMemoryReview(configs []domain.IntegrationConfig) error {
	cfg, ok := runtimeConfig(&domain.WorkflowInstance{IntegrationConfigs: configs})
	if !ok || !hasMemoryReview(cfg) {
		return nil
	}
	_, err := parseMemoryReview(cfg.MemoryReview)
	return err
}

func hasMemoryReview(cfg runtimeInstanceConfig) bool {
	return len(cfg.MemoryReview) > 0 && string(cfg.MemoryReview) != "null"
}

// instanceMemoryReview returns the memory_review of inst; ErrNotFound without one.
func instanceMemoryReview(inst *domain.WorkflowInstance) (memoryReviewConfig, error) {
	cfg, ok := runtimeConfig(inst)
	if !ok || !hasMemoryReview(cfg) {
		return memoryReviewConfig{}, fmt.Errorf("%w: no memory_review in the instance's runtime config", domain.ErrNotFound)
	}
	return parseMemoryReview(cfg.MemoryReview)
}

// checkReviewTemplate refuses a template whose items a review can't use.
func checkReviewTemplate(tmpl *domain.WorkflowTemplate) (*domain.Step, error) {
	first, final := firstStep(tmpl), finalSteps(tmpl)
	for _, key := range []string{reviewDone, reviewSkip} {
		if tr := findTransition(tmpl, key); first == nil || tr == nil || tr.FromStepID != first.ID || !final[tr.ToStepID] {
			return nil, fmt.Errorf("%w: a memory review needs a template with the transitions done and skip from its first step to a final one, such as %s",
				domain.ErrValidation, BuiltinMemoryReviewTemplateID)
		}
	}
	return first, nil
}

// --- the tree of items ---

// reviewItem is one item of a run.
type reviewItem struct {
	id    string
	level string
	// ownerID and owner are whose memory is reviewed.
	ownerID, owner string
	assignee       domain.Principal
	// above is the username that gets the item when it takes too long.
	above    string
	blockers []string
}

// reviewFacts is what a plan needs to know about the agents besides Hive's
// directory.
type reviewFacts struct {
	// workers are the names one-shot workers run as (WorkerNames). They have no
	// session that could take a review.
	workers []string
	// empty holds the principals of the agents without any memory.
	empty map[string]bool
}

func (f reviewFacts) isWorker(p domain.Principal) bool {
	return slices.ContainsFunc(f.workers, func(n string) bool { return strings.EqualFold(n, p.Username) || n == p.Principal })
}

// reviewAgents returns the agents of t that Hive's principal directory has and
// that are enabled. A member it lacks is no agent any more.
func reviewAgents(t domain.DirectoryTeam, people map[string]domain.Principal) []domain.Principal {
	var out []domain.Principal
	for _, m := range t.Members {
		p, ok := people[m.Principal]
		if m.Kind != "agent" || !ok || !p.Enabled || p.Principal == "" {
			continue
		}
		p.Username = cmp.Or(p.Username, m.Username, p.Principal)
		out = append(out, p)
	}
	return out
}

func principalsByID(principals []domain.Principal) map[string]domain.Principal {
	out := make(map[string]domain.Principal, len(principals))
	for _, p := range principals {
		out[p.Principal] = p
	}
	return out
}

// planMemoryReview builds the items of a run, each after its blockers, and
// returns warnings about teams without a clear owner. An agent without memory
// has no item, and a worker's item goes to its Lead.
func planMemoryReview(run string, cfg memoryReviewConfig, teams []domain.DirectoryTeam, principals []domain.Principal, facts reviewFacts) ([]reviewItem, []string, error) {
	people := principalsByID(principals)
	var summary domain.Principal
	for _, p := range principals {
		if p.Kind == "agent" && (strings.EqualFold(p.Username, cfg.SummaryOwner) || p.Principal == cfg.SummaryOwner) {
			summary = p
		}
	}
	if summary.Principal == "" {
		return nil, nil, fmt.Errorf("%w: memory_review: summary_owner %q is not an agent in Hive's directory", domain.ErrValidation, cfg.SummaryOwner)
	}
	owners, err := reviewTeamOwners(cfg, teams, principals)
	if err != nil {
		return nil, nil, err
	}
	teams, err = reviewScope(cfg, teams)
	if err != nil {
		return nil, nil, err
	}

	var agentItems, teamItems, projectItems []reviewItem
	var orgBlockers, warnings []string
	agentItem := map[string]string{} // principal -> item ID
	found := false
	for _, t := range teams {
		agents := reviewAgents(t, people)
		found = found || len(agents) > 0
		leads := slices.DeleteFunc(slices.Clone(agents), func(p domain.Principal) bool { return !p.IsLead })
		var ids []string
		for _, a := range agents {
			if facts.empty[a.Principal] {
				continue
			}
			id, ok := agentItem[a.Principal]
			if !ok {
				id = reviewItemID(run, domain.MemoryReviewAgent, a.Principal, a.Principal)
				agentItem[a.Principal] = id
				above := reviewLead(a.Username, t.Projects, leads, summary)
				if above.Principal == a.Principal {
					above = summary
				}
				assignee := a
				if facts.isWorker(a) {
					assignee, above = above, summary
				}
				agentItems = append(agentItems, reviewItem{id: id, level: domain.MemoryReviewAgent, ownerID: a.Principal, owner: a.Username, assignee: assignee, above: above.Username})
			}
			ids = append(ids, id)
		}
		reviewer, ok := teamReviewer(t, owners, leads, summary)
		if !ok {
			warnings = append(warnings, fmt.Sprintf("the team %s has %d Leads and no owner, so its review went to %s; name one in %s before the next run",
				mdCode(cmp.Or(t.Slug, t.ID), 100), len(leads), mdCode(summary.Username, 100), mdCode("memory_review.team_owners", 40)))
		}
		// The ID leaves the reviewer out, so that a retry after a change of
		// owner doesn't make a second item.
		teamItem := reviewItemID(run, domain.MemoryReviewTeam, t.ID, "")
		teamItems = append(teamItems, reviewItem{id: teamItem, level: domain.MemoryReviewTeam, ownerID: t.ID, owner: cmp.Or(t.Slug, t.ID),
			assignee: reviewer, above: summary.Username, blockers: ids})
		for _, p := range t.Projects {
			id := reviewItemID(run, domain.MemoryReviewProject, p.ID, "")
			orgBlockers = append(orgBlockers, id)
			projectItems = append(projectItems, reviewItem{id: id, level: domain.MemoryReviewProject, ownerID: p.ID, owner: cmp.Or(p.Name, p.ID),
				assignee: reviewLead(p.Name, t.Projects, leads, summary), above: summary.Username, blockers: []string{teamItem}})
		}
		if len(t.Projects) == 0 {
			orgBlockers = append(orgBlockers, teamItem)
		}
	}
	if !found {
		return nil, nil, fmt.Errorf("%w: memory_review: the scope has no agents", domain.ErrValidation)
	}
	org := reviewItem{id: reviewItemID(run, domain.MemoryReviewOrg, "", ""), level: domain.MemoryReviewOrg, owner: cmp.Or(cfg.Scope.Org, "the organization"),
		assignee: summary, above: summary.Username, blockers: orgBlockers}
	return append(slices.Concat(agentItems, teamItems, projectItems), org), warnings, nil
}

// reviewTeamOwners resolves cfg.TeamOwners to agents by team ID. A team or
// agent Hive doesn't know is an error, as in reviewScope.
func reviewTeamOwners(cfg memoryReviewConfig, teams []domain.DirectoryTeam, principals []domain.Principal) (map[string]domain.Principal, error) {
	out := map[string]domain.Principal{}
	for _, name := range slices.Sorted(maps.Keys(cfg.TeamOwners)) {
		owner, key := cfg.TeamOwners[name], strings.TrimSpace(name)
		t := slices.IndexFunc(teams, func(t domain.DirectoryTeam) bool {
			return strings.EqualFold(t.ID, key) || strings.EqualFold(t.Slug, key)
		})
		if t < 0 {
			return nil, fmt.Errorf("%w: memory_review: team_owners: Hive has no team %q", domain.ErrValidation, name)
		}
		p := slices.IndexFunc(principals, func(p domain.Principal) bool {
			return p.Kind == "agent" && p.Enabled && (strings.EqualFold(p.Username, owner) || p.Principal == owner)
		})
		if p < 0 {
			return nil, fmt.Errorf("%w: memory_review: team_owners: %q, the owner of %q, is not an enabled agent in Hive's directory", domain.ErrValidation, owner, name)
		}
		if _, ok := out[teams[t].ID]; ok {
			return nil, fmt.Errorf("%w: memory_review: team_owners names the team %q twice", domain.ErrValidation, cmp.Or(teams[t].Slug, teams[t].ID))
		}
		out[teams[t].ID] = principals[p]
	}
	return out, nil
}

// teamReviewer returns the one agent that reviews t's memory: its configured
// owner, else the summary owner when it is a member, else the only Lead, else
// the summary owner. It reports false when several Leads leave the choice open.
func teamReviewer(t domain.DirectoryTeam, owners map[string]domain.Principal, leads []domain.Principal, summary domain.Principal) (domain.Principal, bool) {
	if o, ok := owners[t.ID]; ok {
		return o, true
	}
	if slices.ContainsFunc(t.Members, func(m domain.DirectoryMember) bool { return m.Kind == "agent" && m.Principal == summary.Principal }) {
		return summary, true
	}
	if len(leads) == 1 {
		return leads[0], true
	}
	return summary, len(leads) == 0
}

func reviewItemID(run, level, owner, reviewer string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{"memory_review", run, level, owner, reviewer}, "\n")))
	return "wi_" + hex.EncodeToString(sum[:6])
}

// reviewScope returns the teams in cfg's scope, with only the projects in it.
// A name Hive doesn't know is an error, so that a typo can't shrink a run.
func reviewScope(cfg memoryReviewConfig, all []domain.DirectoryTeam) ([]domain.DirectoryTeam, error) {
	var out []domain.DirectoryTeam
	foundTeams, foundProjects := map[string]bool{}, map[string]bool{}
	match := func(names []string, found map[string]bool, ids ...string) bool {
		hit := false
		for _, n := range names {
			if slices.ContainsFunc(ids, func(id string) bool { return strings.EqualFold(id, strings.TrimSpace(n)) }) {
				found[n], hit = true, true
			}
		}
		return hit
	}
	for _, t := range all {
		if len(cfg.Scope.Teams) > 0 && !match(cfg.Scope.Teams, foundTeams, t.ID, t.Slug) {
			continue
		}
		if len(cfg.Scope.Projects) > 0 {
			t.Projects = slices.DeleteFunc(slices.Clone(t.Projects), func(p domain.DirectoryProject) bool {
				return !match(cfg.Scope.Projects, foundProjects, p.ID, p.Name)
			})
			if len(t.Projects) == 0 && len(cfg.Scope.Teams) == 0 {
				continue
			}
		}
		out = append(out, t)
	}
	for _, n := range cfg.Scope.Teams {
		if !foundTeams[n] {
			return nil, fmt.Errorf("%w: memory_review: Hive has no team %q", domain.ErrValidation, n)
		}
	}
	for _, n := range cfg.Scope.Projects {
		if !foundProjects[n] {
			return nil, fmt.Errorf("%w: memory_review: Hive has no project %q in the teams of the scope", domain.ErrValidation, n)
		}
	}
	return out, nil
}

// reviewLead returns the Lead for name, a project or an agent: the only Lead of
// the team, or the one whose <project>-<role> name has the same project. Hive's
// directory doesn't say who reports to whom; without a match it is fallback.
func reviewLead(name string, projects []domain.DirectoryProject, leads []domain.Principal, fallback domain.Principal) domain.Principal {
	if len(leads) == 1 {
		return leads[0]
	}
	project := func(n string) string {
		best := ""
		for _, p := range projects {
			if (n == p.Name || strings.HasPrefix(n, p.Name+"-")) && len(p.Name) > len(best) {
				best = p.Name
			}
		}
		return best
	}
	if want := project(name); want != "" {
		for _, l := range leads {
			if project(l.Username) == want {
				return l
			}
		}
	}
	return fallback
}

// --- the action ---

// WithTeamDirectory sets where memory reviews read Hive's teams. Returns s for
// chaining.
func (s *Service) WithTeamDirectory(d domain.TeamDirectory) *Service {
	s.teamDirectory = d
	return s
}

// TeamDirectory returns Hive's team directory, or nil when none is configured.
func (s *Service) TeamDirectory() domain.TeamDirectory { return s.teamDirectory }

// WithAgentMemory sets where memory reviews see which agents have no memory.
// Without it every agent gets a review. Returns s for chaining.
func (s *Service) WithAgentMemory(m domain.AgentMemorySource) *Service {
	s.agentMemory = m
	return s
}

// agentsWithoutMemory returns the principals of the agents in cfg's scope that
// have no memory document at all. An agent whose memory Flow can't see is not
// among them; the warning names those that Hive refused to show.
func (s *Service) agentsWithoutMemory(ctx context.Context, cfg memoryReviewConfig, teams []domain.DirectoryTeam, principals []domain.Principal) (map[string]bool, []string, error) {
	if s.agentMemory == nil {
		return nil, nil, nil
	}
	teams, err := reviewScope(cfg, teams)
	if err != nil {
		return nil, nil, err
	}
	people := principalsByID(principals)
	empty, seen := map[string]bool{}, map[string]bool{}
	var names, unknown []string
	var cause error
	for _, t := range teams {
		for _, a := range reviewAgents(t, people) {
			if seen[a.Principal] {
				continue
			}
			seen[a.Principal] = true
			readable, unreadable, err := s.agentMemory.AgentMemory(ctx, a.Principal)
			switch {
			case errors.Is(err, domain.ErrPermissionDenied), errors.Is(err, domain.ErrNotFound):
				unknown, cause = append(unknown, mdCode(a.Username, 100)), err
			case err != nil:
				return nil, nil, err
			case readable == 0 && unreadable == 0:
				empty[a.Principal] = true
				names = append(names, a.Username)
			}
		}
	}
	if len(names) > 0 {
		log.Info("memory review: agents without memory are skipped", "agents", names)
	}
	if len(unknown) == 0 {
		return empty, nil, nil
	}
	return empty, []string{fmt.Sprintf("Hive did not show Flow the memory of %s, so they have a review even if there is nothing in it; Flow needs %s in Hive: %s",
		reviewNames(unknown), mdCode("memory:read", 20), mdCode(cause.Error(), 300))}, nil
}

// ruleMemoryReview creates the items of a memory review and posts the ones that
// are ready. A retry finds what an earlier attempt created and posted.
func (s *Service) ruleMemoryReview(ctx context.Context, inst *domain.WorkflowInstance, j *ruleJob, st *ruleRunState) (string, bool, error) {
	fail := func(what string, err error) (string, bool, error) {
		return what + ": " + mdCode(err.Error(), 300), ruleRetry(err), err
	}
	cfg, err := instanceMemoryReview(inst)
	if err != nil {
		return fail("the memory review is not set up", err)
	}
	if s.chat == nil {
		return "no chat provider is configured", false, fmt.Errorf("%w: no chat provider", domain.ErrInvalidState)
	}
	if s.teamDirectory == nil || s.principals == nil {
		return "Hive is not configured", false, fmt.Errorf("%w: a memory review needs Hive's directory", domain.ErrInvalidState)
	}
	tmpl, err := s.store.GetTemplate(ctx, inst.TemplateID)
	if err != nil {
		return "the instance's template could not be read", ruleRetry(err), err
	}
	first, err := checkReviewTemplate(tmpl)
	if err != nil {
		return fail("the instance can't hold a memory review", err)
	}
	principals, err := s.principals.ListPrincipals(ctx)
	if err != nil {
		return fail("Hive's agents could not be read", err)
	}
	teams, err := s.teamDirectory.ListTeams(ctx)
	if err != nil {
		return fail("Hive's teams could not be read", err)
	}
	workers, err := s.WorkerNames(ctx)
	if err != nil {
		return fail("the names of Flow's workers could not be read", err)
	}
	empty, unseen, err := s.agentsWithoutMemory(ctx, cfg, teams, principals)
	if err != nil {
		return fail("the agents' memory could not be read", err)
	}
	run := j.origin.RunID
	plan, warnings, err := planMemoryReview(run, cfg, teams, principals, reviewFacts{workers: workers, empty: empty})
	if err != nil {
		return fail("the memory review could not be planned", err)
	}
	warnings = append(unseen, warnings...)

	account, _ := j.scope["account"].(string)
	items := make([]*domain.WorkItem, len(plan))
	for i, p := range plan {
		w, err := s.store.GetWorkItem(ctx, p.id)
		if errors.Is(err, domain.ErrNotFound) {
			w = &domain.WorkItem{
				ID: p.id, InstanceID: inst.ID, CurrentStepID: first.ID, Priority: domain.PriorityNormal,
				Title:           cleanText(fmt.Sprintf("Memory review (%s): %s", p.level, p.owner), 200),
				Description:     reviewDescription(cfg, p),
				AssignedAgentID: p.assignee.Principal,
				Fields: mustMarshalJSON(map[string]string{
					reviewFieldRun: run, reviewFieldLevel: p.level, reviewFieldOwner: p.owner,
					reviewFieldAssignee: p.assignee.Username, reviewFieldAbove: p.above, reviewFieldAccount: account,
				}),
			}
			if err = s.store.CreateWorkItem(ctx, w); err == nil {
				s.wakeAssignee(ctx, inst, w)
				s.emitRuleEvent(ctx, inst, itemCreatedEvent(w))
			}
		}
		if err != nil {
			return "a work item of the memory review could not be saved", ruleRetry(err), err
		}
		for _, b := range p.blockers {
			if err := s.LinkItems(ctx, p.id, b, domain.LinkTypeBlockedBy); err != nil {
				return "the items of the memory review could not be linked", ruleRetry(err), err
			}
		}
		items[i] = w
		st.setCreated(s.itemScope(ctx, w), w, j.run)
	}
	var ready []*domain.WorkItem
	for i, p := range plan {
		// A retry may find items that moved on without a post.
		if len(p.blockers) == 0 && items[i].CurrentStepID == first.ID {
			ready = append(ready, items[i])
		}
	}
	st.warnings = slices.Concat(st.warnings, s.postReviewsReady(ctx, inst, cfg, j.run, ready), warnings)
	return "", false, nil
}

// postReviewsReady posts the ready items of a starting run. An item that can't
// be posted doesn't stop the others: it is tried at most ruleAttempts times,
// keeps the reason in a field, and is returned as a warning. The stale sweep
// and a retry of the run post it later.
func (s *Service) postReviewsReady(ctx context.Context, inst *domain.WorkflowInstance, cfg memoryReviewConfig, run *domain.RuleRun, ready []*domain.WorkItem) []string {
	failed := map[string]error{}
	todo := ready
	for attempt := 1; attempt <= ruleAttempts && len(todo) > 0; attempt++ {
		if attempt > 1 {
			time.Sleep(s.rules.delay(attempt - 1))
		}
		run.Attempts = max(run.Attempts, attempt)
		var again []*domain.WorkItem
		for i, w := range todo {
			err := s.postReviewReady(ctx, inst, cfg, w)
			if err == nil {
				delete(failed, w.ID)
				continue
			}
			failed[w.ID] = err
			log.Warn("memory review: item not posted", "work_item", w.ID, "event", run.EventID, "attempt", attempt, "err", err)
			if ruleRetry(err) {
				again = append(again, w)
			}
			if chatTimedOut(err) {
				// Don't wait for the timeout of every other item too.
				for _, rest := range todo[i+1:] {
					failed[rest.ID] = err
				}
				again = append(again, todo[i+1:]...)
				break
			}
		}
		todo = again
	}
	var warnings []string
	for _, w := range ready {
		err := failed[w.ID]
		if err == nil {
			continue
		}
		s.setReadyError(ctx, w, err)
		warnings = append(warnings, fmt.Sprintf("the ready message of %s for %s to %s could not be posted: %s",
			mdCode(w.ID, 40), mdCode(reviewField(w, reviewFieldAssignee), 100), mdCode(cfg.Channel, 60), postReason(err)))
	}
	return warnings
}

// setReadyError records on w why its ready post failed.
func (s *Service) setReadyError(ctx context.Context, w *domain.WorkItem, cause error) {
	reason := postReason(cause)
	if reviewField(w, reviewFieldReadyError) == reason {
		return
	}
	if _, err := s.PatchWorkItem(ctx, w.ID, &domain.WorkItemPatch{
		FieldsPatch: map[string]json.RawMessage{reviewFieldReadyError: mustMarshalJSON(reason)}}); err != nil {
		log.Warn("memory review: failed post not recorded", "work_item", w.ID, "err", err)
	}
}

// reviewDescription is what the reviewer has to do.
func reviewDescription(cfg memoryReviewConfig, p reviewItem) string {
	scope, task := p.level+" "+mdCode(p.owner, 100), ""
	review := "hive memory review --level " + p.level
	switch p.level {
	case domain.MemoryReviewAgent:
		task = "Review your own memory: remove duplicates and stale notes, resolve contradictions in favour of the newer rule, and propose what belongs to the team."
		if p.assignee.Principal != p.ownerID {
			task = fmt.Sprintf("Review the memory of %s, whose one-shot workers can't do it themselves: remove duplicates and stale notes, resolve contradictions in favour of the newer rule, and propose what belongs to the team.", mdCode(p.owner, 100))
		}
	case domain.MemoryReviewTeam:
		task = "Review the team's memory together with its agents' memory. A rule that two or more agents hold moves up to the team, and the copies are removed. Answer the agents' proposals."
	case domain.MemoryReviewProject:
		task = "Review the project's memory together with its agents' memory. A rule that several of them hold moves up to the project, and the copies are removed. Answer the teams' proposals."
	case domain.MemoryReviewOrg:
		scope = mdCode(p.owner, 100)
		task = "Merge the rules that two or more teams share into one general rule, and remove the copies below. Answer the open proposals. When this item is done, Flow posts the summary of the run."
	}
	if p.ownerID != "" {
		review += " --owner " + p.ownerID
	}
	return fmt.Sprintf(`%s

- **Level:** %s
- **Scope:** %s
- **Procedure:** the skill %s (%s)
- **Channel:** #%s. Post your proposals there before you write to team, project or organization memory; the level above answers there.

Commands:
- List what to review: %s (add %s for the text; MCP tool %s). Documents you can't read are counted, not listed.
- Mark a rule that a person gave: %s. Never delete a document with given_by, or move it down, on your own judgment. Flag conflicting ones instead.
- Record where a promoted rule came from: %s (repeatable, replaces the list), or %s to append.

When you are finished, with your own counts:
`+"```sh\nflow items transition %s --transition %s --report \"merged=0 promoted=0 corrected=0 deleted=0 flagged=0\"\n```",
		task, p.level, scope, mdCode(cfg.SkillDoc, 100), mdCode("hive memory get "+cfg.SkillDoc, 200), cfg.Channel,
		mdCode(review, 300), mdCode("--content", 20), mdCode("review_memory", 20),
		mdCode("hive memory mark <doc> --given-by <person>", 100),
		mdCode("hive memory mark <doc> --from <level>:<owner-id>:<doc-id>", 100), mdCode("--add-from", 20),
		p.id, reviewDone)
}

// --- posts ---

func reviewField(w *domain.WorkItem, name string) string { return stringField(w.Fields, name) }

func (s *Service) setReviewField(ctx context.Context, w *domain.WorkItem, name string, at time.Time) error {
	_, err := s.PatchWorkItem(ctx, w.ID, &domain.WorkItemPatch{
		FieldsPatch: map[string]json.RawMessage{name: mustMarshalJSON(at.UTC().Format(time.RFC3339Nano))}})
	return err
}

// postReviewReady tells the assignee once that the item is ready. The mention
// wakes a sleeping agent.
func (s *Service) postReviewReady(ctx context.Context, inst *domain.WorkflowInstance, cfg memoryReviewConfig, w *domain.WorkItem) error {
	w, err := s.store.GetWorkItem(ctx, w.ID)
	if err != nil {
		return err
	}
	if reviewField(w, reviewFieldReadyAt) != "" {
		return nil
	}
	if s.chat == nil {
		return fmt.Errorf("%w: no chat provider", domain.ErrInvalidState)
	}
	text := fmt.Sprintf("💤 Nap time: %s %s is ready for you. Read it with %s and follow the skill %s.",
		mdCode(w.ID, 40), cleanText(w.Title, 200), mdCode("flow items get "+w.ID, 80), mdCode(cfg.SkillDoc, 100))
	if _, err := s.postNotice(ctx, inst, domain.ChatNotice{
		Channel: cfg.Channel, Content: text, Mentions: toHandles(reviewField(w, reviewFieldAssignee)),
		IdempotencyKey: noticeKey("memory-review-ready:"+w.ID, cfg.Channel),
	}, map[string]any{"work_item_id": w.ID}); err != nil {
		return err
	}
	patch := map[string]json.RawMessage{reviewFieldReadyAt: mustMarshalJSON(time.Now().UTC().Format(time.RFC3339Nano))}
	if reviewField(w, reviewFieldReadyError) != "" {
		patch[reviewFieldReadyError] = json.RawMessage("null")
	}
	_, err = s.PatchWorkItem(ctx, w.ID, &domain.WorkItemPatch{FieldsPatch: patch})
	return err
}

// reviewUnblocked posts, in the background, an item of a memory review whose
// last blocker is done.
func (s *Service) reviewUnblocked(ctx context.Context, inst *domain.WorkflowInstance, w *domain.WorkItem) {
	if reviewField(w, reviewFieldRun) == "" {
		return
	}
	cfg, err := instanceMemoryReview(inst)
	if err != nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	s.rules.wg.Go(func() {
		if err := s.postReviewReady(ctx, inst, cfg, w); err != nil {
			log.Warn("memory review: item not posted; the stale sweep tries again", "work_item", w.ID, "err", err)
			s.setReadyError(ctx, w, err)
		}
	})
}

// sweepMemoryReview posts, once each, the review items of inst that take too
// long, and those that are ready but were never posted.
func (s *Service) sweepMemoryReview(ctx context.Context, inst *domain.WorkflowInstance, now time.Time) error {
	cfg, err := instanceMemoryReview(inst)
	if errors.Is(err, domain.ErrNotFound) || s.chat == nil {
		return nil
	}
	if err != nil {
		return err
	}
	tmpl, err := s.store.GetTemplate(ctx, inst.TemplateID)
	if err != nil {
		return err
	}
	first := firstStep(tmpl)
	if first == nil {
		return nil
	}
	items, err := s.store.ListWorkItems(ctx, inst.ID, first.ID, "", "")
	if err != nil {
		return err
	}
	var graph *domain.BlockGraph
	var refused []error
	for _, w := range items {
		if reviewField(w, reviewFieldRun) == "" {
			continue
		}
		ready, err := time.Parse(time.RFC3339Nano, reviewField(w, reviewFieldReadyAt))
		if err != nil {
			if now.Sub(w.CreatedAt) < reviewPostGrace {
				continue
			}
			if graph == nil {
				if graph, err = s.store.GetBlockGraph(ctx); err != nil {
					return err
				}
			}
			open, err := s.openBlockers(ctx, graph, &itemFinality{s: s}, w.ID)
			if err != nil {
				return err
			}
			if len(open) == 0 {
				if err := s.postReviewReady(ctx, inst, cfg, w); err != nil {
					s.setReadyError(ctx, w, err)
					// The service answered: it may take the next item's post.
					if ce := (*domain.ChatError)(nil); errors.As(err, &ce) {
						refused = append(refused, fmt.Errorf("work item %s: %w", w.ID, err))
						continue
					}
					return err
				}
			}
			continue
		}
		limit := cfg.timeout(reviewField(w, reviewFieldLevel))
		if now.Sub(ready) < limit || reviewField(w, reviewFieldLateAt) != "" {
			continue
		}
		text := fmt.Sprintf("⏰ %s %s of %s isn't done after %s. Check on it, or skip it so that the levels above can go on: %s",
			mdCode(w.ID, 40), cleanText(w.Title, 200), mdCode(reviewField(w, reviewFieldAssignee), 100), limit,
			mdCode(fmt.Sprintf("flow items transition %s --transition %s --reason \"<why>\"", w.ID, reviewSkip), 200))
		if _, err := s.postNotice(ctx, inst, domain.ChatNotice{
			Channel: cfg.Channel, Content: text, Mentions: toHandles(reviewField(w, reviewFieldAbove)),
			IdempotencyKey: noticeKey("memory-review-late:"+w.ID, cfg.Channel),
		}, map[string]any{"work_item_id": w.ID}); err != nil {
			return err
		}
		if err := s.setReviewField(ctx, w, reviewFieldLateAt, now); err != nil {
			return err
		}
	}
	return errors.Join(refused...)
}

// --- summary ---

var (
	reviewCounts   = []string{"merged", "promoted", "corrected", "deleted", "flagged"}
	reviewCountExp = regexp.MustCompile(`(?i)\b(merged|promoted|corrected|deleted|flagged)\b[^\w\n]{1,5}(\d{1,6})\b`)
)

// parseReviewCounts reads counts such as "merged=3 deleted: 2" from a report;
// the first of each name wins.
func parseReviewCounts(report string) map[string]int {
	out := map[string]int{}
	for _, m := range reviewCountExp.FindAllStringSubmatch(report, -1) {
		name := strings.ToLower(m[1])
		if _, ok := out[name]; !ok {
			out[name], _ = strconv.Atoi(m[2])
		}
	}
	return out
}

// reviewFinished posts, in the background, the summary of a run whose
// organization item reached a final step.
func (s *Service) reviewFinished(ctx context.Context, inst *domain.WorkflowInstance, org *domain.WorkItem) {
	if reviewField(org, reviewFieldRun) == "" || reviewField(org, reviewFieldLevel) != domain.MemoryReviewOrg || s.chat == nil {
		return
	}
	cfg, err := instanceMemoryReview(inst)
	if err != nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	s.rules.wg.Go(func() {
		var err error
		for attempt := 1; attempt <= ruleAttempts; attempt++ {
			if attempt > 1 {
				time.Sleep(s.rules.delay(attempt - 1))
			}
			if err = s.postReviewSummary(ctx, inst, cfg, org); err == nil {
				return
			}
		}
		log.Error("memory review: summary not posted", "work_item", org.ID, "err", err)
	})
}

func (s *Service) postReviewSummary(ctx context.Context, inst *domain.WorkflowInstance, cfg memoryReviewConfig, org *domain.WorkItem) error {
	tmpl, err := s.store.GetTemplate(ctx, inst.TemplateID)
	if err != nil {
		return err
	}
	items, err := s.store.ListWorkItems(ctx, inst.ID, "", "", "")
	if err != nil {
		return err
	}
	final := finalSteps(tmpl)
	total, reviewed := map[string]int{}, map[string]int{}
	var skipped, open, silent []string
	for _, w := range items {
		if reviewField(w, reviewFieldRun) != reviewField(org, reviewFieldRun) {
			continue
		}
		level := reviewField(w, reviewFieldLevel)
		name := level + " " + mdCode(reviewField(w, reviewFieldOwner), 100)
		if level == domain.MemoryReviewTeam {
			name += " (" + mdCode(reviewField(w, reviewFieldAssignee), 100) + ")"
		}
		if !final[w.CurrentStepID] {
			open = append(open, name)
			continue
		}
		hist, err := s.store.GetTransitionHistory(ctx, w.ID)
		if err != nil {
			return err
		}
		var last *domain.TransitionHistory
		for _, h := range hist {
			if h.ToStepID == w.CurrentStepID && (last == nil || h.Timestamp.After(last.Timestamp)) {
				last = h
			}
		}
		if last == nil {
			open = append(open, name)
			continue
		}
		if tr := findTransition(tmpl, last.TransitionID); tr != nil && tr.Key == reviewSkip {
			skipped = append(skipped, name)
			continue
		}
		reviewed[level]++
		counts := parseReviewCounts(last.Report)
		if len(counts) == 0 {
			silent = append(silent, name)
		}
		for k, n := range counts {
			total[k] += n
		}
	}
	text := "🌅 The memory review"
	if a := reviewField(org, reviewFieldAccount); a != "" {
		text += " after the quota reset of " + mdCode(a, 100)
	}
	text += " is finished."
	var parts []string
	for _, k := range reviewCounts {
		parts = append(parts, fmt.Sprintf("%s %d", k, total[k]))
	}
	text += "\n- Memories: " + strings.Join(parts, ", ")
	parts = nil
	for _, l := range reviewLevels {
		parts = append(parts, fmt.Sprintf("%s %d", l, reviewed[l]))
	}
	text += "\n- Reviews done: " + strings.Join(parts, ", ")
	for _, l := range []struct {
		label string
		names []string
	}{{"Skipped", skipped}, {"Not finished", open}, {"Done without counts in the report", silent}} {
		if len(l.names) > 0 {
			text += "\n- " + l.label + ": " + reviewNames(l.names)
		}
	}
	_, err = s.postNotice(ctx, inst, domain.ChatNotice{
		Channel: cfg.Channel, Content: truncate(text, ruleMaxText), IdempotencyKey: noticeKey("memory-review-summary:"+org.ID, cfg.Channel),
	}, map[string]any{"work_item_id": org.ID})
	return err
}

// reviewNames lists at most 10 names, sorted, and how many more there are.
func reviewNames(names []string) string {
	slices.Sort(names)
	const most = 10
	if len(names) > most {
		return strings.Join(names[:most], ", ") + fmt.Sprintf(" and %d more", len(names)-most)
	}
	return strings.Join(names, ", ")
}
