// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// InstanceRule is an instance rule: when its trigger (On) happens and its filter
// (When) passes, Flow runs its actions (Do) in order, once per trigger
// event. Rules run as the instance's service identity.
type InstanceRule struct {
	// Key is the rule's stable identity, unique within its instance.
	Key string `json:"key" yaml:"key"`
	// On is the trigger, such as "upstream.release.ready",
	// "upstream.pull_request.*", "item.entered_step" or "schedule"; see
	// RuleTriggers.
	On string `json:"on" yaml:"on"`
	// Schedule is the 5-field cron expression (UTC) of an "on: schedule"
	// rule. The rule runs at most once per slot.
	Schedule string `json:"schedule,omitempty" yaml:"schedule,omitempty"`
	// When is an optional CEL filter over the event (see RuleFilterVars).
	When string `json:"when,omitempty" yaml:"when,omitempty"`
	// Vars are constants the filter and the templates can use by name.
	Vars map[string]string `json:"vars,omitempty" yaml:"vars,omitempty"`
	// Do are the actions, run in order. A failed action ends the run.
	Do []RuleAction `json:"do" yaml:"do"`
	// FailureNotice is the template of the notice posted to the instance's
	// channel when a run fails; {{error}} is the reason. Empty uses a
	// generic notice.
	FailureNotice string `json:"failure_notice,omitempty" yaml:"failure_notice,omitempty"`
	// Cooldown is the least time between two runs of the rule for the same
	// subject (a Go duration such as "6h"): the source item, or for
	// instance.idle the top ready item. Empty has no cooldown.
	Cooldown string `json:"cooldown,omitempty" yaml:"cooldown,omitempty"`
	// After is how long an item must go without activity before an
	// item.stale rule fires (a Go duration such as "24h"); item.stale only.
	After string `json:"after,omitempty" yaml:"after,omitempty"`
	// Floor is the active work in progress below which instance.idle
	// fires; instance.idle only. 0 is DefaultIdleFloor.
	Floor int `json:"floor,omitempty" yaml:"floor,omitempty"`
	// Disabled turns the rule off. A disabled rule with a preset's key
	// turns the preset off; it needs nothing but its key.
	Disabled bool `json:"disabled,omitempty" yaml:"disabled,omitempty"`

	// Preset names the built-in preset the rule was converted from (such
	// as "release_hook"). Presets are never stored or declared.
	Preset string `json:"-" yaml:"-"`
}

// RuleAction is one action of a rule: exactly one of its kinds is set.
type RuleAction struct {
	CreateItem   *RuleCreateItem   `json:"create_item,omitempty" yaml:"create_item,omitempty"`
	Transition   *RuleTransition   `json:"transition,omitempty" yaml:"transition,omitempty"`
	UpdateFields *RuleUpdateFields `json:"update_fields,omitempty" yaml:"update_fields,omitempty"`
	Post         *RulePost         `json:"post,omitempty" yaml:"post,omitempty"`
	Link         *RuleLink         `json:"link,omitempty" yaml:"link,omitempty"`
	GateCard     *RuleGateCard     `json:"gate_card,omitempty" yaml:"gate_card,omitempty"`
	// RestartWorker starts the source item's worker again.
	RestartWorker *RuleRestartWorker `json:"restart_worker,omitempty" yaml:"restart_worker,omitempty"`
	// MemoryReview starts a memory review in the rule's instance.
	MemoryReview *RuleMemoryReview `json:"memory_review,omitempty" yaml:"memory_review,omitempty"`
	// Wake wakes an agent.
	Wake *RuleWake `json:"wake,omitempty" yaml:"wake,omitempty"`
	// Optional actions don't fail the run when they fail.
	Optional bool `json:"optional,omitempty" yaml:"optional,omitempty"`
}

// RuleCreateItem creates a work item at the first step of an instance's
// template. Its ID derives from the rule and the event, so a replay or a
// retry finds the item it already created.
type RuleCreateItem struct {
	// Instance is the target instance's key; empty is the rule's own
	// instance. Another instance must list this one in accepts_items_from.
	Instance    string            `json:"instance,omitempty" yaml:"instance,omitempty"`
	Title       string            `json:"title" yaml:"title"`
	Description string            `json:"description,omitempty" yaml:"description,omitempty"`
	Priority    string            `json:"priority,omitempty" yaml:"priority,omitempty"`
	Fields      map[string]string `json:"fields,omitempty" yaml:"fields,omitempty"`
}

// RuleTransition moves an item through a transition (by key or ID).
type RuleTransition struct {
	// Item is "source" (default), "created" or "linked": the items linked
	// to the source item (of LinkType, if set) that are at the
	// transition's from-step.
	Item       string `json:"item,omitempty" yaml:"item,omitempty"`
	Transition string `json:"transition" yaml:"transition"`
	LinkType   string `json:"link_type,omitempty" yaml:"link_type,omitempty"`
}

// RuleUpdateFields merges templated fields into an item's fields.
type RuleUpdateFields struct {
	// Item is "source" (default), "created" or "linked".
	Item     string            `json:"item,omitempty" yaml:"item,omitempty"`
	LinkType string            `json:"link_type,omitempty" yaml:"link_type,omitempty"`
	Fields   map[string]string `json:"fields" yaml:"fields"`
}

// RulePost posts a chat message.
type RulePost struct {
	// Channel defaults to the channel of Instance.
	Channel string `json:"channel,omitempty" yaml:"channel,omitempty"`
	// Mentions are handles to ping. Nil pings the instance's
	// notify_mentions; an empty list pings nobody.
	Mentions []string `json:"mentions" yaml:"mentions,omitempty" required:"false"`
	Text     string   `json:"text" yaml:"text"`
	// Instance (a key) gives the default channel and mentions; empty is
	// the rule's own instance.
	Instance string `json:"instance,omitempty" yaml:"instance,omitempty"`
}

// RuleLink links two items both ways.
type RuleLink struct {
	// From and To are "source", "created" or a templated work item ID.
	// From defaults to "source", To to "created".
	From string `json:"from,omitempty" yaml:"from,omitempty"`
	To   string `json:"to,omitempty" yaml:"to,omitempty"`
	// Type is the link's type; default "related".
	Type string `json:"type,omitempty" yaml:"type,omitempty"`
}

// RuleGateCard posts a gate card for the source item, which must be at a
// gate step (typically on item.entered_step): a chat question card whose
// answer approves or rejects the item as the responder. All strings are
// templates.
type RuleGateCard struct {
	// Channel defaults to the instance's notify channel.
	Channel string `json:"channel,omitempty" yaml:"channel,omitempty"`
	// Question defaults to one naming the item and its step.
	Question string `json:"question,omitempty" yaml:"question,omitempty"`
	// Options default to Approve and Send back, or with AllowOther to Approve
	// and a free-text answer that rejects.
	Options []RuleGateCardOption `json:"options,omitempty" yaml:"options,omitempty"`
	// AllowOther allows a free-text answer, applied as OtherAction
	// ("reject", or empty for nothing) with the text as the comment.
	AllowOther  *bool  `json:"allow_other,omitempty" yaml:"allow_other,omitempty"`
	OtherAction string `json:"other_action,omitempty" yaml:"other_action,omitempty"`
	// For are the only handles whose answers count; empty is anyone.
	For []string `json:"for,omitempty" yaml:"for,omitempty"`
	// AttachmentIDs are chat attachments. A rule can't copy any, so a value
	// that renders to an ID, here or in an option, fails the action. Empty
	// values are skipped.
	AttachmentIDs []string `json:"attachment_ids,omitempty" yaml:"attachment_ids,omitempty"`
	// ItemAttachmentIDs are attachments of the source item to show; a value may
	// render to several IDs separated by commas or spaces. "latest_video" is the item's newest video.
	ItemAttachmentIDs []string `json:"item_attachment_ids,omitempty" yaml:"item_attachment_ids,omitempty"`
}

// RuleRestartWorker starts the source item's worker again, as `flow
// workers restart` does. It restarts a worker at most once per stay of the
// item at its step, so a worker that keeps exiting is not restarted in a
// loop.
type RuleRestartWorker struct{}

// RuleMemoryReview creates the work items of a memory review, bottom level
// first, as memory_review in the instance's runtime config says.
type RuleMemoryReview struct{}

// RuleWake wakes an agent about the source item, once per event. The rule acts
// for the instance, so whoever caused the event needs no permission to wake
// agents.
type RuleWake struct {
	// AgentID is the agent to wake, as a template such as
	// "{{item.fields.notify_agent_id}}".
	AgentID string `json:"agent_id" yaml:"agent_id"`
	// Prompt is the text of the turn the wake starts. It is fixed, not a
	// template, so that nobody who may write items chooses what an agent is
	// told. The wake's context names the item.
	Prompt string `json:"prompt" yaml:"prompt"`
}

// RuleGateCardOption is one option of a RuleGateCard.
type RuleGateCardOption struct {
	// ID defaults to the option's letter (A, B, ...).
	ID    string `json:"id,omitempty" yaml:"id,omitempty"`
	Label string `json:"label" yaml:"label"`
	// Action is "approve" or "reject".
	Action string `json:"action" yaml:"action"`
	// Transition (key or ID) is the approval transition out of the gate.
	Transition   string `json:"transition,omitempty" yaml:"transition,omitempty"`
	AttachmentID string `json:"attachment_id,omitempty" yaml:"attachment_id,omitempty"`
}

// Rule action item references.
const (
	RuleItemSource  = "source"
	RuleItemCreated = "created"
	RuleItemLinked  = "linked"
)

// RuleLinkAdapter is the external link adapter of links between items.
const RuleLinkAdapter = "flow"

// DefaultRuleLinkType is the type of links whose rule names none.
const DefaultRuleLinkType = "related"

// Reserved link types between work items (adapter RuleLinkAdapter): an
// item's "blocks" link names an item it blocks, a "blocked_by" link an item
// that blocks it. Flow keeps both directions.
const (
	LinkTypeBlocks    = "blocks"
	LinkTypeBlockedBy = "blocked_by"
	// LinkTypeRequiredApproval is a blocked_by link that only the blocker's
	// approval satisfies. Flow stores it as blocked_by with RequiredApproval set.
	LinkTypeRequiredApproval = "required_approval"
)

// InverseLinkType returns the type of the reverse link of a link of type
// typ: blocks and blocked_by swap, any other type is its own inverse.
func InverseLinkType(typ string) string {
	switch typ {
	case LinkTypeBlocks:
		return LinkTypeBlockedBy
	case LinkTypeBlockedBy:
		return LinkTypeBlocks
	}
	return typ
}

// Rule triggers.
const (
	TriggerReleaseReady    = "upstream.release.ready"
	TriggerReleaseFailed   = "upstream.release.failed"
	TriggerIssueOpened     = "upstream.issue.opened"
	TriggerItemCreated     = "item.created"
	TriggerItemEnteredStep = "item.entered_step"
	TriggerItemLeftStep    = "item.left_step"
	TriggerGateApproved    = "gate.approved"
	TriggerGateRejected    = "gate.rejected"
	TriggerSchedule        = "schedule"
	// TriggerInstanceIdle fires after a step change leaves the instance
	// with less active work than the rule's floor.
	TriggerInstanceIdle = "instance.idle"
	// TriggerItemUnblocked fires for an item when the last open item
	// blocking it reaches a final step.
	TriggerItemUnblocked = "item.unblocked"
	// TriggerItemStale fires from Flow's stale sweep for an item without
	// activity for the rule's After, or whose worker exited and was not
	// started again.
	TriggerItemStale = "item.stale"
	// TriggerHiveModelIssue fires once per Hive model issue: a model that
	// agents or teams use and an account no longer offers. It has no item.
	TriggerHiveModelIssue = "hive.model_issue"
	// TriggerPoolReset fires once per reset of an account's primary quota
	// window, as the auto switch reads it from Allot. It has no item.
	TriggerPoolReset = "allot.pool_reset"
)

// DefaultIdleFloor is the floor of instance.idle rules that set none: they
// fire when no item is active.
const DefaultIdleFloor = 1

// Stale reasons (the reason event field of item.stale).
const (
	StaleReasonStep         = "step"
	StaleReasonWorkerExited = "worker_exited"
	minRuleCooldownOrAfter  = time.Minute
	maxRuleCooldownOrAfter  = 90 * 24 * time.Hour
)

// RuleTriggers are the exact triggers; RuleTriggerFamilies are prefixes
// that take an action name or "*" (any action).
var (
	RuleTriggers = []string{
		TriggerReleaseReady, TriggerReleaseFailed, TriggerIssueOpened,
		TriggerItemCreated, TriggerItemEnteredStep, TriggerItemLeftStep,
		TriggerGateApproved, TriggerGateRejected, TriggerSchedule,
		TriggerInstanceIdle, TriggerItemUnblocked, TriggerItemStale, TriggerHiveModelIssue,
		TriggerPoolReset,
	}
	RuleTriggerFamilies = []string{"upstream.pull_request.", "upstream.ci."}
)

// Limits of rules.
const (
	MaxRulesPerInstance = 50
	MaxRuleActions      = 10
	MaxRuleTemplate     = 4000
	// MaxRuleChainDepth bounds chains of rules firing on events caused by
	// other rules' actions.
	MaxRuleChainDepth = 3
)

// ValidTrigger reports whether on is a known trigger.
func ValidTrigger(on string) bool {
	if slices.Contains(RuleTriggers, on) {
		return true
	}
	for _, f := range RuleTriggerFamilies {
		if action, ok := strings.CutPrefix(on, f); ok {
			return action == "*" || (action != "" && validTriggerWord(action))
		}
	}
	return false
}

func validTriggerWord(s string) bool {
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_') {
			return false
		}
	}
	return true
}

// MatchesTrigger reports whether the rule's On matches trigger.
func (r *InstanceRule) MatchesTrigger(trigger string) bool {
	if r.On == trigger {
		return true
	}
	if prefix, ok := strings.CutSuffix(r.On, "*"); ok && strings.HasSuffix(prefix, ".") {
		return strings.HasPrefix(trigger, prefix) && len(trigger) > len(prefix)
	}
	return false
}

// Kind returns the action's kind ("create_item", ...) or "" when not
// exactly one is set.
func (a *RuleAction) Kind() string {
	var kinds []string
	if a.CreateItem != nil {
		kinds = append(kinds, "create_item")
	}
	if a.Transition != nil {
		kinds = append(kinds, "transition")
	}
	if a.UpdateFields != nil {
		kinds = append(kinds, "update_fields")
	}
	if a.Post != nil {
		kinds = append(kinds, "post")
	}
	if a.Link != nil {
		kinds = append(kinds, "link")
	}
	if a.GateCard != nil {
		kinds = append(kinds, "gate_card")
	}
	if a.RestartWorker != nil {
		kinds = append(kinds, "restart_worker")
	}
	if a.MemoryReview != nil {
		kinds = append(kinds, "memory_review")
	}
	if a.Wake != nil {
		kinds = append(kinds, "wake")
	}
	if len(kinds) != 1 {
		return ""
	}
	return kinds[0]
}

// HasWake reports whether the rule wakes an agent.
func (r *InstanceRule) HasWake() bool {
	return slices.ContainsFunc(r.Do, func(a RuleAction) bool { return a.Wake != nil })
}

// ChangedWakeRules returns the keys of the rules in next that wake an agent
// and are new or differ from the rule with their key in prev. Every part of
// such a rule counts, as each can decide whether, when or whom it wakes. Only
// turning a rule off, removing it or reordering the rules doesn't count.
func ChangedWakeRules(prev, next []InstanceRule) []string {
	var out []string
	for i := range next {
		r := &next[i]
		if !r.HasWake() {
			continue
		}
		if !slices.ContainsFunc(prev, func(p InstanceRule) bool {
			if p.Key != r.Key || p.Disabled && !r.Disabled {
				return false
			}
			p.Disabled = r.Disabled
			return ruleContent(p) == ruleContent(*r)
		}) {
			out = append(out, r.Key)
		}
	}
	return out
}

// ruleContent is the stored form of r, in which an unset and an empty value
// that mean the same are equal.
func ruleContent(r InstanceRule) string {
	r.Do = slices.Clone(r.Do)
	for i, a := range r.Do {
		// flow config leaves the default priority out.
		if a.CreateItem != nil && a.CreateItem.Priority == string(PriorityNormal) {
			c := *a.CreateItem
			c.Priority = ""
			r.Do[i].CreateItem = &c
		}
	}
	b, _ := json.Marshal(r) // plain strings, numbers and maps: never fails
	return string(b)
}

// CreateTargets returns the keys of the other instances the rules create
// items in, sorted and without repeats.
func CreateTargets(rules []InstanceRule) []string {
	var out []string
	for _, r := range rules {
		for _, a := range r.Do {
			if a.CreateItem != nil && a.CreateItem.Instance != "" && !slices.Contains(out, a.CreateItem.Instance) {
				out = append(out, a.CreateItem.Instance)
			}
		}
	}
	slices.Sort(out)
	return out
}

// ValidateRules checks rules on their own: keys, triggers, schedules,
// filters, templates and actions. Whether other instances accept the items
// the rules create is checked where instances can be looked up.
func (e Evaluators) ValidateRules(rules []InstanceRule) error {
	if len(rules) > MaxRulesPerInstance {
		return fmt.Errorf("%w: at most %d rules per instance", ErrValidation, MaxRulesPerInstance)
	}
	seen := map[string]bool{}
	for i := range rules {
		r := &rules[i]
		if err := e.validateRule(r); err != nil {
			name := r.Key
			if name == "" {
				name = fmt.Sprintf("#%d", i+1)
			}
			return fmt.Errorf("rule %s: %w", name, err)
		}
		if seen[r.Key] {
			return fmt.Errorf("%w: rule key %q is used twice", ErrValidation, r.Key)
		}
		seen[r.Key] = true
	}
	return nil
}

// ParseRuleDuration parses a rule's cooldown or after: a Go duration from
// one minute to 90 days.
func ParseRuleDuration(name, s string) (time.Duration, error) {
	d, err := time.ParseDuration(strings.TrimSpace(s))
	if err != nil {
		return 0, fmt.Errorf("%w: %s %q is not a duration such as 30m or 6h", ErrValidation, name, s)
	}
	if d < minRuleCooldownOrAfter || d > maxRuleCooldownOrAfter {
		return 0, fmt.Errorf("%w: %s must be from 1m to 2160h (90 days), is %s", ErrValidation, name, s)
	}
	return d, nil
}

// CooldownDuration returns the rule's cooldown; 0 when it has none or it
// doesn't parse.
func (r *InstanceRule) CooldownDuration() time.Duration {
	if strings.TrimSpace(r.Cooldown) == "" {
		return 0
	}
	d, _ := ParseRuleDuration("cooldown", r.Cooldown)
	return d
}

// AfterDuration returns an item.stale rule's after; 0 when it doesn't parse.
func (r *InstanceRule) AfterDuration() time.Duration {
	d, _ := ParseRuleDuration("after", r.After)
	return d
}

// IdleFloor returns an instance.idle rule's floor.
func (r *InstanceRule) IdleFloor() int {
	if r.Floor <= 0 {
		return DefaultIdleFloor
	}
	return r.Floor
}

func (e Evaluators) validateRule(r *InstanceRule) error {
	if err := ValidateKey(r.Key); err != nil {
		return err
	}
	if r.Disabled {
		// A disabled rule may be just a key, to turn a preset off; what it
		// has must still be valid, so it can be turned on again.
		if r.On == "" && r.When == "" && len(r.Do) == 0 && r.Schedule == "" && r.Cooldown == "" && r.After == "" && r.Floor == 0 {
			return nil
		}
	}
	if !ValidTrigger(r.On) {
		return fmt.Errorf("%w: unknown trigger %q (one of %s, or upstream.pull_request.<action|*>, upstream.ci.<action|*>)",
			ErrValidation, r.On, strings.Join(RuleTriggers, ", "))
	}
	if r.On == TriggerSchedule {
		if _, err := e.ParseCron(r.Schedule); err != nil {
			return fmt.Errorf("schedule: %w", err)
		}
	} else if strings.TrimSpace(r.Schedule) != "" {
		return fmt.Errorf("%w: schedule is only for on: schedule", ErrValidation)
	}
	for name := range r.Vars {
		if !validVarName(name) {
			return fmt.Errorf("%w: var name %q must be a lowercase identifier", ErrValidation, name)
		}
		if reservedRuleVar(name) {
			return fmt.Errorf("%w: var name %q is reserved", ErrValidation, name)
		}
	}
	if strings.TrimSpace(r.Cooldown) != "" {
		if _, err := ParseRuleDuration("cooldown", r.Cooldown); err != nil {
			return err
		}
	}
	if r.On == TriggerItemStale {
		if strings.TrimSpace(r.After) == "" {
			return fmt.Errorf("%w: on: item.stale needs after (such as 24h)", ErrValidation)
		}
		if _, err := ParseRuleDuration("after", r.After); err != nil {
			return err
		}
	} else if strings.TrimSpace(r.After) != "" {
		return fmt.Errorf("%w: after is only for on: item.stale", ErrValidation)
	}
	if r.Floor < 0 {
		return fmt.Errorf("%w: floor must not be negative", ErrValidation)
	}
	if r.Floor != 0 && r.On != TriggerInstanceIdle {
		return fmt.Errorf("%w: floor is only for on: instance.idle", ErrValidation)
	}
	if err := e.ValidateRuleFilter(r); err != nil {
		return err
	}
	if len(r.Do) == 0 {
		return fmt.Errorf("%w: do needs at least one action", ErrValidation)
	}
	if len(r.Do) > MaxRuleActions {
		return fmt.Errorf("%w: at most %d actions per rule", ErrValidation, MaxRuleActions)
	}
	creates := false
	for i := range r.Do {
		if err := validateAction(&r.Do[i], creates); err != nil {
			return fmt.Errorf("do[%d]: %w", i, err)
		}
		creates = creates || r.Do[i].CreateItem != nil
	}
	if err := checkTemplate("failure_notice", r.FailureNotice); err != nil {
		return err
	}
	return nil
}

func validVarName(s string) bool {
	if s == "" || !(s[0] >= 'a' && s[0] <= 'z') {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

func validItemRef(ref string, withLinked, createdOK bool) error {
	switch ref {
	case "", RuleItemSource:
		return nil
	case RuleItemCreated:
		if !createdOK {
			return fmt.Errorf("%w: item %q needs an earlier create_item action", ErrValidation, ref)
		}
		return nil
	case RuleItemLinked:
		if withLinked {
			return nil
		}
	}
	return fmt.Errorf("%w: item must be source, created or linked, not %q", ErrValidation, ref)
}

func validateAction(a *RuleAction, created bool) error {
	kind := a.Kind()
	if kind == "" {
		return fmt.Errorf("%w: an action has exactly one of create_item, transition, update_fields, post, link, gate_card, restart_worker, memory_review, wake", ErrValidation)
	}
	switch kind {
	case "create_item":
		c := a.CreateItem
		if c.Instance != "" {
			if err := ValidateKey(c.Instance); err != nil {
				return fmt.Errorf("create_item.instance: %w", err)
			}
		}
		if strings.TrimSpace(c.Title) == "" {
			return fmt.Errorf("%w: create_item.title is required", ErrValidation)
		}
		switch Priority(c.Priority) {
		case "", PriorityCritical, PriorityHigh, PriorityNormal, PriorityLow:
		default:
			return fmt.Errorf("%w: create_item.priority %q is not a priority", ErrValidation, c.Priority)
		}
		if err := checkTemplate("create_item.title", c.Title); err != nil {
			return err
		}
		if err := checkTemplate("create_item.description", c.Description); err != nil {
			return err
		}
		return checkFieldTemplates("create_item.fields", c.Fields)
	case "transition":
		t := a.Transition
		if strings.TrimSpace(t.Transition) == "" {
			return fmt.Errorf("%w: transition.transition is required", ErrValidation)
		}
		if err := validItemRef(t.Item, true, created); err != nil {
			return err
		}
		return checkTemplate("transition.transition", t.Transition)
	case "update_fields":
		u := a.UpdateFields
		if len(u.Fields) == 0 {
			return fmt.Errorf("%w: update_fields.fields is required", ErrValidation)
		}
		if err := validItemRef(u.Item, true, created); err != nil {
			return err
		}
		return checkFieldTemplates("update_fields.fields", u.Fields)
	case "post":
		p := a.Post
		if strings.TrimSpace(p.Text) == "" {
			return fmt.Errorf("%w: post.text is required", ErrValidation)
		}
		if p.Instance != "" {
			if err := ValidateKey(p.Instance); err != nil {
				return fmt.Errorf("post.instance: %w", err)
			}
		}
		if err := refuseSlots("post", append([]string{p.Channel}, p.Mentions...)...); err != nil {
			return err
		}
		for _, s := range append([]string{p.Text, p.Channel}, p.Mentions...) {
			if err := checkTemplate("post", s); err != nil {
				return err
			}
		}
	case "link":
		l := a.Link
		for _, ref := range []string{l.From, l.To} {
			if ref == RuleItemCreated && !created {
				return fmt.Errorf("%w: link to %q needs an earlier create_item action", ErrValidation, ref)
			}
			if err := checkTemplate("link", ref); err != nil {
				return err
			}
		}
		if l.To == "" && !created {
			return fmt.Errorf("%w: link.to defaults to the created item and needs an earlier create_item action", ErrValidation)
		}
		if l.Type != "" && !validVarName(l.Type) {
			return fmt.Errorf("%w: link.type %q must be a lowercase identifier", ErrValidation, l.Type)
		}
	case "gate_card":
		return validateRuleGateCard(a.GateCard)
	case "wake":
		if strings.TrimSpace(a.Wake.AgentID) == "" || strings.TrimSpace(a.Wake.Prompt) == "" {
			return fmt.Errorf("%w: wake needs agent_id and prompt", ErrValidation)
		}
		if utf8.RuneCountInString(a.Wake.Prompt) > MaxRuleTemplate {
			return fmt.Errorf("%w: wake.prompt is longer than %d characters", ErrValidation, MaxRuleTemplate)
		}
		if strings.Contains(a.Wake.Prompt, "{{") {
			return fmt.Errorf("%w: wake.prompt is fixed text and takes no {{placeholders}}; the wake's context names the item", ErrValidation)
		}
		if err := refuseSlots("wake.agent_id", a.Wake.AgentID); err != nil {
			return err
		}
		return checkTemplate("wake.agent_id", a.Wake.AgentID)
	}
	return nil
}

// Gate card limits of rules.
const maxRuleGateCardOptions = 10

func validateRuleGateCard(g *RuleGateCard) error {
	switch g.OtherAction {
	case "", "reject":
	default:
		return fmt.Errorf("%w: gate_card.other_action must be reject or empty, not %q: notes never approve", ErrValidation, g.OtherAction)
	}
	if len(g.Options) > maxRuleGateCardOptions {
		return fmt.Errorf("%w: gate_card has at most %d options", ErrValidation, maxRuleGateCardOptions)
	}
	if err := refuseSlots("gate_card.channel", g.Channel); err != nil {
		return err
	}
	templates := append([]string{g.Channel, g.Question}, g.For...)
	templates = append(templates, g.AttachmentIDs...)
	templates = append(templates, g.ItemAttachmentIDs...)
	for i, o := range g.Options {
		if strings.TrimSpace(o.Label) == "" {
			return fmt.Errorf("%w: gate_card.options[%d].label is required", ErrValidation, i)
		}
		switch o.Action {
		case "approve":
		case "reject":
			if o.Transition != "" {
				return fmt.Errorf("%w: gate_card.options[%d] rejects and takes no transition", ErrValidation, i)
			}
		default:
			return fmt.Errorf("%w: gate_card.options[%d].action must be approve or reject, not %q", ErrValidation, i, o.Action)
		}
		templates = append(templates, o.ID, o.Label, o.Transition, o.AttachmentID)
	}
	for _, t := range templates {
		if err := checkTemplate("gate_card", t); err != nil {
			return err
		}
	}
	return nil
}

// refuseSlots refuses a suggested rule of an imported workflow whose channel or agent
// nobody has chosen yet.
func refuseSlots(name string, refs ...string) error {
	for _, ref := range refs {
		if IsSlotRef(ref) {
			return fmt.Errorf("%w: %s: choose what %q stands for first", ErrValidation, name, SlotKey(ref))
		}
	}
	return nil
}

func checkTemplate(name, s string) error {
	if utf8.RuneCountInString(s) > MaxRuleTemplate {
		return fmt.Errorf("%w: %s is longer than %d characters", ErrValidation, name, MaxRuleTemplate)
	}
	if _, err := ParseRuleTemplate(s); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func checkFieldTemplates(name string, fields map[string]string) error {
	for k, v := range fields {
		if strings.TrimSpace(k) == "" {
			return fmt.Errorf("%w: %s: empty field name", ErrValidation, name)
		}
		if err := checkTemplate(name+"."+k, v); err != nil {
			return err
		}
	}
	return nil
}
