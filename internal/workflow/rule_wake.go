// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RuleWake is a wake that a rule asks for.
type RuleWake struct {
	// WakeID is the same for every attempt of one rule run's action.
	WakeID  string
	AgentID string
	// Name is the wake's short name, Prompt the text of the turn it starts.
	Name, Prompt string
	// Rule is the rule's key, Event its trigger.
	Rule, Event string
	InstanceID  string
	// WorkItemID and StepID are empty for events without an item.
	WorkItemID, StepID string
}

// WithRuleWakes sets what queues the wakes of rules' wake actions. It returns
// domain.ErrAlreadyExists for a wake that is queued already. Returns s for
// chaining.
func (s *Service) WithRuleWakes(wake func(context.Context, RuleWake) error) *Service {
	s.ruleWakes = wake
	return s
}

// ruleWake queues a wake of the agent that the action names.
func (s *Service) ruleWake(ctx context.Context, inst *domain.WorkflowInstance, j *ruleJob, st *ruleRunState, i int, a *domain.RuleWake) (string, bool, error) {
	if s.ruleWakes == nil {
		return "waking agents is not configured", false, fmt.Errorf("%w: no agent wakes", domain.ErrInvalidState)
	}
	agent := strings.TrimSpace(domain.RenderRuleTemplate(a.AgentID, st.scope))
	if agent == "" {
		return "wake.agent_id is empty for this event", false, fmt.Errorf("%w: wake without an agent", domain.ErrValidation)
	}
	sum := sha256.Sum256([]byte("rule-wake\n" + inst.ID + "\n" + j.rule.Key + "\n" + j.ev.ID + "\n" + strconv.Itoa(i)))
	w := RuleWake{
		WakeID: "wak_" + hex.EncodeToString(sum[:12]), AgentID: s.NormalizeAssignee(ctx, agent),
		Name: "rule: " + j.rule.Key, Prompt: a.Prompt, Rule: j.rule.Key, Event: j.ev.Trigger, InstanceID: inst.ID,
	}
	if st.source != nil {
		w.WorkItemID, w.StepID = st.source.ID, st.source.CurrentStepID
	}
	if err := s.ruleWakes(ctx, w); err != nil && !errors.Is(err, domain.ErrAlreadyExists) {
		return "the wake of " + mdCode(agent, 100) + " could not be queued", ruleRetry(err), err
	}
	return "", false, nil
}
