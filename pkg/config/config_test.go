// SPDX-License-Identifier: Apache-2.0
package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/pkg/client"
)

// fakeReader is an in-memory live Flow.
type fakeReader struct {
	projects  []client.Project
	vocabs    []client.Vocabulary
	templates []client.Template
	instances []client.Instance
	policy    *client.Policy
	policyErr error
	// hidden projects exist but the caller may not read them.
	hidden map[string]bool
	gets   []string
}

func (f *fakeReader) ListProjects(context.Context) ([]client.Project, error) { return f.projects, nil }
func (f *fakeReader) ListVocabularies(context.Context) ([]client.Vocabulary, error) {
	return f.vocabs, nil
}
func (f *fakeReader) ListTemplates(context.Context) ([]client.TemplateSummary, error) {
	var out []client.TemplateSummary
	for _, t := range f.templates {
		out = append(out, client.TemplateSummary{ID: t.ID, Key: t.Key, Name: t.Name})
	}
	return out, nil
}
func (f *fakeReader) GetTemplate(_ context.Context, id string) (*client.Template, error) {
	f.gets = append(f.gets, id)
	for i := range f.templates {
		if f.templates[i].ID == id || f.templates[i].Key == id {
			return &f.templates[i], nil
		}
	}
	return nil, &client.APIError{StatusCode: http.StatusNotFound}
}

func (f *fakeReader) GetProject(_ context.Context, id string) (*client.Project, error) {
	if f.hidden[id] {
		return nil, &client.APIError{StatusCode: http.StatusForbidden}
	}
	for i := range f.projects {
		if f.projects[i].ID == id || f.projects[i].Key == id {
			return &f.projects[i], nil
		}
	}
	return nil, &client.APIError{StatusCode: http.StatusNotFound}
}

func (f *fakeReader) GetInstance(_ context.Context, id string) (*client.Instance, error) {
	for i := range f.instances {
		if f.instances[i].ID == id {
			return &f.instances[i], nil
		}
	}
	return nil, &client.APIError{StatusCode: http.StatusNotFound}
}

func (f *fakeReader) ListInstances(context.Context) ([]client.Instance, error) {
	// Like the API, the list leaves out integration configs.
	out := make([]client.Instance, len(f.instances))
	for i, in := range f.instances {
		in.IntegrationConfigs = nil
		out[i] = in
	}
	return out, nil
}

func (f *fakeReader) GetPolicy(context.Context) (*client.Policy, error) {
	if f.policyErr != nil {
		return nil, f.policyErr
	}
	return f.policy, nil
}

func liveFlow() *fakeReader {
	days := 30
	return &fakeReader{
		vocabs: []client.Vocabulary{
			{ID: "voc_sdlc", Key: "sdlc", Name: "SDLC", ReleaseEvent: "released", Events: []client.VocabularyEvent{
				{ID: "ve_2", EventType: "task_assigned", MessageTemplate: "{{.AgentName}} took it", MetadataKeys: []string{"b", "a"}},
				{ID: "ve_1", EventType: "released", MessageTemplate: "shipped"},
			}},
		},
		templates: []client.Template{
			{ID: "tpl_builtin_dual_forge_sdlc", Key: "dual-forge-sdlc", Name: "Dual Forge SDLC"},
			{ID: "tpl_builtin_access_request", Key: "access-request", Name: "Access Request"},
			{
				ID: "tpl_1", Key: "feature", Name: "Feature", Description: "Feature work",
				UIConfig: json.RawMessage(`{"board":{"columns":3}}`),
				Steps: []client.Step{
					{ID: "stp_b", Key: "review", Name: "Review", Type: "gate", Position: 1, Approval: &client.StepApproval{
						Mode: "any", RequiredApprovers: 1, ApproverRoleID: "role-reviewer", RejectionStepID: "stp_a",
						RequireSignature: true, AllowNonApproverClose: true, HumanOnly: true, AllowedApprovers: []string{"kaz"},
					}},
					{ID: "stp_a", Key: "todo", Name: "To Do", Type: "task", Position: 0, TimedWake: &client.StepTimedWake{
						AtField: "due_at", DefaultTimeUTC: "09:00", AgentID: "agent-x", Prompt: "Due: {{item.title}}",
					}},
					{ID: "stp_c", Key: "done", Name: "Done", Type: "task", Position: 2},
				},
				Transitions: []client.Transition{
					{ID: "trn_2", Key: "approve", Name: "Approve", FromStepID: "stp_b", ToStepID: "stp_c"},
					{ID: "trn_1", Key: "submit", Name: "Submit", FromStepID: "stp_a", ToStepID: "stp_b", Guard: "item.title != ''"},
				},
				IntegrationHooks: []client.IntegrationHook{
					{ID: "ih_1", TransitionID: "trn_2", Event: "on_transition", AdapterType: "sharkfin", Action: "post", Config: json.RawMessage(`{"channel":"flow"}`)},
				},
			},
		},
		projects: []client.Project{
			{ID: "prj_1", Key: "flow", Name: "Flow", TemplateID: "tpl_1", ChannelName: "flow", VocabularyID: "voc_sdlc", RetentionDays: &days},
		},
		instances: []client.Instance{
			{ID: "ins_1", Key: "flow-sdlc", Name: "Flow SDLC", TemplateID: "tpl_builtin_dual_forge_sdlc", TeamID: "team-1",
				ProjectID: "prj_1", Status: "active", TemplateVersion: 4,
				IntegrationConfigs: []client.IntegrationConfig{{ID: "ic_1", AdapterType: "combine", Config: json.RawMessage(`{"repo":"flow","n":5}`)}},
				UIConfig:           json.RawMessage(`null`)},
			{ID: "ins_2", Key: "features", Name: "Features", TemplateID: "tpl_1", TeamID: "team-1", Status: "paused"},
		},
		policy: &client.Policy{
			Revision: 7,
			Groups:   map[string][]string{"admins": {"kaz", "alice"}},
			Flow: []client.PolicyRule{
				{ID: "polr_b", Project: "prj_1", Principals: []string{"group:admins"}, Capabilities: []string{"template:read", "instance:read"}},
				{ID: "polr_c", Project: "prj_1", Instances: []string{"ins_1", "features"}, Principals: []string{"tess"}, Capabilities: []string{"work_item:read"}},
				{ID: "polr_a", Project: "*", Principals: []string{"kaz"}, Capabilities: []string{"*"}},
			},
		},
	}
}

func mustExport(t *testing.T, r Reader, opts ExportOptions) *ExportResult {
	t.Helper()
	res, err := Export(context.Background(), r, opts)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	return res
}

func TestExport_ResolvesKeysAndExcludesBuiltins(t *testing.T) {
	r := liveFlow()
	res := mustExport(t, r, ExportOptions{})
	c := res.Config

	if len(c.Templates) != 1 || c.Templates[0].Key != "feature" {
		t.Fatalf("templates = %+v, want only feature", c.Templates)
	}
	for _, id := range r.gets {
		if strings.HasPrefix(id, "tpl_builtin_") {
			t.Errorf("Export fetched built-in template %s", id)
		}
	}
	tmpl := c.Templates[0]
	if got := []string{tmpl.Steps[0].Key, tmpl.Steps[1].Key, tmpl.Steps[2].Key}; strings.Join(got, ",") != "todo,review,done" {
		t.Errorf("steps not ordered by position: %v", got)
	}
	if tmpl.Steps[1].Approval.RejectionStep != "todo" {
		t.Errorf("rejection step = %q, want todo", tmpl.Steps[1].Approval.RejectionStep)
	}
	if a := tmpl.Steps[1].Approval; !a.RequireSignature || !a.AllowNonApproverClose || !a.HumanOnly || len(a.AllowedApprovers) != 1 || a.AllowedApprovers[0] != "kaz" {
		t.Errorf("approval = %+v, want all settings", a)
	}
	if tmpl.Transitions[0].Key != "approve" || tmpl.Transitions[0].From != "review" || tmpl.Transitions[0].To != "done" {
		t.Errorf("transition = %+v", tmpl.Transitions[0])
	}
	if tmpl.IntegrationHooks[0].Transition != "approve" {
		t.Errorf("hook transition = %q", tmpl.IntegrationHooks[0].Transition)
	}
	p := c.Projects[0]
	if p.Template != "feature" || p.Vocabulary != "sdlc" {
		t.Errorf("project refs = %+v", p)
	}
	in := c.Instances[1]
	if in.Key != "flow-sdlc" || in.Template != "dual-forge-sdlc" || in.Project != "flow" || in.Status != "" {
		t.Errorf("instance = %+v", in)
	}
	if c.Instances[0].Status != "paused" {
		t.Errorf("paused status lost: %+v", c.Instances[0])
	}
	if c.Policy == nil || len(c.Policy.Rules) != 3 {
		t.Fatalf("policy = %+v", c.Policy)
	}
	if got := c.Policy.Rules[2].Instances; !slices.Equal(got, []string{"features", "flow-sdlc"}) {
		t.Errorf("instances of a rule = %q", got)
	}
	if c.Policy.Rules[1].ProjectKey != "flow" || c.Policy.Rules[1].Project != "" {
		t.Errorf("rule by project ID not resolved to key: %+v", c.Policy.Rules[1])
	}
	if c.Policy.Rules[0].Project != "*" {
		t.Errorf("wildcard rule = %+v", c.Policy.Rules[0])
	}

	out, err := Marshal(c, FormatYAML)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"tpl_", "stp_", "trn_", "prj_", "voc_", "ins_", "ih_", "ic_", "created_at", "template_version"} {
		if bytes.Contains(out, []byte(leak)) {
			t.Errorf("export contains server-generated %q:\n%s", leak, out)
		}
	}
}

func TestExport_Deterministic(t *testing.T) {
	a, _ := Marshal(mustExport(t, liveFlow(), ExportOptions{}).Config, FormatYAML)
	r := liveFlow()
	// Reverse every list: the output must not depend on API order.
	for i, j := 0, len(r.instances)-1; i < j; i, j = i+1, j-1 {
		r.instances[i], r.instances[j] = r.instances[j], r.instances[i]
	}
	r.policy.Flow[0], r.policy.Flow[1] = r.policy.Flow[1], r.policy.Flow[0]
	r.templates[2].Transitions[0], r.templates[2].Transitions[1] = r.templates[2].Transitions[1], r.templates[2].Transitions[0]
	b, _ := Marshal(mustExport(t, r, ExportOptions{}).Config, FormatYAML)
	if !bytes.Equal(a, b) {
		t.Fatalf("export not deterministic:\n%s\n---\n%s", a, b)
	}
}

func TestExport_PolicyForbidden(t *testing.T) {
	forbidden := &client.APIError{StatusCode: http.StatusForbidden, Message: "forbidden"}

	r := liveFlow()
	r.policyErr = forbidden
	res := mustExport(t, r, ExportOptions{Policy: PolicyAuto})
	if res.Config.Policy != nil || len(res.Warnings) != 1 {
		t.Fatalf("auto: policy=%v warnings=%v", res.Config.Policy, res.Warnings)
	}

	_, err := Export(context.Background(), r, ExportOptions{Policy: PolicyInclude})
	if !errors.Is(err, ErrPolicyForbidden) {
		t.Fatalf("include: err = %v, want ErrPolicyForbidden", err)
	}

	res = mustExport(t, r, ExportOptions{Policy: PolicySkip})
	if res.Config.Policy != nil || len(res.Warnings) != 0 {
		t.Fatalf("skip: policy=%v warnings=%v", res.Config.Policy, res.Warnings)
	}

	r.policyErr = &client.APIError{StatusCode: http.StatusInternalServerError}
	if _, err := Export(context.Background(), r, ExportOptions{}); err == nil {
		t.Fatal("a 500 reading the policy must fail the export")
	}
}

func TestRoundTrip_EmptyPlan(t *testing.T) {
	for _, format := range []Format{FormatYAML, FormatJSON} {
		t.Run(string(format), func(t *testing.T) {
			exported := mustExport(t, liveFlow(), ExportOptions{}).Config
			data, err := Marshal(exported, format)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "flow."+string(format))
			if err := os.WriteFile(path, data, 0o644); err != nil {
				t.Fatal(err)
			}
			loaded, err := Load(path)
			if err != nil {
				t.Fatalf("Load exported config: %v\n%s", err, data)
			}
			plan, err := Plan(loaded, exported)
			if err != nil {
				t.Fatal(err)
			}
			if !plan.Empty() {
				var buf bytes.Buffer
				_ = plan.WriteText(&buf, TextOptions{})
				t.Fatalf("round trip plan not empty:\n%s", buf.String())
			}
			if plan.Summary.Unchanged != 6 { // 1 vocab, 1 template, 1 project, 2 instances, policy
				t.Errorf("unchanged = %d, want 6", plan.Summary.Unchanged)
			}
			again, _ := Marshal(loaded, format)
			if !bytes.Equal(data, again) {
				t.Errorf("re-marshal differs:\n%s\n---\n%s", data, again)
			}
		})
	}
}

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

const baseYAML = `
vocabularies:
  - key: sdlc
    name: SDLC
templates:
  - key: feature
    name: Feature
    steps:
      - {key: todo, name: To Do, type: task, position: 0}
      - {key: done, name: Done, type: task, position: 1}
    transitions:
      - {key: finish, name: Finish, from: todo, to: done}
projects:
  - key: flow
    name: Flow
    channel_name: flow
    vocabulary: sdlc
    template: feature
`

func TestLoad_DirectoriesMultiDocAndJSON(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "10-base.yaml", baseYAML)
	writeFile(t, dir, "sub/20-instances.yml", `
instances:
  - {key: one, name: One, template: feature, project: flow, team_id: t1}
---
instances:
  - {key: two, name: Two, template: dual-forge-sdlc, team_id: t1, ui_config: {a: 1}}
`)
	writeFile(t, dir, "30-policy.json", `{"policy":{"groups":{"admins":["kaz"]},"rules":[{"project_key":"flow","principals":["group:admins"],"capabilities":["*"]}]}}`)
	writeFile(t, dir, "README.md", "ignored")
	writeFile(t, dir, ".hidden/x.yaml", "not: valid: config")

	l, err := LoadWithSources(dir)
	if err != nil {
		t.Fatal(err)
	}
	c := l.Config
	if len(c.Instances) != 2 || c.Instances[0].Key != "one" || c.Instances[1].Key != "two" {
		t.Fatalf("instances = %+v", c.Instances)
	}
	if c.Instances[1].UIConfig.(map[string]any)["a"] != float64(1) {
		t.Errorf("ui_config not normalized: %#v", c.Instances[1].UIConfig)
	}
	if c.Policy == nil || c.Policy.Rules[0].ProjectKey != "flow" {
		t.Fatalf("policy = %+v", c.Policy)
	}
	src := l.Sources["instance/two"]
	if !strings.HasSuffix(src.File, "20-instances.yml") || src.Line != 6 {
		t.Errorf("source of instance two = %v", src)
	}
}

func TestLoad_ValidationErrors(t *testing.T) {
	cases := []struct {
		name, yaml string
		want       []string
	}{
		{"bad key", `projects: [{key: "Bad Key", name: x, channel_name: c}]`, []string{`must be 1-63 lowercase`}},
		{"id-like key", `projects: [{key: prj_x, name: x, channel_name: c}]`, []string{`must not start with "prj_"`}},
		{"missing key", `projects: [{name: x, channel_name: c}]`, []string{"key is required"}},
		{"duplicate", `projects: [{key: a, name: x, channel_name: c}, {key: a, name: y, channel_name: c}]`, []string{`project "a": declared more than once`}},
		{"builtin template", `templates: [{key: dual-forge-sdlc, name: x}]`, []string{"built-in template"}},
		{"unknown field", `projects: [{key: a, name: x, channel_name: c, id: prj_1}]`, []string{"field id not found"}},
		{"dangling refs", `
projects: [{key: a, name: x, channel_name: c, template: nope, vocabulary: none}]
instances: [{key: i, name: i, template: gone, project: missing, team_id: t, status: weird}]
policy: {rules: [{project_key: zz, principals: [p], capabilities: ["*"]}, {principals: [], capabilities: []}]}
`, []string{`template "nope" is not declared`, `vocabulary "none" is not declared`, `template "gone" is not declared`,
			`project "missing" is not declared`, `status "weird"`, `project_key "zz" is not declared`,
			"one of project_key or project is required", "principals must not be empty", "capabilities must not be empty"}},
		{"two runtime configs", `instances: [{key: i, name: i, template: access-request, team_id: t, integration_configs: [{adapter_type: runtime}, {adapter_type: Runtime}]}]`,
			[]string{"only one runtime config is allowed, got 2"}},
		{"template internals", `
templates:
  - key: t
    name: T
    steps:
      - {key: a, name: A, type: task}
      - {key: a, name: A2, type: task}
      - {key: g, name: G, type: bogus, approval: {mode: most, required_approvers: 1, rejection_step: zz}}
      - {key: w, name: W, type: task, timed_wake: {at_field: "", default_time_utc: "9am"}}
    transitions:
      - {key: x, name: X, from: a, to: nowhere}
      - {key: x, name: X2, from: a, to: g}
    integration_hooks:
      - {transition: missing, adapter_type: sharkfin, action: post}
`, []string{`steps: key "a" is declared more than once`, `type "bogus"`, `approval.mode "most"`, `rejection_step "zz"`,
			`to "nowhere" is not a step`, `transitions: key "x" is declared more than once`, `transition "missing" is not a transition`,
			`step "w": timed_wake.at_field is required`, `timed_wake.default_time_utc "9am"`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse("cfg.yaml", []byte(tc.yaml))
			if err == nil {
				t.Fatal("want error")
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error lacks %q:\n%v", w, err)
				}
			}
			if !strings.Contains(err.Error(), "cfg.yaml") {
				t.Errorf("error is not file-scoped: %v", err)
			}
		})
	}
}

func TestLoad_DuplicateAcrossFilesNamesBothSources(t *testing.T) {
	dir := t.TempDir()
	a := writeFile(t, dir, "a.yaml", "projects: [{key: p, name: P, channel_name: c}]\npolicy: {}\n")
	b := writeFile(t, dir, "b.yaml", "\nprojects: [{key: p, name: P, channel_name: c}]\npolicy: {}\n")
	_, err := Load(a, b)
	var le *LoadError
	if !errors.As(err, &le) || len(le.Errors) != 2 {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(le.Errors[0].Error(), "b.yaml:2") || !strings.Contains(le.Errors[0].Error(), "a.yaml:1") {
		t.Errorf("duplicate error = %v", le.Errors[0])
	}
}

func TestLoad_InstancesMayReferenceBuiltinTemplates(t *testing.T) {
	_, err := Parse("x.yaml", []byte(`instances: [{key: i, name: I, template: access-request, team_id: t}]`))
	if err != nil {
		t.Fatal(err)
	}
}

func TestPlan_CreatesUpdatesDeletesInOrder(t *testing.T) {
	live := mustExport(t, liveFlow(), ExportOptions{}).Config
	desired := live.Clone()

	// Create a vocabulary and an instance; update the template (rename a
	// step, drop a transition, add a step); delete a project.
	desired.Vocabularies = append(desired.Vocabularies, Vocabulary{Key: "bugs", Name: "Bugs"})
	desired.Instances = append(desired.Instances, Instance{Key: "zz-new", Name: "New", Template: "feature", TeamID: "t"})
	tmpl := &desired.Templates[0]
	tmpl.Steps[0].Name = "Backlog"
	tmpl.Steps = append(tmpl.Steps, Step{Key: "archived", Name: "Archived", Type: "task", Position: 9})
	tmpl.Transitions = tmpl.Transitions[1:] // drop "approve"
	tmpl.IntegrationHooks = nil
	desired.Projects = nil
	for i := range desired.Instances {
		desired.Instances[i].Project = ""
	}
	desired.Policy.Rules = desired.Policy.Rules[:1]

	plan, err := Plan(desired, live)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, a := range plan.Actions {
		got = append(got, string(a.Op)+" "+string(a.Kind)+"/"+a.Key)
	}
	want := []string{
		"create vocabulary/bugs",
		"update template/feature",
		"update instance/flow-sdlc",
		"create instance/zz-new",
		"update policy/policy",
		"delete project/flow",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("actions:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	upd := plan.Actions[1]
	if !upd.Destructive {
		t.Error("dropping a transition must be destructive")
	}
	paths := map[string]Change{}
	for _, c := range upd.Changes {
		paths[c.Path] = c
	}
	if c := paths["steps.todo.name"]; c.Old != "To Do" || c.New != "Backlog" {
		t.Errorf("step rename change = %+v (changes: %+v)", c, upd.Changes)
	}
	if c, ok := paths["steps.archived"]; !ok || c.Old != nil || c.Destructive {
		t.Errorf("step add change = %+v", c)
	}
	if c := paths["transitions.approve"]; !c.Destructive || c.New != nil {
		t.Errorf("transition removal = %+v", c)
	}
	if c := paths["integration_hooks.approve/on_transition/sharkfin/post"]; !c.Destructive {
		t.Errorf("hook removal = %+v", c)
	}
	if pol := plan.Actions[4]; !pol.Destructive {
		t.Errorf("dropping a policy rule must be destructive: %+v", pol)
	}
	if d := plan.Actions[5]; !d.Destructive || d.Live == nil {
		t.Errorf("delete = %+v", d)
	}
	s := plan.Summary
	if s.Create != 2 || s.Update != 3 || s.Delete != 1 || s.Unchanged != 2 || s.Destructive != 3 {
		t.Errorf("summary = %+v", s)
	}

	var buf bytes.Buffer
	if err := plan.WriteText(&buf, TextOptions{}); err != nil {
		t.Fatal(err)
	}
	text := buf.String()
	for _, w := range []string{`+ create vocabulary "bugs"`, `~ update template "feature" (destructive)`, `~ steps.todo.name: "To Do" -> "Backlog"`,
		`- delete project "flow" (destructive)`, "Plan: 2 to create, 3 to update, 1 to delete, 2 unchanged (3 destructive)."} {
		if !strings.Contains(text, w) {
			t.Errorf("text lacks %q:\n%s", w, text)
		}
	}
	if strings.Contains(text, "\x1b[") {
		t.Error("plain text contains ANSI codes")
	}
	buf.Reset()
	_ = plan.WriteText(&buf, TextOptions{Color: true})
	if !strings.Contains(buf.String(), "\x1b[32m") {
		t.Error("colored text lacks ANSI codes")
	}

	// Deterministic.
	again, _ := Plan(desired, live)
	a1, _ := json.Marshal(plan)
	a2, _ := json.Marshal(again)
	if !bytes.Equal(a1, a2) {
		t.Error("plan is not deterministic")
	}
}

func TestPlan_DeletesInReverseDependencyOrder(t *testing.T) {
	live := mustExport(t, liveFlow(), ExportOptions{}).Config
	plan, err := Plan(&Config{}, live)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, a := range plan.Actions {
		if a.Op != OpDelete {
			t.Fatalf("unexpected %s", a.Op)
		}
		got = append(got, string(a.Kind)+"/"+a.Key)
	}
	// The policy is not declared, so it is left alone.
	want := "instance/features,instance/flow-sdlc,project/flow,template/feature,vocabulary/sdlc"
	if strings.Join(got, ",") != want {
		t.Fatalf("deletes = %v, want %s", got, want)
	}
}

func TestPlan_BuiltinTemplates(t *testing.T) {
	live := &Config{Templates: []Template{{Key: "access-request", Name: "Access Request"}}}
	plan, err := Plan(&Config{}, live)
	if err != nil || !plan.Empty() {
		t.Fatalf("live built-in must be ignored: plan=%+v err=%v", plan, err)
	}
	if _, err := Plan(&Config{Templates: []Template{{Key: "dual-forge-sdlc", Name: "x"}}}, nil); err == nil {
		t.Fatal("declaring a built-in template must fail")
	}
}

func TestPlan_PolicyRulesWithoutIDsMatchByContent(t *testing.T) {
	live := &Config{Policy: &Policy{Rules: []PolicyRule{
		{ID: "polr_1", Project: "*", Principals: []string{"b", "a"}, Capabilities: []string{"*"}},
	}}}
	desired := &Config{Policy: &Policy{Rules: []PolicyRule{
		{Project: "*", Principals: []string{"a", "b"}, Capabilities: []string{"*"}},
	}}}
	plan, err := Plan(desired, live)
	if err != nil || !plan.Empty() {
		t.Fatalf("plan = %+v err = %v", plan, err)
	}
	desired.Policy.Rules = append(desired.Policy.Rules, PolicyRule{Project: "self", Principals: []string{"x"}, Capabilities: []string{"item:read"}})
	plan, _ = Plan(desired, live)
	if len(plan.Actions) != 1 || plan.Actions[0].Destructive || len(plan.Actions[0].Changes) != 1 {
		t.Fatalf("adding a rule: %+v", plan.Actions)
	}
	// Undeclared live policy is left alone; declared policy with no live
	// one is a create.
	plan, _ = Plan(&Config{}, live)
	if !plan.Empty() {
		t.Fatalf("undeclared policy planned: %+v", plan.Actions)
	}
	plan, _ = Plan(desired, &Config{})
	if len(plan.Actions) != 1 || plan.Actions[0].Op != OpCreate {
		t.Fatalf("policy create: %+v", plan.Actions)
	}
}

func TestPlan_DefaultsAreNotDrift(t *testing.T) {
	live := &Config{
		Templates: []Template{{Key: "t", Name: "T", Steps: []Step{{Key: "a", Name: "A", Type: "task"}},
			Transitions:      []Transition{{Key: "x", Name: "X", From: "a", To: "a"}},
			IntegrationHooks: []IntegrationHook{{Transition: "x", Event: "on_transition", AdapterType: "s", Action: "p"}}}},
		Instances: []Instance{{Key: "i", Name: "I", Template: "t", TeamID: "tm", Status: "active"}},
	}
	desired := &Config{
		Templates: []Template{{Key: "t", Name: "T", Steps: []Step{{Key: "a", Name: "A", Type: "task"}},
			Transitions:      []Transition{{Key: "x", Name: "X", From: "a", To: "a"}},
			IntegrationHooks: []IntegrationHook{{Transition: "x", AdapterType: "s", Action: "p"}}}},
		Instances: []Instance{{Key: "i", Name: "I", Template: "t", TeamID: "tm"}},
	}
	plan, err := Plan(desired, live)
	if err != nil || !plan.Empty() {
		t.Fatalf("plan = %+v err = %v", plan.Actions, err)
	}
}

func TestPlan_PureDoesNotMutateInputs(t *testing.T) {
	live := mustExport(t, liveFlow(), ExportOptions{}).Config
	before, _ := json.Marshal(live)
	desired := &Config{Policy: &Policy{Rules: []PolicyRule{{Project: "*", Principals: []string{"kaz"}, Capabilities: []string{"*"}}}}}
	dBefore, _ := json.Marshal(desired)
	if _, err := Plan(desired, live); err != nil {
		t.Fatal(err)
	}
	after, _ := json.Marshal(live)
	dAfter, _ := json.Marshal(desired)
	if !bytes.Equal(before, after) || !bytes.Equal(dBefore, dAfter) {
		t.Fatal("Plan mutated its inputs")
	}
}

func TestParseFormat(t *testing.T) {
	for in, want := range map[string]Format{"yaml": FormatYAML, "YML": FormatYAML, "json": FormatJSON} {
		if got, err := ParseFormat(in); err != nil || got != want {
			t.Errorf("ParseFormat(%q) = %q, %v", in, got, err)
		}
	}
	if _, err := ParseFormat("toml"); err == nil {
		t.Error("toml must be rejected")
	}
}
