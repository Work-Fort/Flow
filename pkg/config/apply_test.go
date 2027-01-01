// SPDX-License-Identifier: Apache-2.0
package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/pkg/client"
)

// fakeFlow is an in-memory Flow that also takes writes, with the server's
// rules that matter to Apply: keys and IDs both name objects, steps keep
// their IDs, and steps holding work items or instances with items can't go.
type fakeFlow struct {
	*fakeReader
	items    []client.WorkItemRef
	calls    []string
	marked   map[string]bool
	failOn   string // a call ("update template feature") that fails
	notApply []string
	seq      int
}

func newFakeFlow() *fakeFlow {
	return &fakeFlow{fakeReader: liveFlow(), marked: map[string]bool{}}
}

func (f *fakeFlow) record(ctx context.Context, call string) error {
	f.calls = append(f.calls, call)
	if !client.IsConfigApply(ctx) {
		f.notApply = append(f.notApply, call)
	}
	if call == f.failOn {
		return &client.APIError{StatusCode: http.StatusInternalServerError, Message: "boom"}
	}
	return nil
}

func (f *fakeFlow) id(prefix string) string {
	f.seq++
	return fmt.Sprintf("%s_new%d", prefix, f.seq)
}

func notFound() error { return &client.APIError{StatusCode: http.StatusNotFound} }

func (f *fakeFlow) vocabIdx(ref string) int {
	for i, v := range f.vocabs {
		if v.ID == ref || v.Key == ref {
			return i
		}
	}
	return -1
}

func (f *fakeFlow) tplIdx(ref string) int {
	for i, t := range f.templates {
		if t.ID == ref || t.Key == ref {
			return i
		}
	}
	return -1
}

func (f *fakeFlow) prjIdx(ref string) int {
	for i, p := range f.projects {
		if p.ID == ref || p.Key == ref {
			return i
		}
	}
	return -1
}

func (f *fakeFlow) insIdx(ref string) int {
	for i, in := range f.instances {
		if in.ID == ref || in.Key == ref {
			return i
		}
	}
	return -1
}

func (f *fakeFlow) GetInstance(_ context.Context, ref string) (*client.Instance, error) {
	if i := f.insIdx(ref); i >= 0 {
		return &f.instances[i], nil
	}
	return nil, notFound()
}

func vocabFrom(id string, in client.VocabularyInput) client.Vocabulary {
	v := client.Vocabulary{ID: id, Key: in.Key, Name: in.Name, Description: in.Description, ReleaseEvent: in.ReleaseEvent}
	for _, e := range in.Events {
		v.Events = append(v.Events, client.VocabularyEvent{EventType: e.EventType, MessageTemplate: e.MessageTemplate, MetadataKeys: e.MetadataKeys})
	}
	return v
}

func (f *fakeFlow) CreateVocabulary(ctx context.Context, in client.VocabularyInput) (*client.Vocabulary, error) {
	if err := f.record(ctx, "create vocabulary "+in.Key); err != nil {
		return nil, err
	}
	f.vocabs = append(f.vocabs, vocabFrom(f.id("voc"), in))
	return &f.vocabs[len(f.vocabs)-1], nil
}

func (f *fakeFlow) UpdateVocabulary(ctx context.Context, ref string, in client.VocabularyInput) (*client.Vocabulary, error) {
	if err := f.record(ctx, "update vocabulary "+ref); err != nil {
		return nil, err
	}
	i := f.vocabIdx(ref)
	if i < 0 {
		return nil, notFound()
	}
	in.Key = f.vocabs[i].Key
	f.vocabs[i] = vocabFrom(f.vocabs[i].ID, in)
	return &f.vocabs[i], nil
}

func (f *fakeFlow) DeleteVocabulary(ctx context.Context, ref string) error {
	if err := f.record(ctx, "delete vocabulary "+ref); err != nil {
		return err
	}
	i := f.vocabIdx(ref)
	if i < 0 {
		return notFound()
	}
	f.vocabs = append(f.vocabs[:i], f.vocabs[i+1:]...)
	return nil
}

func (f *fakeFlow) CreateTemplate(ctx context.Context, in client.TemplateCreate) (*client.Template, error) {
	if err := f.record(ctx, "create template "+in.Key); err != nil {
		return nil, err
	}
	f.templates = append(f.templates, client.Template{ID: f.id("tpl"), Key: in.Key, Name: in.Name, Description: in.Description, UIConfig: in.UIConfig, Protected: in.Protected})
	return &f.templates[len(f.templates)-1], nil
}

func (f *fakeFlow) UpdateTemplate(ctx context.Context, ref string, in client.TemplatePatch) (*client.Template, error) {
	i := f.tplIdx(ref)
	if i < 0 {
		return nil, notFound()
	}
	t := &f.templates[i]
	if err := f.record(ctx, "update template "+t.Key); err != nil {
		return nil, err
	}
	if in.Name != "" {
		t.Name = in.Name
	}
	if in.Description != "" {
		t.Description = in.Description
	}
	if in.ClearDescription {
		t.Description = ""
	}
	if in.UIConfig != nil {
		t.UIConfig = in.UIConfig
	}
	if in.Protected != nil {
		t.Protected = *in.Protected
	}
	if in.Steps != nil {
		keep := map[string]bool{}
		for _, s := range *in.Steps {
			keep[s.ID] = true
		}
		for _, s := range t.Steps {
			if keep[s.ID] {
				continue
			}
			for _, it := range f.items {
				if it.CurrentStepID == s.ID {
					return nil, &client.APIError{StatusCode: http.StatusConflict, Message: "step holds work items"}
				}
			}
		}
		t.Steps = nil
		for _, s := range *in.Steps {
			st := client.Step{ID: s.ID, TemplateID: t.ID, Key: s.Key, Name: s.Name, Type: s.Type, Position: s.Position}
			if a := s.Approval; a != nil {
				st.Approval = &client.StepApproval{Mode: a.Mode, RequiredApprovers: a.RequiredApprovers,
					ApproverRoleID: a.ApproverRoleID, RejectionStepID: a.RejectionStepID, NoSelfApproval: a.NoSelfApproval,
					RequireSignature: a.RequireSignature, AllowNonApproverClose: a.AllowNonApproverClose,
					HumanOnly: a.HumanOnly, AllowedApprovers: a.AllowedApprovers}
			}
			st.TimedWake = s.TimedWake
			t.Steps = append(t.Steps, st)
		}
	}
	if in.Transitions != nil {
		t.Transitions = nil
		for _, tr := range *in.Transitions {
			t.Transitions = append(t.Transitions, client.Transition{ID: tr.ID, TemplateID: t.ID, Key: tr.Key, Name: tr.Name,
				FromStepID: tr.FromStepID, ToStepID: tr.ToStepID, Guard: tr.Guard, RequiredRoleID: tr.RequiredRoleID})
		}
	}
	if in.IntegrationHooks != nil {
		t.IntegrationHooks = nil
		for _, h := range *in.IntegrationHooks {
			ev := h.Event
			if ev == "" {
				ev = "on_transition"
			}
			t.IntegrationHooks = append(t.IntegrationHooks, client.IntegrationHook{ID: f.id("ih"), TransitionID: h.TransitionID,
				Event: ev, AdapterType: h.AdapterType, Action: h.Action, Config: h.Config})
		}
	}
	return t, nil
}

func (f *fakeFlow) DeleteTemplate(ctx context.Context, ref string) error {
	if err := f.record(ctx, "delete template "+ref); err != nil {
		return err
	}
	i := f.tplIdx(ref)
	if i < 0 {
		return notFound()
	}
	f.templates = append(f.templates[:i], f.templates[i+1:]...)
	return nil
}

func (f *fakeFlow) GetProject(_ context.Context, ref string) (*client.Project, error) {
	if i := f.prjIdx(ref); i >= 0 {
		return &f.projects[i], nil
	}
	return nil, notFound()
}

func (f *fakeFlow) tplID(ref string) string {
	if i := f.tplIdx(ref); i >= 0 {
		return f.templates[i].ID
	}
	return ""
}

func (f *fakeFlow) vocabID(ref string) string {
	if ref == "" {
		ref = "sdlc"
	}
	if i := f.vocabIdx(ref); i >= 0 {
		return f.vocabs[i].ID
	}
	return ""
}

func (f *fakeFlow) CreateProject(ctx context.Context, in client.ProjectCreate) (*client.Project, error) {
	if err := f.record(ctx, "create project "+in.Key); err != nil {
		return nil, err
	}
	f.projects = append(f.projects, client.Project{ID: f.id("prj"), Key: in.Key, Name: in.Name, Description: in.Description,
		TemplateID: f.tplID(in.TemplateID), ChannelName: in.ChannelName, VocabularyID: f.vocabID(in.VocabularyID), RetentionDays: in.RetentionDays})
	return &f.projects[len(f.projects)-1], nil
}

func (f *fakeFlow) UpdateProject(ctx context.Context, ref string, in client.ProjectPatch) (*client.Project, error) {
	if err := f.record(ctx, "update project "+ref); err != nil {
		return nil, err
	}
	i := f.prjIdx(ref)
	if i < 0 {
		return nil, notFound()
	}
	p := &f.projects[i]
	if in.Name != "" {
		p.Name = in.Name
	}
	if in.Description != "" {
		p.Description = in.Description
	}
	if in.ClearDescription {
		p.Description = ""
	}
	if in.TemplateID != "" {
		p.TemplateID = f.tplID(in.TemplateID)
	}
	if in.ClearTemplateID {
		p.TemplateID = ""
	}
	if in.ChannelName != "" {
		p.ChannelName = in.ChannelName
	}
	if in.VocabularyID != "" {
		p.VocabularyID = f.vocabID(in.VocabularyID)
	}
	if in.RetentionDays != nil {
		p.RetentionDays = in.RetentionDays
	}
	if in.ClearRetentionDays {
		p.RetentionDays = nil
	}
	return p, nil
}

func (f *fakeFlow) DeleteProject(ctx context.Context, ref string) error {
	if err := f.record(ctx, "delete project "+ref); err != nil {
		return err
	}
	i := f.prjIdx(ref)
	if i < 0 {
		return notFound()
	}
	f.projects = append(f.projects[:i], f.projects[i+1:]...)
	return nil
}

func configsFrom(in []client.IntegrationConfigInput) []client.IntegrationConfig {
	var out []client.IntegrationConfig
	for _, c := range in {
		out = append(out, client.IntegrationConfig{AdapterType: c.AdapterType, Config: c.Config})
	}
	return out
}

func (f *fakeFlow) CreateInstance(ctx context.Context, in client.InstanceCreate) (*client.Instance, error) {
	if err := f.record(ctx, "create instance "+in.Key); err != nil {
		return nil, err
	}
	prj := ""
	if i := f.prjIdx(in.ProjectID); i >= 0 {
		prj = f.projects[i].ID
	}
	if err := f.checkRuleTargets(in.Key, in.Rules); err != nil {
		return nil, err
	}
	f.instances = append(f.instances, client.Instance{ID: f.id("ins"), Key: in.Key, Name: in.Name, TemplateID: f.tplID(in.TemplateID),
		TeamID: in.TeamID, Lead: in.Lead, ProjectID: prj, Status: "active", IntegrationConfigs: configsFrom(in.IntegrationConfigs), UIConfig: in.UIConfig,
		Rules: in.Rules, AcceptsItemsFrom: in.AcceptsItemsFrom, MaxWIP: in.MaxWIP, Protected: in.Protected})
	return &f.instances[len(f.instances)-1], nil
}

// checkRuleTargets refuses rules that create items in an instance that
// doesn't exist or doesn't accept items from key, as Flow does.
func (f *fakeFlow) checkRuleTargets(key string, rules []client.Rule) error {
	for _, r := range rules {
		for _, a := range r.Do {
			if a.CreateItem == nil || a.CreateItem.Instance == "" || a.CreateItem.Instance == key {
				continue
			}
			i := f.insIdx(a.CreateItem.Instance)
			if i < 0 || !slices.Contains(f.instances[i].AcceptsItemsFrom, key) {
				return &client.APIError{StatusCode: http.StatusBadRequest, Message: "target does not accept items from " + key}
			}
		}
	}
	return nil
}

func (f *fakeFlow) UpdateInstance(ctx context.Context, ref string, in client.InstancePatch) (*client.Instance, error) {
	i := f.insIdx(ref)
	if i < 0 {
		return nil, notFound()
	}
	x := &f.instances[i]
	if err := f.record(ctx, "update instance "+x.Key); err != nil {
		return nil, err
	}
	if in.Name != "" {
		x.Name = in.Name
	}
	if in.Status != "" {
		x.Status = in.Status
	}
	if in.IntegrationConfigs != nil {
		x.IntegrationConfigs = configsFrom(*in.IntegrationConfigs)
	}
	if in.UIConfig != nil {
		x.UIConfig = in.UIConfig
	}
	if in.Rules != nil {
		if err := f.checkRuleTargets(x.Key, *in.Rules); err != nil {
			return nil, err
		}
		x.Rules = *in.Rules
	}
	if in.Lead != nil {
		x.Lead = *in.Lead
	}
	if in.MaxWIP != nil {
		x.MaxWIP = *in.MaxWIP
	}
	if in.Protected != nil {
		x.Protected = *in.Protected
	}
	if in.AcceptsItemsFrom != nil {
		x.AcceptsItemsFrom = *in.AcceptsItemsFrom
	}
	return x, nil
}

func (f *fakeFlow) DeleteInstance(ctx context.Context, ref string) error {
	if err := f.record(ctx, "delete instance "+ref); err != nil {
		return err
	}
	i := f.insIdx(ref)
	if i < 0 {
		return notFound()
	}
	f.instances = append(f.instances[:i], f.instances[i+1:]...)
	return nil
}

func (f *fakeFlow) ListWorkItemRefs(_ context.Context, ref, stepID string) ([]client.WorkItemRef, error) {
	i := f.insIdx(ref)
	if i < 0 {
		return nil, notFound()
	}
	var out []client.WorkItemRef
	for _, it := range f.items {
		if it.InstanceID == f.instances[i].ID && (stepID == "" || it.CurrentStepID == stepID) {
			out = append(out, it)
		}
	}
	return out, nil
}

func (f *fakeFlow) ReplacePolicy(ctx context.Context, in client.PolicyReplace) (*client.PolicyRevision, error) {
	if err := f.record(ctx, "replace policy"); err != nil {
		return nil, err
	}
	if in.ExpectedRevision != f.policy.Revision {
		return nil, &client.APIError{StatusCode: http.StatusConflict}
	}
	rules := make([]client.PolicyRule, len(in.Flow))
	for i, r := range in.Flow {
		if r.ID == "" {
			r.ID = f.id("polr")
		}
		rules[i] = r
	}
	f.policy = &client.Policy{Revision: f.policy.Revision + 1, Groups: in.Groups, Flow: rules}
	return &client.PolicyRevision{Revision: f.policy.Revision}, nil
}

func (f *fakeFlow) MarkConfigDeployed(ctx context.Context, kind, ref string) error {
	if err := f.record(ctx, "mark "+kind+" "+ref); err != nil {
		return err
	}
	f.marked[kind+"/"+ref] = true
	return nil
}

var _ Writer = (*fakeFlow)(nil)

func planAgainst(t *testing.T, f *fakeFlow, desired *Config) *PlanResult {
	t.Helper()
	live := mustExport(t, f, ExportOptions{Policy: PolicyInclude})
	if desired.Policy == nil {
		live.Config.Policy = nil
	}
	p, err := Plan(desired, live.Config)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	return p
}

// desiredFrom is the live config of a fresh fake Flow, changed by edit.
func desiredFrom(t *testing.T, edit func(c *Config)) *Config {
	t.Helper()
	c := mustExport(t, liveFlow(), ExportOptions{Policy: PolicyInclude}).Config
	edit(c)
	return c
}

func findTemplate(c *Config, key string) *Template {
	for i := range c.Templates {
		if c.Templates[i].Key == key {
			return &c.Templates[i]
		}
	}
	return nil
}

func TestApply_FromScratchThenNoChanges(t *testing.T) {
	desired := desiredFrom(t, func(c *Config) {
		c.Vocabularies = append(c.Vocabularies, Vocabulary{Key: "ops", Name: "Ops", Events: []VocabularyEvent{{EventType: "paged", MessageTemplate: "paged {{.Who}}"}}})
		c.Templates = append(c.Templates, Template{
			Key: "infra", Name: "Infra", Description: "Infra requests", UIConfig: map[string]any{"board": true},
			Steps: []Step{
				{Key: "queued", Name: "Queued", Type: "task", Position: 0},
				{Key: "check", Name: "Check", Type: "gate", Position: 1, Approval: &Approval{Mode: "any", RequiredApprovers: 1, ApproverRoleID: "r", RejectionStep: "queued"}},
				{Key: "done", Name: "Done", Type: "task", Position: 2, TimedWake: &TimedWake{AtField: "publish_at", DefaultTimeUTC: "14:00", OnlyInStep: new(bool)}},
			},
			Transitions: []Transition{
				{Key: "start", Name: "Start", From: "queued", To: "check"},
				{Key: "finish", Name: "Finish", From: "check", To: "done", Guard: "true"},
			},
			IntegrationHooks: []IntegrationHook{{Transition: "finish", AdapterType: "sharkfin", Action: "post", Config: map[string]any{"channel": "infra"}}},
		})
		c.Projects = append(c.Projects, Project{Key: "infra", Name: "Infra", ChannelName: "infra", Template: "infra", Vocabulary: "ops"})
		c.Instances = append(c.Instances, Instance{Key: "infra-queue", Name: "Infra Queue", Template: "infra", Project: "infra", TeamID: "team-2",
			Status: "paused", IntegrationConfigs: []IntegrationConfig{{AdapterType: "combine", Config: map[string]any{"repo": "infra"}}}})
		c.Policy.Groups["ops"] = []string{"bob"}
		c.Policy.Rules = append(c.Policy.Rules, PolicyRule{ProjectKey: "infra", Instances: []string{"infra-queue"}, Principals: []string{"group:ops"}, Capabilities: []string{"instance:read"}})
	})
	f := newFakeFlow()
	plan := planAgainst(t, f, desired)
	res, err := Apply(context.Background(), f, plan, ApplyOptions{})
	if err != nil {
		t.Fatalf("Apply: %v (calls %v)", err, f.calls)
	}
	want := []string{
		"create vocabulary ops", "create template infra", "update template infra", "create project infra",
		"create instance infra-queue", "update instance infra-queue", "replace policy",
	}
	if got := strings.Join(f.calls[:len(want)], "|"); got != strings.Join(want, "|") {
		t.Errorf("calls:\n got %v\nwant %v", f.calls, want)
	}
	if len(f.notApply) > 0 {
		t.Errorf("writes without the config-apply marker: %v", f.notApply)
	}
	if len(res.Applied) != 5 || res.Failed != nil {
		t.Errorf("result = %+v", res)
	}
	if !f.marked["template/feature"] || !f.marked["project/flow"] || f.marked["template/infra"] {
		t.Errorf("unchanged objects should be marked (written ones are marked by Flow): %v", f.marked)
	}
	// The policy rule names the new project and instance by ID.
	var found bool
	for _, r := range f.policy.Flow {
		found = found || (strings.HasPrefix(r.Project, "prj_new") && r.Capabilities[0] == "instance:read" &&
			len(r.Instances) == 1 && strings.HasPrefix(r.Instances[0], "ins_"))
	}
	if !found {
		t.Errorf("policy rules = %+v", f.policy.Flow)
	}

	// Idempotent: plan again shows nothing, and a second apply writes nothing.
	again := planAgainst(t, f, desired)
	if !again.Empty() {
		var b strings.Builder
		_ = again.WriteText(&b, TextOptions{})
		t.Fatalf("plan after apply is not empty:\n%s", b.String())
	}
	f.calls = nil
	if _, err := Apply(context.Background(), f, again, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.calls {
		if !strings.HasPrefix(c, "mark ") {
			t.Errorf("second apply wrote %q", c)
		}
	}
}

func TestApply_UpdateKeepsStepIDs(t *testing.T) {
	desired := desiredFrom(t, func(c *Config) {
		tpl := findTemplate(c, "feature")
		tpl.Steps[0].Name = "Backlog"
		tpl.Description = ""
		tpl.Steps = append(tpl.Steps, Step{Key: "qa", Name: "QA", Type: "task", Position: 3})
		tpl.Transitions = append(tpl.Transitions, Transition{Key: "ship", Name: "Ship", From: "done", To: "qa"})
	})
	f := newFakeFlow()
	f.items = []client.WorkItemRef{{ID: "wi_1", InstanceID: "ins_2", CurrentStepID: "stp_a"}}
	if _, err := Apply(context.Background(), f, planAgainst(t, f, desired), ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	tpl := f.templates[f.tplIdx("feature")]
	ids := map[string]string{}
	for _, s := range tpl.Steps {
		ids[s.Key] = s.ID
	}
	if ids["todo"] != "stp_a" || ids["review"] != "stp_b" || ids["done"] != "stp_c" || !strings.HasPrefix(ids["qa"], "stp_") {
		t.Errorf("step IDs = %v", ids)
	}
	if tpl.Description != "" {
		t.Errorf("description not cleared: %q", tpl.Description)
	}
	if p := planAgainst(t, f, desired); !p.Empty() {
		t.Errorf("not converged: %+v", p.Actions)
	}
}

// The protected mark is planned, applied and exported like any other field.
func TestApply_Protected(t *testing.T) {
	f := newFakeFlow()
	for _, on := range []bool{true, false} {
		desired := desiredFrom(t, func(c *Config) {
			findTemplate(c, "feature").Protected = on
			c.Instances[0].Protected = on
			c.Instances = append(c.Instances, Instance{Key: "extra", Name: "Extra", Template: "feature", TeamID: "t", Protected: on})
		})
		plan := planAgainst(t, f, desired)
		if len(plan.Actions) != 3 {
			t.Fatalf("protected = %v: plan = %+v", on, plan.Actions)
		}
		if _, err := Apply(context.Background(), f, plan, ApplyOptions{}); err != nil {
			t.Fatal(err)
		}
		if f.templates[f.tplIdx("feature")].Protected != on || f.instances[f.insIdx("extra")].Protected != on {
			t.Errorf("protected = %v was not applied", on)
		}
		if p := planAgainst(t, f, desired); !p.Empty() {
			t.Errorf("not converged: %+v", p.Actions)
		}
	}
}

func TestApply_RefusesDeletesAndDestructiveUnlessAllowed(t *testing.T) {
	desired := desiredFrom(t, func(c *Config) {
		c.Instances = c.Instances[1:] // drops "features" (instances are sorted by key)
		tpl := findTemplate(c, "feature")
		tpl.IntegrationHooks = nil
	})
	f := newFakeFlow()
	plan := planAgainst(t, f, desired)
	_, err := Apply(context.Background(), f, plan, ApplyOptions{})
	var refused *RefusedError
	if !errors.As(err, &refused) || !errors.Is(err, ErrRefused) {
		t.Fatalf("err = %v, want RefusedError", err)
	}
	if msg := err.Error(); !strings.Contains(msg, `delete instance "features"`) || !strings.Contains(msg, `update template "feature" removes integration_hooks`) {
		t.Errorf("refusal: %s", msg)
	}
	if len(f.calls) != 0 {
		t.Errorf("refused apply wrote: %v", f.calls)
	}

	// Deletes alone are not enough for the destructive update.
	if _, err := Apply(context.Background(), f, plan, ApplyOptions{AllowDeletes: true}); !errors.Is(err, ErrRefused) || strings.Contains(err.Error(), "delete instance") {
		t.Fatalf("AllowDeletes: err = %v", err)
	}
	if _, err := Apply(context.Background(), f, plan, ApplyOptions{AllowDestructive: true}); err != nil {
		t.Fatalf("AllowDestructive: %v", err)
	}
	if f.insIdx("features") >= 0 {
		t.Error("instance not deleted")
	}
	if p := planAgainst(t, f, desired); !p.Empty() {
		t.Errorf("not converged: %+v", p.Actions)
	}
}

func TestApply_NeverDropsStepHoldingItems(t *testing.T) {
	desired := desiredFrom(t, func(c *Config) {
		tpl := findTemplate(c, "feature")
		tpl.Steps = tpl.Steps[1:] // drops "todo" (position 0)
		tpl.Transitions = []Transition{{Key: "approve", Name: "Approve", From: "review", To: "done"}}
		tpl.Steps[0].Approval.RejectionStep = ""
	})
	f := newFakeFlow()
	f.items = []client.WorkItemRef{{ID: "wi_1", InstanceID: "ins_2", CurrentStepID: "stp_a"}}
	_, err := Apply(context.Background(), f, planAgainst(t, f, desired), ApplyOptions{AllowDestructive: true})
	if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), `step "todo" holds 1 work item(s) in instance "features"`) {
		t.Fatalf("err = %v", err)
	}
	if len(f.calls) != 0 {
		t.Errorf("wrote: %v", f.calls)
	}
	// Without items the step goes.
	f.items = nil
	if _, err := Apply(context.Background(), f, planAgainst(t, f, desired), ApplyOptions{AllowDestructive: true}); err != nil {
		t.Fatal(err)
	}
}

func TestApply_RefusesInstanceDeleteWithItemsAndImmutableChanges(t *testing.T) {
	desired := desiredFrom(t, func(c *Config) {
		c.Instances = c.Instances[:1] // drops "flow-sdlc"
		c.Instances[0].TeamID = "team-9"
	})
	f := newFakeFlow()
	f.items = []client.WorkItemRef{{ID: "wi_1", InstanceID: "ins_1", CurrentStepID: "x"}}
	_, err := Apply(context.Background(), f, planAgainst(t, f, desired), ApplyOptions{AllowDestructive: true})
	if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), `update instance "features": team_id can't be changed in place`) {
		t.Fatalf("err = %v", err)
	}
	desired.Instances[0].TeamID = "team-1"
	_, err = Apply(context.Background(), f, planAgainst(t, f, desired), ApplyOptions{AllowDestructive: true})
	if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), `delete instance "flow-sdlc": it has 1 work item(s)`) {
		t.Fatalf("err = %v", err)
	}
	if len(f.calls) != 0 {
		t.Errorf("wrote: %v", f.calls)
	}
}

func TestApply_StopsAtFirstError(t *testing.T) {
	desired := desiredFrom(t, func(c *Config) {
		c.Vocabularies = append(c.Vocabularies, Vocabulary{Key: "ops", Name: "Ops"})
		findTemplate(c, "feature").Name = "Features"
		c.Projects[0].Name = "Flow!"
	})
	f := newFakeFlow()
	f.failOn = "update template feature"
	res, err := Apply(context.Background(), f, planAgainst(t, f, desired), ApplyOptions{})
	var ae *ActionError
	if !errors.As(err, &ae) || ae.Kind != KindTemplate || ae.Key != "feature" {
		t.Fatalf("err = %v", err)
	}
	if len(res.Applied) != 1 || res.Applied[0].Key != "ops" || res.Failed == nil || res.Failed.Key != "feature" {
		t.Errorf("result = %+v", res)
	}
	for _, c := range f.calls {
		if strings.Contains(c, "project") || strings.HasPrefix(c, "mark") {
			t.Errorf("apply went on after the failure: %v", f.calls)
		}
	}
	data, _ := json.Marshal(res)
	if !strings.Contains(string(data), `"failed":{"kind":"template","key":"feature","op":"update","error":"API 500: boom"}`) {
		t.Errorf("result JSON = %s", data)
	}
}

func TestApply_RefusesBuiltinTemplates(t *testing.T) {
	plan := &PlanResult{Actions: []Action{{Kind: KindTemplate, Key: "dual-forge-sdlc", Op: OpDelete, Destructive: true}}}
	f := newFakeFlow()
	if _, err := Apply(context.Background(), f, plan, ApplyOptions{AllowDestructive: true}); !errors.Is(err, ErrRefused) ||
		!strings.Contains(err.Error(), "built-in templates are read-only") {
		t.Fatalf("err = %v", err)
	}
}
