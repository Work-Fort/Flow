// SPDX-License-Identifier: Apache-2.0
package config

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/Work-Fort/Flow/pkg/client"
)

// Reader is the read-only part of the Flow API that Export uses.
// *client.APIClient implements it.
type Reader interface {
	ListProjects(ctx context.Context) ([]client.Project, error)
	ListVocabularies(ctx context.Context) ([]client.Vocabulary, error)
	ListTemplates(ctx context.Context) ([]client.TemplateSummary, error)
	GetTemplate(ctx context.Context, idOrKey string) (*client.Template, error)
	GetProject(ctx context.Context, idOrKey string) (*client.Project, error)
	ListInstances(ctx context.Context) ([]client.Instance, error)
	GetInstance(ctx context.Context, idOrKey string) (*client.Instance, error)
	GetPolicy(ctx context.Context) (*client.Policy, error)
}

var _ Reader = (*client.APIClient)(nil)

// PolicyMode says whether Export reads the policy.
type PolicyMode int

const (
	// PolicyAuto reads the policy, and leaves it out (Config.Policy is nil,
	// with a warning) if the caller may not read it.
	PolicyAuto PolicyMode = iota
	// PolicyInclude reads the policy and fails with ErrPolicyForbidden if
	// the caller may not read it.
	PolicyInclude
	// PolicySkip does not read the policy.
	PolicySkip
)

// ErrPolicyForbidden is returned by Export with PolicyInclude when the
// caller lacks policy:read.
var ErrPolicyForbidden = errors.New("config: the policy can't be read (needs policy:read); skip it to export the rest")

// ExportOptions tune Export.
type ExportOptions struct {
	Policy PolicyMode
}

// ExportResult is an exported configuration.
type ExportResult struct {
	Config *Config
	// Warnings say what was left out or not resolved, and why.
	Warnings []string
}

// Incomplete reports whether objects had to be left out (Config.Skipped) or
// references could not be resolved (Config.Unresolved). A policy left out by
// PolicyAuto because the caller may not read it does not count.
func (r *ExportResult) Incomplete() bool {
	return len(r.Config.Skipped) > 0 || len(r.Config.Unresolved) > 0
}

func (r *ExportResult) skip(kind Kind, key string, err error) {
	s := SkippedObject{Kind: kind, Key: key, Reason: err.Error()}
	r.Config.Skipped = append(r.Config.Skipped, s)
	r.Warnings = append(r.Warnings, "left out: "+s.String())
}

// unresolved records that the reference field of an object has the raw ID id.
func (r *ExportResult) unresolved(kind Kind, key, field, id string, reason error) {
	u := UnresolvedReference{Kind: kind, Key: key, Field: field, ID: id, Reason: reason.Error(), unreadable: errors.Is(reason, errNotReadable)}
	r.Config.Unresolved = append(r.Config.Unresolved, u)
	r.Warnings = append(r.Warnings, "kept the ID of an unresolved reference: "+u.String())
}

// errNotReadable is why a reference to an object that exists, but that the
// caller may not read, can't be resolved.
var errNotReadable = errors.New("not readable")

// idLookup resolves the IDs of projects or instances to keys.
type idLookup struct {
	kind Kind
	// get asks for one object.
	get  func(ctx context.Context, id string) error
	keys map[string]string
	errs map[string]error
}

// key returns the key of the object id. The lists leave out the objects the
// caller may not read, so an unknown one is asked for: err wraps errNotReadable
// or says that it does not exist. fatal is an error that leaves this open.
func (l *idLookup) key(ctx context.Context, id string) (key string, err, fatal error) {
	if k, ok := l.keys[id]; ok {
		return k, nil, nil
	}
	if err, ok := l.errs[id]; ok {
		return "", err, nil
	}
	gerr := l.get(ctx, id)
	switch {
	case client.IsForbidden(gerr):
		err = fmt.Errorf("%s %w (needs %s:read): %s", l.kind, errNotReadable, l.kind, id)
	case gerr == nil || isStatus(gerr, http.StatusNotFound):
		err = fmt.Errorf("%s %s not found", l.kind, id)
	default:
		return "", nil, fmt.Errorf("config: get %s %s: %w", l.kind, id, gerr)
	}
	l.errs[id] = err
	return "", err, nil
}

func isStatus(err error, status int) bool {
	var apiErr *client.APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == status
}

// answered reports whether err is Flow's answer about one object, which must
// not stop the export of the others, and not a failure to reach Flow.
func answered(err error) bool {
	var apiErr *client.APIError
	return errors.As(err, &apiErr)
}

// Export reads the live configuration of the Flow behind r: every project,
// vocabulary, template (except built-ins) and instance, and the policy. IDs
// are resolved to keys and server-assigned IDs and timestamps are dropped;
// the result is normalized (see [Normalize]), so exporting the same state
// twice gives the same output. Export only reads.
//
// A reference that can't be resolved (say, a template's to another template's
// step, or an instance's to a project that is gone or that the caller may not
// read) keeps its raw ID and is listed in Config.Unresolved. An object that
// can't be read does not stop the rest either: it is left out and listed in
// Config.Skipped. Both give a warning. See [ExportResult.Incomplete].
func Export(ctx context.Context, r Reader, opts ExportOptions) (*ExportResult, error) {
	res := &ExportResult{Config: &Config{}}
	c := res.Config

	vocabs, err := r.ListVocabularies(ctx)
	if err != nil {
		return nil, fmt.Errorf("config: list vocabularies: %w", err)
	}
	vocabKeys := map[string]string{}
	for _, v := range vocabs {
		if v.Key == "" {
			return nil, fmt.Errorf("config: vocabulary %s has no key", v.ID)
		}
		vocabKeys[v.ID] = v.Key
		out := Vocabulary{Key: v.Key, Name: v.Name, Description: v.Description, ReleaseEvent: v.ReleaseEvent}
		for _, e := range v.Events {
			out.Events = append(out.Events, VocabularyEvent{
				EventType: e.EventType, MessageTemplate: e.MessageTemplate, MetadataKeys: e.MetadataKeys,
			})
		}
		c.Vocabularies = append(c.Vocabularies, out)
	}

	tmpls, err := r.ListTemplates(ctx)
	if err != nil {
		return nil, fmt.Errorf("config: list templates: %w", err)
	}
	tmplKeys := map[string]string{}
	for _, t := range tmpls {
		if t.Key == "" {
			return nil, fmt.Errorf("config: template %s has no key", t.ID)
		}
		tmplKeys[t.ID] = t.Key
	}
	for _, sum := range tmpls {
		if isBuiltinTemplateID(sum.ID) || IsBuiltinTemplateKey(sum.Key) {
			continue
		}
		t, err := r.GetTemplate(ctx, sum.ID)
		if err != nil && answered(err) {
			res.skip(KindTemplate, sum.Key, err)
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("config: get template %s: %w", sum.Key, err)
		}
		out, err := exportTemplate(t, func(field, id string, reason error) {
			res.unresolved(KindTemplate, sum.Key, field, id, reason)
		})
		if err != nil {
			res.skip(KindTemplate, sum.Key, err)
			continue
		}
		c.Templates = append(c.Templates, out)
	}

	projects, err := r.ListProjects(ctx)
	if err != nil {
		return nil, fmt.Errorf("config: list projects: %w", err)
	}
	projectKeys := map[string]string{}
	for _, p := range projects {
		if p.Key == "" {
			return nil, fmt.Errorf("config: project %s has no key", p.ID)
		}
		projectKeys[p.ID] = p.Key
		out := Project{
			Key: p.Key, Name: p.Name, Description: p.Description,
			ChannelName: p.ChannelName, RetentionDays: p.RetentionDays,
		}
		if p.TemplateID != "" {
			if out.Template, err = lookupKey(tmplKeys, p.TemplateID, "template"); err != nil {
				out.Template = p.TemplateID
				res.unresolved(KindProject, p.Key, "template", p.TemplateID, err)
			}
		}
		if p.VocabularyID != "" {
			if out.Vocabulary, err = lookupKey(vocabKeys, p.VocabularyID, "vocabulary"); err != nil {
				out.Vocabulary = p.VocabularyID
				res.unresolved(KindProject, p.Key, "vocabulary", p.VocabularyID, err)
			}
		}
		c.Projects = append(c.Projects, out)
	}

	instances, err := r.ListInstances(ctx)
	if err != nil {
		return nil, fmt.Errorf("config: list instances: %w", err)
	}
	projectLookup := &idLookup{kind: KindProject, keys: projectKeys, errs: map[string]error{},
		get: func(ctx context.Context, id string) error { _, err := r.GetProject(ctx, id); return err }}
	instanceKeys := map[string]string{}
	for _, sum := range instances {
		instanceKeys[sum.ID] = sum.Key
		if sum.Key == "" {
			return nil, fmt.Errorf("config: instance %s has no key", sum.ID)
		}
		in, err := r.GetInstance(ctx, sum.ID)
		if err != nil && answered(err) {
			res.skip(KindInstance, sum.Key, err)
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("config: get instance %s: %w", sum.Key, err)
		}
		out := Instance{Key: in.Key, Name: in.Name, TeamID: in.TeamID, Lead: in.Lead, Status: in.Status, UIConfig: in.UIConfig, MaxWIP: in.MaxWIP, Protected: in.Protected}
		if out.Template, err = lookupKey(tmplKeys, in.TemplateID, "template"); err != nil {
			out.Template = in.TemplateID
			res.unresolved(KindInstance, in.Key, "template", in.TemplateID, err)
		}
		if in.ProjectID != "" {
			key, err, fatal := projectLookup.key(ctx, in.ProjectID)
			if fatal != nil {
				return nil, fatal
			}
			if err != nil {
				key = in.ProjectID
				res.unresolved(KindInstance, in.Key, "project", in.ProjectID, err)
			}
			out.Project = key
		}
		for _, ic := range in.IntegrationConfigs {
			out.IntegrationConfigs = append(out.IntegrationConfigs, IntegrationConfig{AdapterType: ic.AdapterType, Config: ic.Config})
		}
		out.Rules, out.AcceptsItemsFrom = in.Rules, in.AcceptsItemsFrom
		c.Instances = append(c.Instances, out)
	}

	if opts.Policy != PolicySkip {
		pol, err := r.GetPolicy(ctx)
		switch {
		case err != nil && client.IsForbidden(err):
			if opts.Policy == PolicyInclude {
				return nil, fmt.Errorf("%w: %w", ErrPolicyForbidden, err)
			}
			res.Warnings = append(res.Warnings, "policy left out: the caller may not read it (needs policy:read)")
		case err != nil:
			return nil, fmt.Errorf("config: get policy: %w", err)
		default:
			instanceLookup := &idLookup{kind: KindInstance, keys: instanceKeys, errs: map[string]error{},
				get: func(ctx context.Context, id string) error { _, err := r.GetInstance(ctx, id); return err }}
			if c.Policy, err = exportPolicy(ctx, pol, projectLookup, instanceLookup, res); err != nil {
				return nil, err
			}
		}
	}

	if err := Normalize(c); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	return res, nil
}

func lookupKey(keys map[string]string, id, field string) (string, error) {
	if k, ok := keys[id]; ok {
		return k, nil
	}
	return "", fmt.Errorf("%s %s not found", field, id)
}

// exportTemplate converts a template. A reference to a step or transition that
// the template does not have keeps its ID and is reported to unresolved.
func exportTemplate(t *client.Template, unresolved func(field, id string, reason error)) (Template, error) {
	out := Template{Key: t.Key, Name: t.Name, Description: t.Description, UIConfig: t.UIConfig, Protected: t.Protected}
	fail := func(format string, args ...any) (Template, error) {
		return Template{}, fmt.Errorf(format, args...)
	}
	resolve := func(keys map[string]string, what, field, id string) string {
		if k, ok := keys[id]; ok {
			return k
		}
		unresolved(field, id, fmt.Errorf("%s is not a %s of this template", id, what))
		return id
	}
	stepKeys := map[string]string{}
	for _, s := range t.Steps {
		if s.Key == "" {
			return fail("step %s has no key", s.ID)
		}
		stepKeys[s.ID] = s.Key
	}
	for _, s := range t.Steps {
		st := Step{Key: s.Key, Name: s.Name, Type: s.Type, Position: s.Position}
		if tw := s.TimedWake; tw != nil {
			st.TimedWake = &TimedWake{
				AtField: tw.AtField, DefaultTimeUTC: tw.DefaultTimeUTC, AgentID: tw.AgentID,
				Prompt: tw.Prompt, OnlyInStep: tw.OnlyInStep,
			}
		}
		if a := s.Approval; a != nil {
			st.Approval = &Approval{
				Mode: a.Mode, RequiredApprovers: a.RequiredApprovers,
				ApproverRoleID: a.ApproverRoleID, NoSelfApproval: a.NoSelfApproval, Subject: a.Subject,
				RequireSignature: a.RequireSignature, AllowNonApproverClose: a.AllowNonApproverClose,
				HumanOnly: a.HumanOnly, AllowedApprovers: a.AllowedApprovers,
			}
			if a.RejectionStepID != "" {
				st.Approval.RejectionStep = resolve(stepKeys, "step", rejectionStepField(s.Key), a.RejectionStepID)
			}
		}
		out.Steps = append(out.Steps, st)
	}
	trKeys := map[string]string{}
	for _, tr := range t.Transitions {
		if tr.Key == "" {
			return fail("transition %s has no key", tr.ID)
		}
		trKeys[tr.ID] = tr.Key
		from := resolve(stepKeys, "step", transitionField(tr.Key, "from"), tr.FromStepID)
		to := resolve(stepKeys, "step", transitionField(tr.Key, "to"), tr.ToStepID)
		out.Transitions = append(out.Transitions, Transition{
			Key: tr.Key, Name: tr.Name, From: from, To: to, Guard: tr.Guard, RequiredRoleID: tr.RequiredRoleID,
		})
	}
	for _, h := range t.IntegrationHooks {
		hook := IntegrationHook{Event: h.Event, AdapterType: h.AdapterType, Action: h.Action, Config: h.Config}
		if h.TransitionID != "" {
			hook.Transition = resolve(trKeys, "transition", hookTransitionField(hook), h.TransitionID)
		}
		out.IntegrationHooks = append(out.IntegrationHooks, hook)
	}
	return out, nil
}

// exportPolicy converts the live policy. The projects and instances that its
// rules name by ID are named by key instead. An ID that can't be resolved is
// kept, so that the policy, which is applied as a whole, still has the rule; so
// is every other pattern.
func exportPolicy(ctx context.Context, p *client.Policy, projects, instances *idLookup, res *ExportResult) (*Policy, error) {
	out := &Policy{Groups: p.Groups}
	for _, r := range p.Flow {
		rule := PolicyRule{ID: r.ID, Description: r.Description, Project: r.Project, Principals: r.Principals, Capabilities: r.Capabilities}
		if strings.HasPrefix(r.Project, "prj_") && !strings.ContainsAny(r.Project, "*?[") {
			key, err, fatal := projects.key(ctx, r.Project)
			switch {
			case fatal != nil:
				return nil, fatal
			case err != nil:
				res.unresolved(KindPolicy, PolicyKey, ruleProjectField(r.ID), r.Project, err)
			default:
				rule.Project, rule.ProjectKey = "", key
			}
		}
		for _, inst := range r.Instances {
			if strings.HasPrefix(inst, "ins_") {
				key, err, fatal := instances.key(ctx, inst)
				switch {
				case fatal != nil:
					return nil, fatal
				case err != nil:
					res.unresolved(KindPolicy, PolicyKey, ruleInstancesField(r.ID), inst, err)
				default:
					inst = key
				}
			}
			rule.Instances = append(rule.Instances, inst)
		}
		out.Rules = append(out.Rules, rule)
	}
	return out, nil
}
