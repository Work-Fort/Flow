// SPDX-License-Identifier: Apache-2.0
package bundle

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"google.golang.org/protobuf/encoding/protojson"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Left is something that an export leaves out because it belongs to this fort, or because
// no portable workflow can have it.
type Left struct {
	// Part is its field in the template or the instance, such as
	// "steps[2].approval.allowed_approvers" or "rules[0]".
	Part string
	// Why is a sentence that never has the value itself.
	Why string
}

// Exported is a portable workflow with what Export left out.
type Exported struct {
	Bundle *flowv1.WorkflowBundle
	Left   []Left
	// slots are the keys of the bundle's slots, by kind and the value in this fort.
	slots map[[2]string]string
}

// Why a part is left out.
const (
	whyRole      = "A role belongs to one Fort."
	whyRoleSlot  = "A role belongs to one Fort. The workflow asks for one instead."
	whyPeople    = "People and agents belong to one Fort."
	whyAgentSlot = "An agent belongs to one Fort. The workflow asks for one instead."
	whyConnected = "Connections to other services belong to one Fort."
	whyBoards    = "Other boards belong to one Fort."
	whyMark      = "The protected mark belongs to one Fort."
	whyOff       = "It is turned off."
	whyRefused   = "No shared workflow can have this."
	whyInstance  = "It acts on another board of this Fort."
	whyComputed  = "It works out its target from a template."
)

// Export makes a portable workflow of t and the rules that go with it. It never reads
// work items, and never has an ID or a name of this fort: a role, agent, channel or job
// becomes a slot, and the rest is left out and listed. It fails if what remains isn't a
// valid portable workflow, rather than weaken a gate or guard to make it one.
func (c Checker) Export(t *domain.WorkflowTemplate, rules []domain.InstanceRule) (*Exported, error) {
	x := &export{t: t, slots: map[[2]string]*flowv1.WorkflowBundleSlot{}, steps: map[string]string{}, transitions: map[string]string{}}
	b := &flowv1.WorkflowBundle{SchemaVersion: 1, Key: t.Key, Name: t.Name, Description: t.Description}
	if len(t.RoleMappings) > 0 {
		x.leave("role_mappings", whyRole)
	}
	if t.Protected {
		x.leave("protected", whyMark)
	}
	steps := slices.Clone(t.Steps)
	slices.SortStableFunc(steps, func(a, b domain.Step) int { return cmp.Compare(a.Position, b.Position) })
	taken := map[string]bool{}
	for _, s := range steps {
		x.steps[s.ID] = uniqueKey(s.Key, s.Name, "step", taken)
	}
	for i, s := range steps {
		b.Steps = append(b.Steps, x.step(s, fmt.Sprintf("steps[%d]", i)))
	}
	taken = map[string]bool{}
	for i, tr := range t.Transitions {
		key := uniqueKey(tr.Key, tr.Name, "transition", taken)
		x.transitions[tr.ID] = key
		if tr.RequiredRoleID != "" {
			x.leave(fmt.Sprintf("transitions[%d].required_role_id", i), whyRoleSlot)
		}
		b.Transitions = append(b.Transitions, &flowv1.WorkflowBundleTransition{
			Key: key, Name: tr.Name, FromStep: x.steps[tr.FromStepID], ToStep: x.steps[tr.ToStepID], Guard: tr.Guard,
			RequiredRoleSlot: x.slot("role", tr.RequiredRoleID, "Role for "+cmp.Or(tr.Name, key)),
		})
	}
	for i, h := range t.IntegrationHooks {
		at := fmt.Sprintf("integration_hooks[%d]", i)
		if out, why := x.hook(h, at); why != "" {
			x.leave(at, why)
		} else {
			b.Hooks, x.hooksAt = append(b.Hooks, out), append(x.hooksAt, at)
		}
	}
	for i := range rules {
		at := fmt.Sprintf("rules[%d]", i)
		if out, why := x.rule(&rules[i], at); why != "" {
			x.leave(at, why)
		} else {
			b.StarterRules, x.rulesAt = append(b.StarterRules, out), append(x.rulesAt, at)
		}
	}
	if len(t.UIConfig) > 0 && !domain.IsJSONNull(t.UIConfig) {
		var ui flowv1.WorkflowUIConfig
		if err := protojson.Unmarshal(t.UIConfig, &ui); err != nil {
			x.leave("ui_config", whyRefused)
		} else {
			b.UiConfig = &ui
		}
	}
	x.usedSlots(b)
	problems := c.Check(b)
	if x.dropRefused(b, problems) {
		x.usedSlots(b)
		problems = c.Check(b)
	}
	if len(problems) > 0 {
		return nil, &Invalid{Problems: problems}
	}
	slots := map[[2]string]string{}
	for id, s := range x.slots {
		if slices.Contains(b.Slots, s) {
			slots[id] = s.Key
		}
	}
	return &Exported{Bundle: b, Left: x.left, slots: slots}, nil
}

// Invalid is why a template can't be a portable workflow. The problems can quote the
// template.
type Invalid struct{ Problems []Problem }

func (e *Invalid) Error() string {
	errs := make([]error, len(e.Problems))
	for i, p := range e.Problems {
		errs[i] = p
	}
	return "the workflow can't be shared: " + errors.Join(errs...).Error()
}

func (e *Invalid) Unwrap() error { return domain.ErrValidation }

type export struct {
	t                  *domain.WorkflowTemplate
	left               []Left
	slots              map[[2]string]*flowv1.WorkflowBundleSlot // by kind and the value here
	order              []*flowv1.WorkflowBundleSlot
	steps, transitions map[string]string // keys by ID
	// hooksAt and rulesAt are where the hooks and rules of the bundle are from.
	hooksAt, rulesAt []string
}

func (x *export) leave(part, why string) { x.left = append(x.left, Left{Part: part, Why: why}) }

// uniqueKey is key if it is valid, else one made from it or from name.
func uniqueKey(key, name, fallback string, taken map[string]bool) string {
	base := key
	if !keyRE.MatchString(key) {
		base = domain.KeyFromName(cmp.Or(key, name), fallback)
	}
	for n := 1; ; n++ {
		if k := domain.KeyCandidate(base, n); !taken[k] && keyRE.MatchString(k) {
			taken[k] = true
			return k
		}
		if n > 1 && len(base) > domain.MaxKeyLength-8 {
			base = base[:domain.MaxKeyLength-8]
		}
	}
}

// slot returns the key of the slot for a value of this fort; "" for none.
func (x *export) slot(kind, value, label string) string {
	if value = strings.TrimSpace(value); value == "" {
		return ""
	}
	return x.slotFor(kind, value, label)
}

func (x *export) slotFor(kind, value, label string) string {
	id := [2]string{kind, value}
	if x.slots[id] == nil {
		n := 1
		for _, s := range x.order {
			if s.Kind == kind {
				n++
			}
		}
		if r := []rune(label); len(r) > maxName {
			label = string(r[:maxName])
		}
		x.slots[id] = &flowv1.WorkflowBundleSlot{Key: kind + "_" + strconv.Itoa(n), Kind: kind, Label: label}
		x.order = append(x.order, x.slots[id])
	}
	return x.slots[id].Key
}

func (x *export) step(s domain.Step, at string) *flowv1.WorkflowBundleStep {
	out := &flowv1.WorkflowBundleStep{Key: x.steps[s.ID], Name: s.Name, Type: string(s.Type)}
	name := cmp.Or(s.Name, out.Key)
	if a := s.Approval; a != nil && s.Type == domain.StepTypeGate {
		role := a.ApproverRoleID
		if role != "" {
			x.leave(at+".approval.approver_role_id", whyRoleSlot)
		}
		if len(a.AllowedApprovers) > 0 {
			x.leave(at+".approval.allowed_approvers", whyPeople)
			role = cmp.Or(role, namedApprovers(s.ID))
		}
		out.Approval = &flowv1.WorkflowBundleApproval{
			Mode: string(a.Mode), RequiredApprovers: uint32(max(a.RequiredApprovers, 0)), ApproverRoleSlot: x.slot("role", role, "Approvers of "+name), //nolint:gosec // Check refuses a huge one
			RejectionStep: x.steps[a.RejectionStepID], NoSelfApproval: a.NoSelfApproval, HumanOnly: a.HumanOnly,
			RequireSignature: a.RequireSignature, AllowNonApproverClose: a.AllowNonApproverClose,
		}
		if a.Subject != nil {
			if a.Subject.Kind == domain.GateKindWorkItemContent {
				out.Approval.SubjectKind = a.Subject.Kind
			} else {
				x.leave(at+".approval.subject", whyConnected)
			}
		}
	}
	if w := s.TimedWake; w != nil {
		if w.AgentID != "" {
			x.leave(at+".timed_wake.agent_id", whyAgentSlot)
		}
		out.TimedWake = &flowv1.WorkflowBundleTimedWake{
			AtField: w.AtField, DefaultTimeUtc: w.DefaultTimeUTC, AgentSlot: x.slot("agent", w.AgentID, "Agent to wake at "+name),
			Prompt: cmp.Or(strings.TrimSpace(w.Prompt), domain.DefaultTimedWakePrompt), OnlyInStep: w.OnlyInStep,
		}
	}
	return out
}

// namedApprovers stands for the allowed approvers of a step without a role.
func namedApprovers(stepID string) string { return "allowed_approvers of " + stepID }

// forgeDefaults is the adapter that "git-forge" means for an action.
var forgeDefaults = map[string]string{
	"publish_branch": "combine", "open_pr": "github", "merge_pr": "github", "comment_issue": "github", "close_issue": "github",
}

// hook returns the portable form of h, or why it has none.
func (x *export) hook(h domain.IntegrationHook, at string) (*flowv1.WorkflowBundleHook, string) {
	out := &flowv1.WorkflowBundleHook{Transition: x.transitions[h.TransitionID], AdapterType: h.AdapterType, Action: h.Action}
	// Nothing reads the event: every hook runs on its transition, and "transition" is also in use.
	if !slices.Contains([]string{"", "on_transition", "transition"}, h.Event) {
		return nil, whyRefused
	}
	var cfg map[string]json.RawMessage
	if len(h.Config) > 0 {
		if err := json.Unmarshal(h.Config, &cfg); err != nil {
			return nil, whyRefused
		}
	}
	text := func(name string) string {
		var s string
		_ = json.Unmarshal(cfg[name], &s)
		return s
	}
	if h.AdapterType == "github" || h.AdapterType == "combine" || h.AdapterType == "git-forge" {
		adapter := h.AdapterType
		if adapter == "git-forge" {
			adapter = text("adapter")
		}
		if def := forgeDefaults[h.Action]; def != "" && adapter != "" && adapter != def {
			return nil, whyConnected
		}
		out.AdapterType = "git-forge"
	}
	if _, ok := hookFields[out.AdapterType+" "+out.Action]; !ok {
		return nil, whyRefused
	}
	known := []string{}
	switch h.Action {
	case "post_message":
		known = []string{"template", "mention_field"}
		// An empty channel is the instance's: also something that someone has to choose.
		out.ChannelSlot = x.slotFor("channel", strings.TrimSpace(text("channel")), "Channel for updates")
		out.Text, out.MentionField = text("template"), strings.TrimSpace(text("mention_field"))
	case "comment_issue":
		known = []string{"template", "comment"}
		out.Text = cmp.Or(text("comment"), text("template"), "Flow update for {{item.title}}")
	case "submit_job":
		out.JobSlot = x.slotFor("job", h.ID, "Job for "+out.Transition)
	}
	if out.Text != "" && checkPlaceholders(out.Text, true) != nil {
		return nil, whyRefused
	}
	for name := range cfg {
		if !slices.Contains(known, name) {
			x.leave(at+".config", whyConnected)
			break
		}
	}
	return out, ""
}

// rule returns the portable form of r, or why it has none.
func (x *export) rule(r *domain.InstanceRule, at string) (*flowv1.WorkflowBundleRule, string) {
	if r.Disabled {
		return nil, whyOff
	}
	out := &flowv1.WorkflowBundleRule{
		Key: r.Key, On: r.On, Schedule: r.Schedule, When: r.When, Vars: r.Vars, FailureNotice: r.FailureNotice,
		Cooldown: r.Cooldown, After: r.After, Floor: uint32(max(r.Floor, 0)), //nolint:gosec // Check refuses a huge one
	}
	for i, a := range r.Do {
		act := &flowv1.WorkflowBundleRuleAction{Optional: a.Optional}
		if why := x.action(&a, act, fmt.Sprintf("%s.do[%d]", at, i)); why != "" {
			return nil, why
		}
		out.Actions = append(out.Actions, act)
	}
	return out, ""
}

func (x *export) action(a *domain.RuleAction, out *flowv1.WorkflowBundleRuleAction, at string) string {
	transition := func(ref string) string { return cmp.Or(x.transitions[ref], ref) }
	computed := func(refs ...string) bool {
		return slices.ContainsFunc(refs, func(s string) bool { return strings.Contains(s, "{{") })
	}
	switch a.Kind() {
	case "create_item":
		if a.CreateItem.Instance != "" {
			return whyInstance
		}
		out.Kind = &flowv1.WorkflowBundleRuleAction_CreateItem{CreateItem: &flowv1.WorkflowBundleCreateItem{
			Title: a.CreateItem.Title, Description: a.CreateItem.Description, Priority: a.CreateItem.Priority, Fields: a.CreateItem.Fields,
		}}
	case "transition":
		if computed(a.Transition.Transition) {
			return whyComputed
		}
		out.Kind = &flowv1.WorkflowBundleRuleAction_Transition{Transition: &flowv1.WorkflowBundleMoveItem{
			Item: a.Transition.Item, Transition: transition(a.Transition.Transition), LinkType: a.Transition.LinkType,
		}}
	case "update_fields":
		out.Kind = &flowv1.WorkflowBundleRuleAction_UpdateFields{UpdateFields: &flowv1.WorkflowBundleUpdateFields{
			Item: a.UpdateFields.Item, LinkType: a.UpdateFields.LinkType, Fields: a.UpdateFields.Fields,
		}}
	case "post":
		if a.Post.Instance != "" {
			return whyInstance
		}
		if computed(append([]string{a.Post.Channel}, a.Post.Mentions...)...) {
			return whyComputed
		}
		post := &flowv1.WorkflowBundlePost{ChannelSlot: x.slotFor("channel", strings.TrimSpace(a.Post.Channel), "Channel for updates"), Text: a.Post.Text}
		if a.Post.Mentions == nil {
			x.leave(at+".post.mentions", whyPeople)
		}
		for _, m := range a.Post.Mentions {
			if s := x.slot("agent", strings.TrimPrefix(strings.TrimSpace(m), "@"), "Agent to mention"); s != "" {
				post.MentionSlots = append(post.MentionSlots, s)
			}
		}
		out.Kind = &flowv1.WorkflowBundleRuleAction_Post{Post: post}
	case "link":
		from, to := a.Link.From, a.Link.To
		for _, ref := range []string{from, to} {
			if !slices.Contains([]string{"", domain.RuleItemSource, domain.RuleItemCreated}, ref) {
				return whyInstance
			}
		}
		out.Kind = &flowv1.WorkflowBundleRuleAction_Link{Link: &flowv1.WorkflowBundleLinkItems{From: from, To: to, Type: a.Link.Type}}
	case "gate_card":
		g := a.GateCard
		if computed(g.Channel) {
			return whyComputed
		}
		if len(g.For) > 0 || len(g.AttachmentIDs) > 0 || len(g.ItemAttachmentIDs) > 0 {
			x.leave(at+".gate_card.for", whyPeople)
		}
		// A card with no options of its own takes a free text answer.
		card := &flowv1.WorkflowBundleGateCard{
			ChannelSlot: x.slotFor("channel", strings.TrimSpace(g.Channel), "Channel for updates"), Question: g.Question,
			AllowOther: g.AllowOther == nil && len(g.Options) == 0 || g.AllowOther != nil && *g.AllowOther,
		}
		for _, o := range g.Options {
			if computed(o.Transition) {
				return whyComputed
			}
			card.Options = append(card.Options, &flowv1.WorkflowBundleGateCardOption{Label: o.Label, Action: o.Action, Transition: transition(o.Transition)})
		}
		out.Kind = &flowv1.WorkflowBundleRuleAction_GateCard{GateCard: card}
	case "restart_worker":
		out.Kind = &flowv1.WorkflowBundleRuleAction_RestartWorker{RestartWorker: &flowv1.WorkflowBundleRestartWorker{}}
	case "wake":
		if computed(a.Wake.AgentID) {
			return whyComputed
		}
		out.Kind = &flowv1.WorkflowBundleRuleAction_Wake{Wake: &flowv1.WorkflowBundleWake{
			AgentSlot: x.slot("agent", a.Wake.AgentID, "Agent to wake"), Prompt: a.Wake.Prompt,
		}}
	default:
		return whyRefused
	}
	return ""
}

// usedSlots gives b the slots that something in it still names.
func (x *export) usedSlots(b *flowv1.WorkflowBundle) {
	used := map[string]bool{}
	for _, s := range b.Steps {
		used[s.GetApproval().GetApproverRoleSlot()] = true
		used[s.GetTimedWake().GetAgentSlot()] = true
	}
	for _, t := range b.Transitions {
		used[t.RequiredRoleSlot] = true
	}
	for _, h := range b.Hooks {
		used[h.ChannelSlot], used[h.JobSlot] = true, true
	}
	for _, r := range b.StarterRules {
		for _, a := range r.Actions {
			used[a.GetPost().GetChannelSlot()], used[a.GetGateCard().GetChannelSlot()], used[a.GetWake().GetAgentSlot()] = true, true, true
			for _, s := range a.GetPost().GetMentionSlots() {
				used[s] = true
			}
		}
	}
	b.Slots = nil
	for _, s := range x.order {
		if used[s.Key] {
			b.Slots = append(b.Slots, s)
		}
	}
}

var inPart = regexp.MustCompile(`^(hooks|starter_rules)\[(\d+)\]|^(ui_config)\b`)

// dropRefused leaves out the hooks, rules and view that Check refuses. Steps, gates and
// transitions are never dropped: the workflow would mean something else.
func (x *export) dropRefused(b *flowv1.WorkflowBundle, problems []Problem) bool {
	hooks, rules, ui := map[int]bool{}, map[int]bool{}, false
	for _, p := range problems {
		m := inPart.FindStringSubmatch(p.Location)
		if m == nil {
			continue
		}
		i, _ := strconv.Atoi(m[2])
		switch {
		case m[3] != "":
			ui = true
		case m[1] == "hooks":
			hooks[i] = true
		default:
			rules[i] = true
		}
	}
	// The reason is the same for all: the problems could quote a value.
	var keptHooks []*flowv1.WorkflowBundleHook
	for i, h := range b.Hooks {
		if !hooks[i] {
			keptHooks = append(keptHooks, h)
			continue
		}
		x.leave(x.hooksAt[i], whyRefused)
	}
	var keptRules []*flowv1.WorkflowBundleRule
	for i, r := range b.StarterRules {
		if !rules[i] {
			keptRules = append(keptRules, r)
			continue
		}
		x.leave(x.rulesAt[i], whyRefused)
	}
	b.Hooks, b.StarterRules = keptHooks, keptRules
	if ui {
		b.UiConfig = nil
		x.leave("ui_config", whyRefused)
	}
	return ui || len(hooks) > 0 || len(rules) > 0
}
