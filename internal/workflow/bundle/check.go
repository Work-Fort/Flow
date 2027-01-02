// SPDX-License-Identifier: Apache-2.0
package bundle

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"google.golang.org/protobuf/reflect/protoreflect"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/tracescrub"
)

// Limits of the content.
const (
	maxEntries  = 32 // of a list or map that has no limit of its own
	maxExamples = 12
	maxFacts    = 4
	maxName     = 120
	maxText     = 4000
	maxValue    = 2000
	maxURL      = 2048
	// maxProblems is how many problems are reported.
	maxProblems = 50
)

var (
	maxListed = map[protoreflect.Name]int{
		"steps": 64, "transitions": 256, "slots": 32, "hooks": 128, "starter_rules": domain.MaxRulesPerInstance, "actions": domain.MaxRuleActions,
		"field_hints": 64, "options": 50, "content_blocks": 32, "links": 10, "preview_screens": 8,
	}
	multiline = []protoreflect.Name{"description", "prompt", "text", "failure_notice", "question"}
	// longer are the strings that may be longer than a name.
	longer = map[protoreflect.Name]int{
		"description": maxText, "prompt": maxText, "text": maxText, "failure_notice": maxText, "question": maxText,
		"title": maxText, "url": maxURL, "guard": domain.MaxPortableExpression, "when": domain.MaxPortableExpression,
	}

	keyRE    = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	nameRE   = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)
	numberRE = regexp.MustCompile(`^-?(0|[1-9][0-9]{0,14})(\.[0-9]{1,6})?$`)

	fortTriggers = []string{domain.TriggerHiveModelIssue, domain.TriggerPoolReset}
	slotKinds    = []string{"role", "agent", "channel", "job"}
	priorities   = []string{"", "low", "normal", "high", "critical"}
	views        = []string{"kanban", "list"}
	fieldTypes   = []string{"string", "string_list", "enum", "boolean", "number", "markdown"}
	screenKinds  = []string{"list", "board", "item", "form"}

	// hookFields are the allowed hooks, each with the fields that it needs and, after
	// "?", those that it may have.
	hookFields = map[string]string{
		"chat post_message": "channel_slot text ? mention_field", "nexus submit_job": "job_slot",
		"git-forge require_commits": "", "git-forge publish_branch": "", "git-forge open_pr": "", "git-forge merge_pr": "",
		"git-forge comment_issue": "text", "git-forge close_issue": "",
		"flow close_without_publishing": "", "flow rework_open_pr": "", "flow rework_from_review": "", "flow require_reason": "",
	}
	blockFields = map[string]string{
		"facts": "fields", "text": "? text field", "checklist": "field", "progress": "field", "images": "", "files": "",
		"links": "links", "response": "field",
	}

	// reservedFields are item fields that Flow or one of its workflows reads to find out
	// where to act, for whom, or what was decided.
	reservedFields = []string{
		"access_request", "agent_model", "agent_provider", "approved_commit", "base_branch", "branch", "depends_on",
		"deploy_changes", "last_hook_error", "merge_method", "no_worker", "node_url", "node_urls", "notify_channel",
		"notify_mentions", "on_behalf_of", "pr_body", "pr_title", "published_commit", "remote_devices", "reply_channel",
		"repo", "requested_by", "requester", "review_flags", "target_repo", "unblocked_by", "upstream_branch", "waiting_on_human",
	}
	reservedPrefixes = []string{"github_", "combine_", "nexus_", "sharkfin_"}
)

// ReservedField reports whether no portable workflow may write the item field name.
func ReservedField(name string) bool {
	return slices.Contains(reservedFields, name) ||
		slices.ContainsFunc(reservedPrefixes, func(p string) bool { return strings.HasPrefix(name, p) })
}

// Checker checks bundles.
type Checker struct {
	Evaluators domain.Evaluators
}

// Check returns what is wrong with b, at most maxProblems.
func (c Checker) Check(b *flowv1.WorkflowBundle) []Problem {
	k := &check{b: b, evaluators: c.Evaluators, steps: map[string]bool{}, transitions: map[string]bool{}, slots: map[string]string{}, used: map[string]bool{}, hints: map[string]*flowv1.WorkflowFieldHint{}}
	k.texts(b.ProtoReflect(), "")
	k.top()
	for i, s := range b.Steps {
		k.step(s, fmt.Sprintf("steps[%d]", i))
	}
	for i, t := range b.Transitions {
		at := fmt.Sprintf("transitions[%d]", i)
		k.bad(!k.steps[t.FromStep], at+".from_step", "is not a step of the workflow")
		k.bad(!k.steps[t.ToStep], at+".to_step", "is not a step of the workflow")
		k.fails(c.Evaluators.CheckPortableGuard(t.Guard), at+".guard")
		k.slot(t.RequiredRoleSlot, "role", at+".required_role_slot")
	}
	for i, h := range b.Hooks {
		k.hook(h, fmt.Sprintf("hooks[%d]", i))
	}
	seen := map[string]bool{}
	for i, r := range b.StarterRules {
		at := fmt.Sprintf("starter_rules[%d]", i)
		k.bad(seen[r.Key], at+".key", "is used twice")
		seen[r.Key] = true
		k.rule(r, at)
	}
	for i, s := range b.Slots {
		k.bad(!k.used[s.Key], fmt.Sprintf("slots[%d]", i), "is not used")
	}
	k.ui(b.UiConfig)
	k.preview(b.PreviewScreens)
	if len(k.problems) == 0 {
		// What Flow itself asks of a template, whatever it is made from.
		t := Template(b, func(prefix string) string { return prefix + "_0" })
		k.fails(cmp.Or(domain.ValidateGateSubjects(t.Steps), domain.ValidateTemplateRefs(t), domain.ValidateReleaseHooks(t)), "")
	}
	return k.problems
}

type check struct {
	b           *flowv1.WorkflowBundle
	evaluators  domain.Evaluators
	problems    []Problem
	steps       map[string]bool
	transitions map[string]bool
	slots       map[string]string // kind by key
	used        map[string]bool   // slots
	hints       map[string]*flowv1.WorkflowFieldHint
}

func (k *check) bad(wrong bool, at, format string, args ...any) {
	if wrong && len(k.problems) < maxProblems {
		k.problems = append(k.problems, Problem{Location: at, Message: fmt.Sprintf(format, args...)})
	}
}

func (k *check) fails(err error, at string) {
	if err != nil {
		k.bad(true, at, "%v", err)
	}
}

// texts checks every string, list and map of m by its name: how long it is, whether it
// hides something, and whether it looks like a secret.
func (k *check) texts(m protoreflect.Message, at string) {
	m.Range(func(f protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		path := strings.TrimPrefix(at+"."+string(f.Name()), ".")
		limit := cmp.Or(maxListed[f.Name()], maxEntries)
		one := func(v protoreflect.Value, path string) {
			if f.Message() != nil {
				k.texts(v.Message(), path)
			} else if f.Kind() == protoreflect.StringKind {
				limit := cmp.Or(longer[f.Name()], maxName)
				if inPreview(f) {
					limit = maxValue
				}
				k.text(v.String(), slices.Contains(multiline, f.Name()), limit, path)
			}
		}
		switch {
		case f.IsMap():
			k.bad(v.Map().Len() > limit, path, "has more than %d entries", limit)
			keys := map[string]string{}
			v.Map().Range(func(key protoreflect.MapKey, v protoreflect.Value) bool {
				keys[key.String()] = v.String()
				return true
			})
			for _, key := range slices.Sorted(maps.Keys(keys)) {
				k.bad(!nameRE.MatchString(key), path+"."+key, "is not a name of lowercase letters, digits and _")
				k.text(keys[key], true, maxText, path+"."+key)
			}
		case f.IsList():
			k.bad(v.List().Len() > limit, path, "has more than %d entries", limit)
			for i := range v.List().Len() {
				one(v.List().Get(i), fmt.Sprintf("%s[%d]", path, i))
			}
		default:
			one(v, path)
		}
		return true
	})
}

func inPreview(f protoreflect.FieldDescriptor) bool {
	return slices.Contains([]protoreflect.Name{"WorkflowPreviewExample", "WorkflowPreviewField", "WorkflowPreviewTextList"}, f.ContainingMessage().Name()) &&
		f.Name() != "description"
}

func (k *check) text(s string, multiline bool, limit int, at string) {
	k.bad(hidden(s, multiline), at, "%v", errHidden)
	k.bad(utf8.RuneCountInString(s) > limit, at, "is longer than %d characters", limit)
	k.bad(tracescrub.Text(s, nil) != s, at, "looks like it has a password, key or token")
}

func (k *check) top() {
	b := k.b
	k.bad(b.SchemaVersion != 1, "schema_version", "must be 1")
	k.fails(domain.ValidateKey(b.Key), "key")
	k.bad(blank(b.Name), "name", "is missing")
	k.bad(len(b.Steps) == 0, "steps", "has no step")
	for i, s := range b.Steps {
		k.key(s.Key, k.steps, fmt.Sprintf("steps[%d].key", i))
	}
	for i, t := range b.Transitions {
		k.key(t.Key, k.transitions, fmt.Sprintf("transitions[%d].key", i))
	}
	for i, s := range b.Slots {
		at := fmt.Sprintf("slots[%d]", i)
		k.bad(!nameRE.MatchString(s.Key) || k.slots[s.Key] != "", at+".key", "is not a name of lowercase letters, digits and _, or is used twice")
		k.bad(!slices.Contains(slotKinds, s.Kind), at+".kind", "must be role, agent, channel or job")
		k.bad(s.Optional && s.Kind == "role", at+".optional", "a role is never optional")
		k.slots[s.Key] = cmp.Or(s.Kind, "?")
	}
}

func blank(s string) bool { return strings.TrimSpace(s) == "" }

func (k *check) key(key string, seen map[string]bool, at string) {
	k.bad(!keyRE.MatchString(key), at, "must be 1-63 lowercase letters, digits, - or _")
	k.bad(seen[key], at, "is used twice")
	seen[key] = true
}

// slot checks a reference to a slot; an empty one is fine.
func (k *check) slot(key, kind, at string) {
	k.used[key] = true
	k.bad(key != "" && k.slots[key] != kind, at, "is not a slot of the kind %s", kind)
}

func (k *check) needSlot(key, kind, at string) {
	k.bad(key == "", at, "is missing")
	k.slot(key, kind, at)
}

func (k *check) field(name, at string) {
	k.bad(!nameRE.MatchString(name), at, "is not a field name")
}

func (k *check) step(s *flowv1.WorkflowBundleStep, at string) {
	k.bad(s.Type != string(domain.StepTypeTask) && s.Type != string(domain.StepTypeGate), at+".type", "must be task or gate")
	k.bad((s.Type == string(domain.StepTypeGate)) != (s.Approval != nil), at+".approval", "a gate needs one, and only a gate has one")
	if a := s.Approval; a != nil {
		at := at + ".approval"
		k.bad(a.Mode != string(domain.ApprovalModeAny) && a.Mode != string(domain.ApprovalModeUnanimous), at+".mode", "must be any or unanimous")
		k.bad(a.RequiredApprovers < 1 || a.RequiredApprovers > math.MaxInt32, at+".required_approvers", "must be at least 1, and no huge number")
		k.slot(a.ApproverRoleSlot, "role", at+".approver_role_slot")
		k.bad(a.RejectionStep != "" && !k.steps[a.RejectionStep], at+".rejection_step", "is not a step of the workflow")
		k.bad(a.SubjectKind != "" && a.SubjectKind != domain.GateKindWorkItemContent, at+".subject_kind", "must be %s or empty", domain.GateKindWorkItemContent)
	}
	if w := s.TimedWake; w != nil {
		at := at + ".timed_wake"
		k.field(w.AtField, at+".at_field")
		k.slot(w.AgentSlot, "agent", at+".agent_slot")
		k.bad(blank(w.Prompt), at+".prompt", "is missing")
		k.fails(checkWakePrompt(w.Prompt), at+".prompt")
		tw := domain.StepTimedWake{AtField: w.AtField, DefaultTimeUTC: w.DefaultTimeUtc}
		if w.AtField != "" {
			k.fails(tw.Validate(), at+".default_time_utc")
		}
		k.bad(tw.DefaultTimeUTC != w.DefaultTimeUtc, at+".default_time_utc", "must be HH:MM")
	}
}

// only checks that m has the fields that allowed names before "?", and no others than
// those after it and the ones in always.
func (k *check) only(m protoreflect.Message, allowed, at string, always ...string) {
	needed, more, _ := strings.Cut(allowed, "?")
	fields := m.Descriptor().Fields()
	for i := range fields.Len() {
		f := fields.Get(i)
		name := string(f.Name())
		if slices.Contains(always, name) {
			continue
		}
		need := slices.Contains(strings.Fields(needed), name)
		may := need || slices.Contains(strings.Fields(more), name)
		k.bad(need && !m.Has(f), at+"."+name, "is missing")
		k.bad(!may && m.Has(f), at+"."+name, "is not allowed here")
	}
}

func (k *check) hook(h *flowv1.WorkflowBundleHook, at string) {
	k.bad(!k.transitions[h.Transition], at+".transition", "is not a transition of the workflow")
	allowed, ok := hookFields[h.AdapterType+" "+h.Action]
	k.bad(!ok, at+".action", "is not a hook that a portable workflow can have")
	if ok {
		k.only(h.ProtoReflect(), allowed, at, "transition", "adapter_type", "action")
	}
	k.slot(h.ChannelSlot, "channel", at+".channel_slot")
	k.slot(h.JobSlot, "job", at+".job_slot")
	k.bad(h.Text != "" && blank(h.Text), at+".text", "is blank")
	k.fails(checkPlaceholders(h.Text, true), at+".text")
	if h.MentionField != "" {
		k.field(h.MentionField, at+".mention_field")
	}
}

func (k *check) writes(fields map[string]string, at string) {
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		k.bad(ReservedField(name), at+"."+name, "Flow reads this field to find out where to act, so no workflow may set it")
		k.fails(checkPlaceholders(fields[name], false), at+"."+name)
	}
}

func (k *check) rule(r *flowv1.WorkflowBundleRule, at string) {
	before := len(k.problems)
	k.bad(!domain.ValidTrigger(r.On) || slices.Contains(fortTriggers, r.On), at+".on", "is not a trigger that a portable workflow can have")
	k.bad((r.On == domain.TriggerSchedule) != (r.Schedule != ""), at+".schedule", "a schedule rule needs one, and only a schedule rule has one")
	k.bad((r.On == domain.TriggerItemStale) != (r.After != ""), at+".after", "an item.stale rule needs it, and only an item.stale rule has it")
	k.bad(r.Floor > math.MaxInt32, at+".floor", "is too large")
	k.fails(checkPlaceholders(r.FailureNotice, false), at+".failure_notice")
	k.bad(len(r.Actions) == 0, at+".actions", "has no action")
	for i, a := range r.Actions {
		k.action(a, fmt.Sprintf("%s.actions[%d]", at, i))
	}
	rule, err := Rule(r, func(string) string { return "chosen" })
	if err != nil {
		k.fails(err, at)
		return
	}
	k.fails(k.evaluators.CheckPortableRuleFilter(&rule), at+".when")
	if len(k.problems) == before {
		k.fails(k.evaluators.ValidateRules([]domain.InstanceRule{rule}), at)
	}
}

func (k *check) action(a *flowv1.WorkflowBundleRuleAction, at string) {
	switch x := a.Kind.(type) {
	case *flowv1.WorkflowBundleRuleAction_CreateItem:
		at += ".create_item"
		k.fails(checkPlaceholders(x.CreateItem.Title, false), at+".title")
		k.bad(blank(x.CreateItem.Title), at+".title", "is missing")
		k.fails(checkPlaceholders(x.CreateItem.Description, false), at+".description")
		k.bad(!slices.Contains(priorities, x.CreateItem.Priority), at+".priority", "is not a priority")
		k.writes(x.CreateItem.Fields, at+".fields")
	case *flowv1.WorkflowBundleRuleAction_Transition:
		k.bad(!k.transitions[x.Transition.Transition], at+".transition.transition", "is not a transition of the workflow")
		k.linkType(x.Transition.LinkType, at+".transition.link_type")
	case *flowv1.WorkflowBundleRuleAction_UpdateFields:
		k.writes(x.UpdateFields.Fields, at+".update_fields.fields")
		k.linkType(x.UpdateFields.LinkType, at+".update_fields.link_type")
	case *flowv1.WorkflowBundleRuleAction_Post:
		at += ".post"
		k.needSlot(x.Post.ChannelSlot, "channel", at+".channel_slot")
		k.bad(blank(x.Post.Text), at+".text", "is missing")
		k.fails(checkPlaceholders(x.Post.Text, false), at+".text")
		for i, s := range x.Post.MentionSlots {
			k.needSlot(s, "agent", fmt.Sprintf("%s.mention_slots[%d]", at, i))
		}
	case *flowv1.WorkflowBundleRuleAction_Link:
		for name, ref := range map[string]string{"from": x.Link.From, "to": x.Link.To} {
			k.bad(!slices.Contains([]string{"", domain.RuleItemSource, domain.RuleItemCreated}, ref), at+".link."+name, "must be source or created")
		}
		k.linkType(x.Link.Type, at+".link.type")
	case *flowv1.WorkflowBundleRuleAction_GateCard:
		at += ".gate_card"
		k.needSlot(x.GateCard.ChannelSlot, "channel", at+".channel_slot")
		k.fails(checkPlaceholders(x.GateCard.Question, false), at+".question")
		for i, o := range x.GateCard.Options {
			at := fmt.Sprintf("%s.options[%d]", at, i)
			k.bad(blank(o.Label), at+".label", "is missing")
			k.bad(strings.Contains(o.Label, "{{") || strings.Contains(o.Label, "}}"), at+".label", "takes no placeholders")
			k.bad(o.Action != "approve" && o.Action != "reject", at+".action", "must be approve or reject")
			k.bad(o.Transition != "" && (o.Action != "approve" || !k.transitions[o.Transition]), at+".transition", "is not a transition that an approval can take")
		}
	case *flowv1.WorkflowBundleRuleAction_RestartWorker:
	case *flowv1.WorkflowBundleRuleAction_Wake:
		at += ".wake"
		k.needSlot(x.Wake.AgentSlot, "agent", at+".agent_slot")
		k.bad(blank(x.Wake.Prompt), at+".prompt", "is missing")
		k.bad(strings.Contains(x.Wake.Prompt, "{{"), at+".prompt", "takes no placeholders")
	default:
		k.bad(true, at, "has no kind of action that Flow knows")
	}
}

func (k *check) linkType(s, at string) {
	k.bad(s != "" && !nameRE.MatchString(s), at, "is not a link type")
}

func (k *check) ui(u *flowv1.WorkflowUIConfig) {
	if u == nil {
		return
	}
	const at = "ui_config"
	k.bad(u.DefaultView != "" && !slices.Contains(views, u.DefaultView), at+".default_view", "must be kanban or list")
	for i, v := range u.Views {
		k.bad(!slices.Contains(views, v), fmt.Sprintf("%s.views[%d]", at, i), "must be kanban or list")
	}
	for i, f := range u.CardFields {
		k.field(f, fmt.Sprintf("%s.card_fields[%d]", at, i))
	}
	for i, f := range u.TableColumns {
		k.field(f, fmt.Sprintf("%s.table_columns[%d]", at, i))
	}
	for i, s := range u.CollapsedSteps {
		k.bad(!k.steps[s], fmt.Sprintf("%s.collapsed_steps[%d]", at, i), "is not a step of the workflow")
	}
	for i, h := range u.FieldHints {
		at := fmt.Sprintf("%s.field_hints[%d]", at, i)
		k.bad(!nameRE.MatchString(h.Key) || k.hints[h.Key] != nil, at+".key", "is not a field name, or is used twice")
		k.hints[h.Key] = h
		k.bad(!slices.Contains(fieldTypes, h.Type), at+".type", "is not a type of field that Flow knows")
		k.bad((h.Type == "enum") != (len(h.Options) > 0), at+".options", "an enum needs them, and only an enum has them")
	}
	for i, c := range u.ContentBlocks {
		k.block(c, fmt.Sprintf("%s.content_blocks[%d]", at, i))
	}
}

func (k *check) block(c *flowv1.WorkflowContentBlock, at string) {
	allowed, ok := blockFields[c.Type]
	k.bad(!ok, at+".type", "is not a block that Flow knows")
	if ok {
		k.only(c.ProtoReflect(), allowed, at, "type", "label")
	}
	k.bad(c.Type == "text" && (c.Text == "") == (c.Field == ""), at, "needs either text or field")
	k.bad(len(c.Fields) > maxFacts, at+".fields", "has more than %d entries", maxFacts)
	if c.Field != "" {
		k.field(c.Field, at+".field")
	}
	for i, f := range c.Fields {
		k.field(f, fmt.Sprintf("%s.fields[%d]", at, i))
	}
	k.fails(checkMarkdown(c.Text), at+".text")
	for i, l := range c.Links {
		at := fmt.Sprintf("%s.links[%d]", at, i)
		k.bad(blank(l.Label), at+".label", "is missing")
		k.fails(checkURL(l.Url), at+".url")
	}
}

func (k *check) preview(screens []*flowv1.WorkflowPreviewScreen) {
	names, examples := map[string]bool{}, 0
	for i, s := range screens {
		at := fmt.Sprintf("preview_screens[%d]", i)
		k.bad(blank(s.Name) || names[s.Name], at+".name", "is missing or used twice")
		names[s.Name] = true
		k.bad(!slices.Contains(screenKinds, s.Kind), at+".kind", "must be list, board, item or form")
		k.bad((s.Kind == "item" || s.Kind == "form") && len(s.Items) != 1, at+".items", "must have exactly one item")
		examples += len(s.Items)
		for j, e := range s.Items {
			k.example(e, fmt.Sprintf("%s.items[%d]", at, j))
		}
	}
	k.bad(examples > maxExamples, "preview_screens", "has more than %d items", maxExamples)
}

func (k *check) example(e *flowv1.WorkflowPreviewExample, at string) {
	k.bad(!k.steps[e.Step], at+".step", "is not a step of the workflow")
	k.bad(!slices.Contains(priorities, e.Priority), at+".priority", "is not a priority")
	k.fails(checkLinks(e.Title), at+".title")
	k.fails(checkLinks(e.Description), at+".description")
	for i, t := range e.Tags {
		k.fails(checkLinks(t), fmt.Sprintf("%s.tags[%d]", at, i))
	}
	seen := map[string]bool{}
	for i, f := range e.Fields {
		at := fmt.Sprintf("%s.fields[%d]", at, i)
		h := k.hints[f.Key]
		k.bad(h == nil || seen[f.Key], at+".key", "is not one of the field hints, or is used twice")
		seen[f.Key] = true
		if h != nil {
			k.fails(checkValue(f, h), at)
		}
	}
}

func checkValue(f *flowv1.WorkflowPreviewField, h *flowv1.WorkflowFieldHint) error {
	wrong := errors.New("is not a value of the type " + h.Type)
	switch x := f.Value.(type) {
	case *flowv1.WorkflowPreviewField_Text:
		switch {
		case h.Type == "markdown":
			return checkMarkdown(x.Text)
		case h.Type == "string", h.Type == "enum" && slices.Contains(h.Options, x.Text):
			return checkLinks(x.Text)
		}
	case *flowv1.WorkflowPreviewField_TextList:
		if h.Type != "string_list" {
			return wrong
		}
		for _, s := range x.TextList.GetItems() {
			if err := checkLinks(s); err != nil {
				return err
			}
		}
		return nil
	case *flowv1.WorkflowPreviewField_Number:
		if h.Type == "number" && numberRE.MatchString(x.Number) {
			return nil
		}
	case *flowv1.WorkflowPreviewField_Boolean:
		if h.Type == "boolean" {
			return nil
		}
	}
	return wrong
}
