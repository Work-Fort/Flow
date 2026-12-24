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
	// Warnings say what was left out and why.
	Warnings []string
}

// Incomplete reports whether objects had to be left out (Config.Skipped). A
// policy left out by PolicyAuto because the caller may not read it does not
// count.
func (r *ExportResult) Incomplete() bool { return len(r.Config.Skipped) > 0 }

func (r *ExportResult) skip(kind Kind, key string, err error) {
	s := SkippedObject{Kind: kind, Key: key, Reason: err.Error()}
	r.Config.Skipped = append(r.Config.Skipped, s)
	r.Warnings = append(r.Warnings, "left out: "+s.String())
}

// errProjectNotReadable is why an object of a project that the caller may not
// read is left out: its project can't be named by key.
var errProjectNotReadable = errors.New("project not readable (needs project:read)")

// projectLookup resolves project IDs to keys.
type projectLookup struct {
	r    Reader
	keys map[string]string
	errs map[string]error
}

// key returns the key of the project id. ListProjects leaves out the projects
// the caller may not read, so an unknown one is asked for: the error is
// errProjectNotReadable or says that it does not exist. fatal is an error that
// leaves this open.
func (p *projectLookup) key(ctx context.Context, id string) (key string, err, fatal error) {
	if k, ok := p.keys[id]; ok {
		return k, nil, nil
	}
	if err, ok := p.errs[id]; ok {
		return "", err, nil
	}
	_, gerr := p.r.GetProject(ctx, id)
	switch {
	case client.IsForbidden(gerr):
		err = fmt.Errorf("%w: %s", errProjectNotReadable, id)
	case gerr == nil || isStatus(gerr, http.StatusNotFound):
		err = fmt.Errorf("project %s not found", id)
	default:
		return "", nil, fmt.Errorf("config: get project %s: %w", id, gerr)
	}
	p.errs[id] = err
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
// An object that can't be exported (say, a template that refers to another
// template's step, or an instance of a project the caller may not read) does
// not stop the rest: it is left out, with a warning, and listed in
// Config.Skipped. See [ExportResult.Incomplete].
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
		out, err := exportTemplate(t)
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
				res.skip(KindProject, p.Key, err)
				continue
			}
		}
		if p.VocabularyID != "" {
			if out.Vocabulary, err = lookupKey(vocabKeys, p.VocabularyID, "vocabulary"); err != nil {
				res.skip(KindProject, p.Key, err)
				continue
			}
		}
		c.Projects = append(c.Projects, out)
	}

	instances, err := r.ListInstances(ctx)
	if err != nil {
		return nil, fmt.Errorf("config: list instances: %w", err)
	}
	lookup := &projectLookup{r: r, keys: projectKeys, errs: map[string]error{}}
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
		out := Instance{Key: in.Key, Name: in.Name, TeamID: in.TeamID, Lead: in.Lead, Status: in.Status, UIConfig: in.UIConfig}
		if out.Template, err = lookupKey(tmplKeys, in.TemplateID, "template"); err != nil {
			res.skip(KindInstance, in.Key, err)
			continue
		}
		if in.ProjectID != "" {
			key, err, fatal := lookup.key(ctx, in.ProjectID)
			if fatal != nil {
				return nil, fatal
			}
			if err != nil {
				res.skip(KindInstance, in.Key, err)
				continue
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
			unreadable, err := unreadableRule(ctx, pol, lookup)
			if err != nil {
				return nil, err
			}
			if unreadable != nil {
				res.skip(KindPolicy, PolicyKey, unreadable)
			} else {
				c.Policy = exportPolicy(pol, projectKeys, instanceKeys)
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

func exportTemplate(t *client.Template) (Template, error) {
	out := Template{Key: t.Key, Name: t.Name, Description: t.Description, UIConfig: t.UIConfig}
	fail := func(format string, args ...any) (Template, error) {
		return Template{}, fmt.Errorf(format, args...)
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
			}
			if a.RejectionStepID != "" {
				k, ok := stepKeys[a.RejectionStepID]
				if !ok {
					return fail("step %q: rejection step %s is not a step of this template", s.Key, a.RejectionStepID)
				}
				st.Approval.RejectionStep = k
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
		from, okF := stepKeys[tr.FromStepID]
		to, okT := stepKeys[tr.ToStepID]
		if !okF || !okT {
			return fail("transition %q: step %s or %s is not a step of this template", tr.Key, tr.FromStepID, tr.ToStepID)
		}
		out.Transitions = append(out.Transitions, Transition{
			Key: tr.Key, Name: tr.Name, From: from, To: to, Guard: tr.Guard, RequiredRoleID: tr.RequiredRoleID,
		})
	}
	for _, h := range t.IntegrationHooks {
		hook := IntegrationHook{Event: h.Event, AdapterType: h.AdapterType, Action: h.Action, Config: h.Config}
		if h.TransitionID != "" {
			k, ok := trKeys[h.TransitionID]
			if !ok {
				return fail("integration hook %s: transition %s is not a transition of this template", h.ID, h.TransitionID)
			}
			hook.Transition = k
		}
		out.IntegrationHooks = append(out.IntegrationHooks, hook)
	}
	return out, nil
}

// unreadableRule returns why the policy can't be exported, if one of its rules
// is for the ID of a project the caller may not read. The whole policy is then
// left out, not just the rule: a policy is applied as a whole, so a declared
// policy without the rule would revoke what it grants. A rule for a project
// that does not exist stays as it is.
func unreadableRule(ctx context.Context, p *client.Policy, lookup *projectLookup) (reason, fatal error) {
	for _, r := range p.Flow {
		if !strings.HasPrefix(r.Project, "prj_") || strings.ContainsAny(r.Project, "*?[") {
			continue
		}
		_, err, fatal := lookup.key(ctx, r.Project)
		if fatal != nil {
			return nil, fatal
		}
		if errors.Is(err, errProjectNotReadable) {
			return fmt.Errorf("rule %q: %w", r.ID, err), nil
		}
	}
	return nil, nil
}

// exportPolicy converts the live policy. A rule whose project is exactly a
// project's ID names it by key instead; every other pattern is kept. So are
// instances that do not exist; the others are named by key.
func exportPolicy(p *client.Policy, projectKeys, instanceKeys map[string]string) *Policy {
	out := &Policy{Groups: p.Groups}
	for _, r := range p.Flow {
		rule := PolicyRule{ID: r.ID, Description: r.Description, Principals: r.Principals, Capabilities: r.Capabilities}
		if k, ok := projectKeys[r.Project]; ok && strings.HasPrefix(r.Project, "prj_") {
			rule.ProjectKey = k
		} else {
			rule.Project = r.Project
		}
		for _, inst := range r.Instances {
			if k, ok := instanceKeys[inst]; ok {
				inst = k
			}
			rule.Instances = append(rule.Instances, inst)
		}
		out.Rules = append(out.Rules, rule)
	}
	return out
}
