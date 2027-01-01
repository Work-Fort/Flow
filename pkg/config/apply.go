// SPDX-License-Identifier: Apache-2.0
package config

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Work-Fort/Flow/pkg/client"
)

// Writer is the part of the Flow API that Apply uses. *client.APIClient
// implements it.
type Writer interface {
	Reader
	CreateVocabulary(ctx context.Context, in client.VocabularyInput) (*client.Vocabulary, error)
	UpdateVocabulary(ctx context.Context, idOrKey string, in client.VocabularyInput) (*client.Vocabulary, error)
	DeleteVocabulary(ctx context.Context, idOrKey string) error
	CreateTemplate(ctx context.Context, in client.TemplateCreate) (*client.Template, error)
	UpdateTemplate(ctx context.Context, idOrKey string, in client.TemplatePatch) (*client.Template, error)
	DeleteTemplate(ctx context.Context, idOrKey string) error
	CreateProject(ctx context.Context, in client.ProjectCreate) (*client.Project, error)
	UpdateProject(ctx context.Context, idOrKey string, in client.ProjectPatch) (*client.Project, error)
	DeleteProject(ctx context.Context, idOrKey string) error
	CreateInstance(ctx context.Context, in client.InstanceCreate) (*client.Instance, error)
	UpdateInstance(ctx context.Context, idOrKey string, in client.InstancePatch) (*client.Instance, error)
	DeleteInstance(ctx context.Context, idOrKey string) error
	ListWorkItemRefs(ctx context.Context, instanceIDOrKey, stepID string) ([]client.WorkItemRef, error)
	ReplacePolicy(ctx context.Context, in client.PolicyReplace) (*client.PolicyRevision, error)
	MarkConfigDeployed(ctx context.Context, kind, idOrKey string) error
}

var _ Writer = (*client.APIClient)(nil)

// ApplyOptions tune Apply.
type ApplyOptions struct {
	// AllowDeletes allows the plan's deletes.
	AllowDeletes bool
	// AllowDestructive allows every destructive action: deletes, and updates
	// that remove sub-objects (steps, transitions, integration hooks or
	// configs, vocabulary events, policy groups or rules). Even then a step
	// that holds work items is never removed.
	AllowDestructive bool
	// SkipMark leaves declared objects that already match unmarked. By
	// default Apply marks them as deployed from config files, as it does
	// every object it writes.
	SkipMark bool
}

// AppliedAction is an action Apply carried out.
type AppliedAction struct {
	Kind Kind   `json:"kind"`
	Key  string `json:"key"`
	Op   Op     `json:"op"`
	// ID is the object's Flow ID, when known.
	ID string `json:"id,omitempty"`
}

// FailedAction is the action Apply stopped at.
type FailedAction struct {
	Kind  Kind   `json:"kind"`
	Key   string `json:"key"`
	Op    Op     `json:"op"`
	Error string `json:"error"`
}

// ApplyResult says what Apply did.
type ApplyResult struct {
	// Applied are the actions carried out, in order.
	Applied []AppliedAction `json:"applied"`
	// Failed is the action Apply stopped at, if any. Actions after it were
	// not attempted.
	Failed *FailedAction `json:"failed,omitempty"`
	// Marked lists the declared objects that already matched and were
	// (re)marked as deployed from config files.
	Marked []ObjectRef `json:"marked,omitempty"`
}

// RefusedError is returned by Apply, before it writes anything, when the plan
// has actions the options don't allow or that can't be carried out.
type RefusedError struct {
	Reasons []string
}

func (e *RefusedError) Error() string {
	return fmt.Sprintf("config: apply refused, nothing was changed:\n  %s", strings.Join(e.Reasons, "\n  "))
}

// ErrRefused matches every *RefusedError with errors.Is.
var ErrRefused = errors.New("config: apply refused")

// Is makes errors.Is(err, ErrRefused) true.
func (e *RefusedError) Is(target error) bool { return target == ErrRefused }

// ActionError is returned by Apply when an action fails; the result says
// which actions were carried out before it.
type ActionError struct {
	Kind Kind
	Key  string
	Op   Op
	Err  error
}

func (e *ActionError) Error() string {
	return fmt.Sprintf("config: %s %s %q: %v", e.Op, e.Kind, e.Key, e.Err)
}

func (e *ActionError) Unwrap() error { return e.Err }

// Apply carries out plan against the Flow behind w: creates and updates in
// dependency order (vocabularies, templates, projects, instances, policy),
// then deletes in reverse order, as [Plan] lists them. Objects are named by
// key; Flow resolves keys to IDs, and steps and transitions keep their IDs
// so work items stay where they are.
//
// Before writing anything Apply refuses (with a *RefusedError) deletes and
// destructive updates the options don't allow, changes Flow can't make in
// place (an instance's template, project or team), built-in templates,
// removing a step that holds work items, writing references that are still raw
// IDs (see [Action].Unresolved), and plans with declared objects that could not
// be compared (see [PlanResult].NotCompared). It stops at the first failing
// action (with an *ActionError) and the result lists what was applied.
//
// Every write is a config-apply write (see client.WithConfigApply): Flow
// marks the object as deployed from config files and requires
// policy:operate. Unless opts.SkipMark, declared objects that already match
// are marked too. The policy is replaced in one revision, which needs
// policy:super_admin if it changes who is a super admin. Applying a plan and
// planning again shows no changes.
func Apply(ctx context.Context, w Writer, plan *PlanResult, opts ApplyOptions) (*ApplyResult, error) {
	res := &ApplyResult{Applied: []AppliedAction{}}
	if plan == nil {
		return res, nil
	}
	if err := checkPlan(plan, opts); err != nil {
		return res, err
	}
	ctx = client.WithConfigApply(ctx)
	if err := checkLiveItems(ctx, w, plan); err != nil {
		return res, err
	}
	for _, a := range plan.Actions {
		id, err := applyAction(ctx, w, a)
		if err != nil {
			res.Failed = &FailedAction{Kind: a.Kind, Key: a.Key, Op: a.Op, Error: err.Error()}
			return res, &ActionError{Kind: a.Kind, Key: a.Key, Op: a.Op, Err: err}
		}
		res.Applied = append(res.Applied, AppliedAction{Kind: a.Kind, Key: a.Key, Op: a.Op, ID: id})
	}
	if !opts.SkipMark {
		for _, ref := range plan.Unchanged {
			if ref.Kind == KindPolicy {
				continue
			}
			if err := w.MarkConfigDeployed(ctx, string(ref.Kind), ref.Key); err != nil {
				return res, &ActionError{Kind: ref.Kind, Key: ref.Key, Op: "mark", Err: err}
			}
			res.Marked = append(res.Marked, ref)
		}
	}
	return res, nil
}

// immutableInstanceFields are the fields that apply doesn't change, with what to
// do instead.
var immutableInstanceFields = map[string]string{
	"template": "delete and recreate the instance",
	"project":  "move it with 'flow instances update --project' first",
	"team_id":  "move it with 'flow instances update --team' first",
}

func checkPlan(plan *PlanResult, opts ApplyOptions) error {
	var reasons []string
	for _, s := range plan.NotCompared {
		reasons = append(reasons, s.String()+": can't be compared with the live one; fix that, or take it out of the files")
	}
	for _, a := range plan.Actions {
		name := fmt.Sprintf("%s %q", a.Kind, a.Key)
		if a.Kind == KindTemplate && IsBuiltinTemplateKey(a.Key) {
			reasons = append(reasons, name+": built-in templates are read-only")
			continue
		}
		switch a.Op {
		case OpDelete:
			if !opts.AllowDeletes && !opts.AllowDestructive {
				reasons = append(reasons, "delete "+name+": deletes need --allow-deletes")
			}
		case OpUpdate:
			if a.Destructive && !opts.AllowDestructive {
				var removed []string
				for _, ch := range a.Changes {
					if ch.Destructive {
						removed = append(removed, ch.Path)
					}
				}
				reasons = append(reasons, fmt.Sprintf("update %s removes %s: destructive updates need --allow-destructive",
					name, strings.Join(removed, ", ")))
			}
			if a.Kind == KindInstance {
				for _, ch := range a.Changes {
					if hint, ok := immutableInstanceFields[ch.Path]; ok {
						reasons = append(reasons, fmt.Sprintf("update %s: %s can't be changed in place (%s)", name, ch.Path, hint))
					}
				}
			}
			fallthrough
		case OpCreate:
			// The policy takes raw IDs, and an update of an instance does not
			// write its references.
			if a.Kind != KindPolicy && (a.Kind != KindInstance || a.Op == OpCreate) {
				for _, u := range a.Unresolved {
					reasons = append(reasons, fmt.Sprintf("%s %s: %s is the unresolved ID %s; set it to a key in the files", a.Op, name, u.Field, u.ID))
				}
			}
			if a.Desired == nil {
				reasons = append(reasons, fmt.Sprintf("%s %s: the plan has no desired object", a.Op, name))
			}
		default:
			reasons = append(reasons, fmt.Sprintf("%s: unknown operation %q", name, a.Op))
		}
	}
	if len(reasons) > 0 {
		return &RefusedError{Reasons: reasons}
	}
	return nil
}

// removedSteps returns the keys of the steps a template update removes.
func removedSteps(a Action) []string {
	var keys []string
	for _, ch := range a.Changes {
		if k, ok := strings.CutPrefix(ch.Path, "steps."); ok && ch.Destructive && !strings.Contains(k, ".") {
			keys = append(keys, k)
		}
	}
	return keys
}

// checkLiveItems refuses, before any write, to remove a step that holds work
// items or to delete an instance that has them. Flow refuses both too; the
// check here keeps Apply from stopping half way.
func checkLiveItems(ctx context.Context, w Writer, plan *PlanResult) error {
	var reasons []string
	var instances []client.Instance
	loaded := false
	for _, a := range plan.Actions {
		switch {
		case a.Kind == KindTemplate && a.Op == OpUpdate:
			keys := removedSteps(a)
			if len(keys) == 0 {
				continue
			}
			t, err := w.GetTemplate(ctx, a.Key)
			if err != nil {
				return fmt.Errorf("config: get template %s: %w", a.Key, err)
			}
			if !loaded {
				if instances, err = w.ListInstances(ctx); err != nil {
					return fmt.Errorf("config: list instances: %w", err)
				}
				loaded = true
			}
			for _, key := range keys {
				stepID := ""
				for _, s := range t.Steps {
					if s.Key == key {
						stepID = s.ID
					}
				}
				if stepID == "" {
					continue
				}
				for _, in := range instances {
					if in.TemplateID != t.ID {
						continue
					}
					items, err := w.ListWorkItemRefs(ctx, in.ID, stepID)
					if err != nil {
						return fmt.Errorf("config: list work items of instance %s: %w", in.Key, err)
					}
					if len(items) > 0 {
						reasons = append(reasons, fmt.Sprintf("update template %q: step %q holds %d work item(s) in instance %q; move them before removing the step",
							a.Key, key, len(items), in.Key))
					}
				}
			}
		case a.Kind == KindInstance && a.Op == OpDelete:
			items, err := w.ListWorkItemRefs(ctx, a.Key, "")
			if err != nil {
				return fmt.Errorf("config: list work items of instance %s: %w", a.Key, err)
			}
			if len(items) > 0 {
				reasons = append(reasons, fmt.Sprintf("delete instance %q: it has %d work item(s)", a.Key, len(items)))
			}
		}
	}
	if len(reasons) > 0 {
		return &RefusedError{Reasons: reasons}
	}
	return nil
}

func applyAction(ctx context.Context, w Writer, a Action) (string, error) {
	switch a.Kind {
	case KindVocabulary:
		return applyVocabulary(ctx, w, a)
	case KindTemplate:
		return applyTemplate(ctx, w, a)
	case KindProject:
		return applyProject(ctx, w, a)
	case KindInstance:
		return applyInstance(ctx, w, a)
	case KindPolicy:
		return applyPolicy(ctx, w, a)
	}
	return "", fmt.Errorf("unknown kind %q", a.Kind)
}

func applyVocabulary(ctx context.Context, w Writer, a Action) (string, error) {
	if a.Op == OpDelete {
		return "", w.DeleteVocabulary(ctx, a.Key)
	}
	v, ok := a.Desired.(*Vocabulary)
	if !ok {
		return "", fmt.Errorf("desired object is %T, not a vocabulary", a.Desired)
	}
	in := client.VocabularyInput{Name: v.Name, Description: v.Description, ReleaseEvent: v.ReleaseEvent}
	for _, e := range v.Events {
		in.Events = append(in.Events, client.VocabularyEventInput{
			EventType: e.EventType, MessageTemplate: e.MessageTemplate, MetadataKeys: e.MetadataKeys,
		})
	}
	var out *client.Vocabulary
	var err error
	if a.Op == OpCreate {
		in.Key = v.Key
		out, err = w.CreateVocabulary(ctx, in)
	} else {
		out, err = w.UpdateVocabulary(ctx, a.Key, in)
	}
	if err != nil {
		return "", err
	}
	return out.ID, nil
}

func applyTemplate(ctx context.Context, w Writer, a Action) (string, error) {
	if a.Op == OpDelete {
		return "", w.DeleteTemplate(ctx, a.Key)
	}
	t, ok := a.Desired.(*Template)
	if !ok {
		return "", fmt.Errorf("desired object is %T, not a template", a.Desired)
	}
	var live *client.Template
	if a.Op == OpCreate {
		ui, err := rawJSON(t.UIConfig)
		if err != nil {
			return "", fmt.Errorf("ui_config: %w", err)
		}
		if live, err = w.CreateTemplate(ctx, client.TemplateCreate{
			Name: t.Name, Key: t.Key, Description: t.Description, UIConfig: ui, Protected: t.Protected,
		}); err != nil {
			return "", err
		}
	} else {
		var err error
		if live, err = w.GetTemplate(ctx, a.Key); err != nil {
			return "", err
		}
	}
	patch, err := templatePatch(t, live)
	if err != nil {
		return "", err
	}
	out, err := w.UpdateTemplate(ctx, live.ID, patch)
	if err != nil {
		return live.ID, err
	}
	return out.ID, nil
}

// templatePatch builds the update that makes live match t. Steps and
// transitions that exist (by key) keep their IDs; new ones get new IDs.
func templatePatch(t *Template, live *client.Template) (client.TemplatePatch, error) {
	stepIDs := map[string]string{}
	trIDs := map[string]string{}
	for _, s := range live.Steps {
		stepIDs[s.Key] = s.ID
	}
	for _, tr := range live.Transitions {
		trIDs[tr.Key] = tr.ID
	}
	newStepIDs := map[string]string{}
	for _, s := range t.Steps {
		id := stepIDs[s.Key]
		if id == "" {
			id = newID("stp")
		}
		newStepIDs[s.Key] = id
	}
	steps := make([]client.StepInput, 0, len(t.Steps))
	for _, s := range t.Steps {
		in := client.StepInput{ID: newStepIDs[s.Key], Key: s.Key, Name: s.Name, Type: s.Type, Position: s.Position}
		if tw := s.TimedWake; tw != nil {
			in.TimedWake = &client.StepTimedWake{
				AtField: tw.AtField, DefaultTimeUTC: tw.DefaultTimeUTC, AgentID: tw.AgentID,
				Prompt: tw.Prompt, OnlyInStep: tw.OnlyInStep,
			}
		}
		if ap := s.Approval; ap != nil {
			in.Approval = &client.StepApprovalInput{
				Mode: ap.Mode, RequiredApprovers: ap.RequiredApprovers,
				ApproverRoleID: ap.ApproverRoleID, NoSelfApproval: ap.NoSelfApproval, Subject: ap.Subject,
				RequireSignature: ap.RequireSignature, AllowNonApproverClose: ap.AllowNonApproverClose,
				HumanOnly: ap.HumanOnly, AllowedApprovers: ap.AllowedApprovers,
			}
			if ap.RejectionStep != "" {
				id, ok := newStepIDs[ap.RejectionStep]
				if !ok {
					return client.TemplatePatch{}, fmt.Errorf("step %q: rejection step %q is not declared", s.Key, ap.RejectionStep)
				}
				in.Approval.RejectionStepID = id
			}
		}
		steps = append(steps, in)
	}
	newTrIDs := map[string]string{}
	transitions := make([]client.TransitionInput, 0, len(t.Transitions))
	for _, tr := range t.Transitions {
		id := trIDs[tr.Key]
		if id == "" {
			id = newID("trn")
		}
		newTrIDs[tr.Key] = id
		from, okF := newStepIDs[tr.From]
		to, okT := newStepIDs[tr.To]
		if !okF || !okT {
			return client.TemplatePatch{}, fmt.Errorf("transition %q: step %q or %q is not declared", tr.Key, tr.From, tr.To)
		}
		transitions = append(transitions, client.TransitionInput{
			ID: id, Key: tr.Key, Name: tr.Name, FromStepID: from, ToStepID: to,
			Guard: tr.Guard, RequiredRoleID: tr.RequiredRoleID,
		})
	}
	hooks := make([]client.IntegrationHookInput, 0, len(t.IntegrationHooks))
	for _, h := range t.IntegrationHooks {
		in := client.IntegrationHookInput{Event: h.Event, AdapterType: h.AdapterType, Action: h.Action}
		if h.Transition != "" {
			id, ok := newTrIDs[h.Transition]
			if !ok {
				return client.TemplatePatch{}, fmt.Errorf("integration hook: transition %q is not declared", h.Transition)
			}
			in.TransitionID = id
		}
		cfg, err := rawJSON(h.Config)
		if err != nil {
			return client.TemplatePatch{}, fmt.Errorf("integration hook config: %w", err)
		}
		in.Config = cfg
		hooks = append(hooks, in)
	}
	ui, err := rawJSON(t.UIConfig)
	if err != nil {
		return client.TemplatePatch{}, fmt.Errorf("ui_config: %w", err)
	}
	if ui == nil {
		ui = json.RawMessage("null")
	}
	return client.TemplatePatch{
		Name: t.Name, Description: t.Description, ClearDescription: t.Description == "",
		Steps: &steps, Transitions: &transitions, IntegrationHooks: &hooks, UIConfig: ui, Protected: &t.Protected,
	}, nil
}

func applyProject(ctx context.Context, w Writer, a Action) (string, error) {
	if a.Op == OpDelete {
		return "", w.DeleteProject(ctx, a.Key)
	}
	p, ok := a.Desired.(*Project)
	if !ok {
		return "", fmt.Errorf("desired object is %T, not a project", a.Desired)
	}
	var out *client.Project
	var err error
	if a.Op == OpCreate {
		out, err = w.CreateProject(ctx, client.ProjectCreate{
			Name: p.Name, Key: p.Key, Description: p.Description, TemplateID: p.Template,
			ChannelName: p.ChannelName, VocabularyID: p.Vocabulary, RetentionDays: p.RetentionDays,
		})
	} else {
		out, err = w.UpdateProject(ctx, a.Key, client.ProjectPatch{
			Name: p.Name, Description: p.Description, ClearDescription: p.Description == "",
			TemplateID: p.Template, ClearTemplateID: p.Template == "",
			ChannelName: p.ChannelName, VocabularyID: p.Vocabulary,
			RetentionDays: p.RetentionDays, ClearRetentionDays: p.RetentionDays == nil,
		})
	}
	if err != nil {
		return "", err
	}
	return out.ID, nil
}

func applyInstance(ctx context.Context, w Writer, a Action) (string, error) {
	if a.Op == OpDelete {
		return "", w.DeleteInstance(ctx, a.Key)
	}
	in, ok := a.Desired.(*Instance)
	if !ok {
		return "", fmt.Errorf("desired object is %T, not an instance", a.Desired)
	}
	cfgs := make([]client.IntegrationConfigInput, 0, len(in.IntegrationConfigs))
	for _, ic := range in.IntegrationConfigs {
		cfg, err := rawJSON(ic.Config)
		if err != nil {
			return "", fmt.Errorf("integration config %s: %w", ic.AdapterType, err)
		}
		if cfg == nil {
			cfg = json.RawMessage("{}")
		}
		cfgs = append(cfgs, client.IntegrationConfigInput{AdapterType: ic.AdapterType, Config: cfg})
	}
	ui, err := rawJSON(in.UIConfig)
	if err != nil {
		return "", fmt.Errorf("ui_config: %w", err)
	}
	status := in.Status
	if status == "" {
		status = defaultInstanceStatus
	}
	if a.Op == OpCreate {
		out, err := w.CreateInstance(ctx, client.InstanceCreate{
			TemplateID: in.Template, TeamID: in.TeamID, Lead: in.Lead, ProjectID: in.Project,
			Name: in.Name, Key: in.Key, IntegrationConfigs: cfgs, UIConfig: ui,
			Rules: in.Rules, AcceptsItemsFrom: in.AcceptsItemsFrom, MaxWIP: in.MaxWIP, Protected: in.Protected,
		})
		if err != nil {
			return "", err
		}
		if status != defaultInstanceStatus {
			if _, err := w.UpdateInstance(ctx, out.ID, client.InstancePatch{Status: status}); err != nil {
				return out.ID, err
			}
		}
		return out.ID, nil
	}
	if ui == nil {
		ui = json.RawMessage("null")
	}
	rules := append([]client.Rule{}, in.Rules...)
	accepts := append([]string{}, in.AcceptsItemsFrom...)
	out, err := w.UpdateInstance(ctx, a.Key, client.InstancePatch{
		Name: in.Name, Status: status, IntegrationConfigs: &cfgs, UIConfig: ui,
		Rules: &rules, AcceptsItemsFrom: &accepts, Lead: &in.Lead, MaxWIP: &in.MaxWIP, Protected: &in.Protected,
	})
	if err != nil {
		return "", err
	}
	return out.ID, nil
}

func applyPolicy(ctx context.Context, w Writer, a Action) (string, error) {
	if a.Op == OpDelete {
		return "", errors.New("the policy can't be deleted")
	}
	p, ok := a.Desired.(*Policy)
	if !ok {
		return "", fmt.Errorf("desired object is %T, not a policy", a.Desired)
	}
	live, err := w.GetPolicy(ctx)
	if err != nil {
		return "", fmt.Errorf("get policy: %w", err)
	}
	in := client.PolicyReplace{
		ExpectedRevision: live.Revision,
		Comment:          "flow config apply",
		Groups:           map[string][]string{},
	}
	for g, members := range p.Groups {
		in.Groups[g] = append([]string{}, members...)
	}
	projectIDs := map[string]string{}
	for _, r := range p.Rules {
		rule := client.PolicyRule{
			ID: r.ID, Description: r.Description, Project: r.Project,
			Principals: r.Principals, Capabilities: r.Capabilities,
		}
		if r.ProjectKey != "" {
			id, ok := projectIDs[r.ProjectKey]
			if !ok {
				prj, err := w.GetProject(ctx, r.ProjectKey)
				if err != nil {
					return "", fmt.Errorf("rule project %q: %w", r.ProjectKey, err)
				}
				id = prj.ID
				projectIDs[r.ProjectKey] = id
			}
			rule.Project = id
		}
		for _, ref := range r.Instances {
			// By ID, so the rule stays with the instance when its key changes.
			if !strings.HasPrefix(ref, "ins_") {
				inst, err := w.GetInstance(ctx, ref)
				if err != nil {
					return "", fmt.Errorf("rule instance %q: %w", ref, err)
				}
				ref = inst.ID
			}
			rule.Instances = append(rule.Instances, ref)
		}
		in.Flow = append(in.Flow, rule)
	}
	rev, err := w.ReplacePolicy(ctx, in)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("revision %d", rev.Revision), nil
}

// rawJSON marshals an opaque value; nil stays nil.
func rawJSON(v any) (json.RawMessage, error) {
	if v == nil {
		return nil, nil
	}
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	if string(data) == "null" {
		return nil, nil
	}
	return data, nil
}

// newID returns a client-chosen ID for a new step or transition, in the
// form Flow uses ("stp_1a2b3c4d5e6f").
func newID(prefix string) string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return prefix + "_" + hex.EncodeToString(b[:])
}
