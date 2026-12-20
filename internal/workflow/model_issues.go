// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/liveness"
)

// Rules on hive.model_issue fire once per Hive model issue. Flow reads Hive's
// GET /v1/model-issues on an interval, and only while an active instance has
// an enabled rule with the trigger. The event ID is the issue's ID, so the
// claim in rule_runs makes an issue post once, also across restarts, and an
// issue that leaves the list and returns with the same ID posts nothing. Runs
// are never pruned. A read that fails is never an empty list: nothing is
// posted and the next interval tries again.

const (
	// DefaultModelIssueInterval is how often Hive's model issues are read.
	DefaultModelIssueInterval = 5 * time.Minute
	// modelIssueMax bounds the issues of one read.
	modelIssueMax = 500
	// modelIssueMaxAffected bounds the names in the affected field.
	modelIssueMaxAffected = 10
)

// modelIssueState is the source and what its last read looked like.
type modelIssueState struct {
	src domain.ModelIssueSource
	mu  sync.Mutex
	// state is the kind of the last read, so a failure is logged once per change.
	state string
}

// seen records the state of a read and reports whether it changed.
func (m *modelIssueState) seen(state string) (previous string, changed bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	previous = m.state
	m.state = state
	return previous, previous != state
}

// RunModelIssues reads Hive's model issues every interval until ctx ends; 0
// turns it off.
func (s *Service) RunModelIssues(ctx context.Context, interval time.Duration) {
	s.loops.Add(liveness.ModelIssues, interval, liveness.DefaultGrace)
	if interval <= 0 {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		s.PollModelIssues(ctx)
		s.loops.Beat(liveness.ModelIssues)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// PollModelIssues fires the hive.model_issue rules of every active instance
// for the issues Hive lists now. Without such a rule it doesn't ask Hive.
func (s *Service) PollModelIssues(ctx context.Context) {
	list, err := s.store.ListInstances(ctx, "")
	if err != nil {
		log.Warn("rules: model issues not checked", "err", err)
		return
	}
	var insts []*domain.WorkflowInstance
	for _, li := range list {
		if li.Status != domain.InstanceStatusActive || len(rulesOn(li, domain.TriggerHiveModelIssue)) == 0 {
			continue
		}
		// ListInstances leaves out IntegrationConfigs; posts need them.
		full, err := s.store.GetInstance(ctx, li.ID)
		if err != nil {
			log.Warn("rules: model issues not checked for instance", "instance", li.ID, "err", err)
			continue
		}
		insts = append(insts, full)
	}
	if len(insts) == 0 {
		return
	}
	issues, err := s.readModelIssues(ctx)
	if err != nil {
		state, msg := modelIssueFailure(err)
		if _, changed := s.modelIssues.seen(state); changed {
			log.Warn("rules: Hive's model issues not read; nothing is posted, trying again at the next interval", "reason", msg, "err", err)
		}
		return
	}
	if prev, changed := s.modelIssues.seen("ok"); changed && prev != "" {
		log.Info("rules: Hive's model issues are read again")
	}
	for i := range issues {
		ev, ok := modelIssueEvent(&issues[i])
		if !ok {
			continue
		}
		for _, inst := range insts {
			launch, err := s.fireRules(ctx, inst, ev, "")
			if err != nil {
				log.Error("rules: could not claim a model issue run", "instance", inst.ID, "issue", ev.ID, "err", err)
				continue
			}
			if launch != nil {
				launch()
			}
		}
	}
}

func (s *Service) readModelIssues(ctx context.Context) ([]domain.ModelIssue, error) {
	if s.modelIssues.src == nil {
		return nil, errNoModelIssueSource
	}
	issues, err := s.modelIssues.src.ListModelIssues(ctx)
	if err != nil {
		return nil, err
	}
	if len(issues) > modelIssueMax {
		log.Warn("rules: Hive lists more model issues than Flow reads", "issues", len(issues), "max", modelIssueMax)
		issues = issues[:modelIssueMax]
	}
	return issues, nil
}

var errNoModelIssueSource = errors.New("Hive is not configured")

// modelIssueFailure names the kind of a failed read and says it plainly.
func modelIssueFailure(err error) (state, msg string) {
	switch {
	case errors.Is(err, errNoModelIssueSource):
		return "not_configured", "Hive is not configured"
	case errors.Is(err, domain.ErrNotFound):
		return "not_found", "this Hive is too old for GET /v1/model-issues"
	case errors.Is(err, domain.ErrPermissionDenied):
		return "denied", "Hive refused the read; service-flow needs a global profile:resolve"
	case errors.Is(err, domain.ErrRuntimeUnavailable):
		return "unreachable", "Hive could not be reached or failed"
	}
	return "error", "Hive's answer could not be used"
}

// modelIssueEvent turns an issue into a rule event; false for one without an
// ID, which can't be told from another.
func modelIssueEvent(in *domain.ModelIssue) (ruleEvent, bool) {
	id := strings.TrimSpace(in.ID)
	if id == "" || len(id) > 200 {
		log.Warn("rules: model issue without a usable ID skipped", "account", cleanText(in.Account, 100), "model", cleanText(in.Model, 100))
		return ruleEvent{}, false
	}
	reason := inertName(in.Reason, 40)
	switch in.Reason {
	case domain.ModelIssueUnavailable, domain.ModelIssueHidden:
		reason = in.Reason
	}
	agents, teams := len(in.Agents), len(in.Teams)
	inheriting := 0
	for _, t := range in.Teams {
		inheriting += max(t.InheritingAgents, 0)
	}
	account, model := inertName(in.Account, 100), inertName(in.Model, 200)
	// At stays zero (now): a cooldown counted from Since, which never changes,
	// would hold an issue back at every read, for good.
	return ruleEvent{
		ID: id, Trigger: domain.TriggerHiveModelIssue, Subject: account + "/" + model,
		Fields: map[string]any{
			"account": account, "model": model, "reason": reason,
			"since":       formatModelIssueSince(in.Since),
			"agent_count": agents + inheriting, "team_count": teams,
			"affected": modelIssueAffected(in),
			"url":      safeURL(in.URL, ""),
			"title":    inertName(cmp.Or(strings.TrimSpace(in.DisplayName), in.Model), 200),
		},
	}, true
}

func formatModelIssueSince(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// inertName cleans a name from Hive like other event fields and makes any
// mention in it inert (@ becomes a full-width ＠), so that it can't ping anyone.
func inertName(s string, n int) string {
	return strings.ReplaceAll(cleanText(s, n), "@", "＠")
}

// modelIssueAffected lists who is affected, one line, bounded: the agents that
// chose the model, then the teams, and "and N more" for the rest. Names are
// inline code, so that links and mentions in them stay inert.
func modelIssueAffected(in *domain.ModelIssue) string {
	var parts []string
	for _, a := range in.Agents {
		parts = append(parts, "agent "+mdCode(inertName(a.Name, 60), 60))
	}
	for _, t := range in.Teams {
		p := "team " + mdCode(inertName(t.Name, 60), 60)
		if t.InheritingAgents > 0 {
			p += " (" + strconv.Itoa(t.InheritingAgents) + " agents)"
		}
		parts = append(parts, p)
	}
	if len(parts) > modelIssueMaxAffected {
		more := len(parts) - modelIssueMaxAffected
		parts = append(parts[:modelIssueMaxAffected], fmt.Sprintf("and %d more", more))
	}
	return strings.Join(parts, ", ")
}
