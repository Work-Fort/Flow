// SPDX-License-Identifier: Apache-2.0
package config

import (
	"context"
	"errors"
	"fmt"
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

// Export reads the live configuration of the Flow behind r: every project,
// vocabulary, template (except built-ins) and instance, and the policy. IDs
// are resolved to keys and server-assigned IDs and timestamps are dropped;
// the result is normalized (see [Normalize]), so exporting the same state
// twice gives the same output. Export only reads.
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
		if err != nil {
			return nil, fmt.Errorf("config: get template %s: %w", sum.Key, err)
		}
		out, err := exportTemplate(t)
		if err != nil {
			return nil, err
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
			if out.Template, err = lookupKey(tmplKeys, p.TemplateID, "project", p.Key, "template"); err != nil {
				return nil, err
			}
		}
		if p.VocabularyID != "" {
			if out.Vocabulary, err = lookupKey(vocabKeys, p.VocabularyID, "project", p.Key, "vocabulary"); err != nil {
				return nil, err
			}
		}
		c.Projects = append(c.Projects, out)
	}

	instances, err := r.ListInstances(ctx)
	if err != nil {
		return nil, fmt.Errorf("config: list instances: %w", err)
	}
	instanceKeys := map[string]string{}
	for _, sum := range instances {
		instanceKeys[sum.ID] = sum.Key
		if sum.Key == "" {
			return nil, fmt.Errorf("config: instance %s has no key", sum.ID)
		}
		in, err := r.GetInstance(ctx, sum.ID)
		if err != nil {
			return nil, fmt.Errorf("config: get instance %s: %w", sum.Key, err)
		}
		out := Instance{Key: in.Key, Name: in.Name, TeamID: in.TeamID, Lead: in.Lead, Status: in.Status, UIConfig: in.UIConfig}
		if out.Template, err = lookupKey(tmplKeys, in.TemplateID, "instance", in.Key, "template"); err != nil {
			return nil, err
		}
		if in.ProjectID != "" {
			if out.Project, err = lookupKey(projectKeys, in.ProjectID, "instance", in.Key, "project"); err != nil {
				return nil, err
			}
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
			c.Policy = exportPolicy(pol, projectKeys, instanceKeys)
		}
	}

	if err := Normalize(c); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	return res, nil
}

func lookupKey(keys map[string]string, id, kind, key, field string) (string, error) {
	if k, ok := keys[id]; ok {
		return k, nil
	}
	return "", fmt.Errorf("config: %s %q: %s %s not found", kind, key, field, id)
}

func exportTemplate(t *client.Template) (Template, error) {
	out := Template{Key: t.Key, Name: t.Name, Description: t.Description, UIConfig: t.UIConfig}
	fail := func(format string, args ...any) (Template, error) {
		return Template{}, fmt.Errorf("config: template %q: %s", t.Key, fmt.Sprintf(format, args...))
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
					return fail("step %q: rejection step %s not found", s.Key, a.RejectionStepID)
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
			return fail("transition %q: step %s or %s not found", tr.Key, tr.FromStepID, tr.ToStepID)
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
				return fail("integration hook %s: transition %s not found", h.ID, h.TransitionID)
			}
			hook.Transition = k
		}
		out.IntegrationHooks = append(out.IntegrationHooks, hook)
	}
	return out, nil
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
