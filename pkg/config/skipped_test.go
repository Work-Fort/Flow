// SPDX-License-Identifier: Apache-2.0
package config

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/pkg/client"
)

// brokenFlow is liveFlow plus a template whose gate rejects to another
// template's step, an instance of it, and an instance of a hidden project.
func brokenFlow() *fakeReader {
	f := liveFlow()
	f.templates = append(f.templates, client.Template{
		ID: "tpl_bad", Key: "bad", Name: "Bad",
		Steps: []client.Step{{ID: "stp_gate", Key: "gate", Name: "Gate", Type: "gate",
			Approval: &client.StepApproval{Mode: "any", RequiredApprovers: 1, RejectionStepID: "stp_a"}}},
	})
	f.instances = append(f.instances,
		client.Instance{ID: "ins_bad", Key: "bad-queue", Name: "Bad queue", TemplateID: "tpl_bad", TeamID: "t", Status: "active"},
		client.Instance{ID: "ins_hid", Key: "hidden-queue", Name: "Hidden queue", TemplateID: "tpl_1", TeamID: "t", ProjectID: "prj_hid", Status: "active"})
	f.hidden = map[string]bool{"prj_hid": true}
	return f
}

// fullView is brokenFlow after the template was repaired, for a caller who may
// read every project.
func fullView() *fakeReader {
	f := brokenFlow()
	f.templates[len(f.templates)-1].Steps[0].Approval.RejectionStepID = "stp_gate"
	f.projects = append(f.projects, client.Project{ID: "prj_hid", Key: "hidden", Name: "Hidden", ChannelName: "h", VocabularyID: "voc_hid"})
	f.vocabs = append(f.vocabs, client.Vocabulary{ID: "voc_hid", Key: "hidden-voc", Name: "Hidden"})
	f.hidden = nil
	return f
}

func skippedKeys(c *Config) []string {
	var out []string
	for _, s := range c.Skipped {
		out = append(out, string(s.Kind)+"/"+s.Key)
	}
	return out
}

func unresolvedRefs(c *Config) []string {
	var out []string
	for _, u := range c.Unresolved {
		out = append(out, string(u.Kind)+"/"+u.Key+" "+u.Field+"="+u.ID)
	}
	return out
}

func mustPlan(t *testing.T, desired, live *Config) *PlanResult {
	t.Helper()
	p, err := Plan(desired, live)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestExport_KeepsUnresolvedIDs(t *testing.T) {
	res := mustExport(t, brokenFlow(), ExportOptions{})
	if !res.Incomplete() {
		t.Error("the export is not marked incomplete")
	}
	if len(res.Config.Skipped) != 0 {
		t.Errorf("skipped = %v", res.Config.Skipped)
	}
	if got, want := unresolvedRefs(res.Config), []string{"instance/hidden-queue project=prj_hid", "template/bad steps.gate.approval.rejection_step=stp_a"}; !slices.Equal(got, want) {
		t.Errorf("unresolved = %v, want %v", got, want)
	}
	warnings := strings.Join(res.Warnings, "\n")
	for _, want := range []string{`template "bad"`, "stp_a is not a step", `instance "hidden-queue"`, "project not readable (needs project:read)"} {
		if !strings.Contains(warnings, want) {
			t.Errorf("warnings lack %q:\n%s", want, warnings)
		}
	}
	if len(res.Config.Templates) != 2 || len(res.Config.Instances) != 4 || len(res.Config.Projects) != 1 || res.Config.Policy == nil {
		t.Errorf("export = %+v", res.Config)
	}

	for _, format := range []Format{FormatYAML, FormatJSON} {
		data, err := Marshal(res.Config, format)
		if err != nil {
			t.Fatal(err)
		}
		desired, err := Parse("flow."+string(format), data)
		if err != nil {
			t.Fatalf("%s: the export does not load: %v", format, err)
		}
		if p := mustPlan(t, desired, res.Config); !p.Empty() || len(p.NotCompared) != 0 {
			t.Errorf("%s: plan of the export = %+v", format, p)
		}
		// Nor does it change or delete anything once everything can be exported.
		full := mustExport(t, fullView(), ExportOptions{})
		if full.Incomplete() {
			t.Fatalf("full export: %v", full.Warnings)
		}
		p := mustPlan(t, desired, full.Config)
		if !p.Empty() {
			t.Errorf("%s: plan against the full configuration = %+v", format, p.Actions)
		}
		want := []ObjectRef{{KindVocabulary, "hidden-voc"}, {KindProject, "hidden"}}
		if !slices.Equal(p.Kept, want) {
			t.Errorf("%s: kept = %v, want %v", format, p.Kept, want)
		}
	}
}

func TestExport_PolicyRuleOfUnreadableProject(t *testing.T) {
	f := liveFlow()
	f.policy.Flow = append(f.policy.Flow, client.PolicyRule{ID: "polr_h", Project: "prj_hid", Principals: []string{"x"}, Capabilities: []string{"instance:read"}})

	f.policy.Flow[1].Instances = append(f.policy.Flow[1].Instances, "ins_gone")
	want := []string{"policy/policy rules.polr_c.instances=ins_gone", "policy/policy rules.polr_h.project=prj_hid"}

	// The rule keeps the ID, whether the project is gone or not readable.
	for _, hidden := range []bool{false, true} {
		f.hidden = map[string]bool{"prj_hid": hidden}
		res := mustExport(t, f, ExportOptions{Policy: PolicyInclude})
		if got := unresolvedRefs(res.Config); !slices.Equal(got, want) || res.Config.Policy == nil || len(res.Config.Policy.Rules) != 4 {
			t.Errorf("hidden=%v: unresolved = %v, policy = %+v", hidden, got, res.Config.Policy)
		}
	}
	res := mustExport(t, f, ExportOptions{Policy: PolicyInclude})

	reader := *f
	reader.hidden = nil
	reader.projects = append(slices.Clone(f.projects), client.Project{ID: "prj_hid", Key: "hidden", Name: "Hidden", ChannelName: "h"})
	reader.instances = append(slices.Clone(f.instances), client.Instance{ID: "ins_gone", Key: "back", Name: "Back", TemplateID: "tpl_1", TeamID: "t"})
	full := mustExport(t, &reader, ExportOptions{Policy: PolicyInclude}).Config
	if len(full.Unresolved) != 0 {
		t.Fatalf("unresolved = %v", full.Unresolved)
	}
	p := mustPlan(t, res.Config, full)
	if kept := []ObjectRef{{KindProject, "hidden"}, {KindInstance, "back"}}; !p.Empty() || !slices.Equal(p.Kept, kept) {
		t.Errorf("actions = %+v, kept = %v", p.Actions, p.Kept)
	}
	full.Projects, full.Instances = res.Config.Projects, res.Config.Instances
	// Files that declare the policy can't be compared by this caller.
	if p := mustPlan(t, full, res.Config); !p.Empty() || len(p.NotCompared) != 1 {
		t.Errorf("plan = %+v", p)
	}
}

// An object that can't be read is left out, and kept by a plan of the export.
func TestExport_SkipsWhatCannotBeRead(t *testing.T) {
	res := mustExport(t, unreadableTemplate{liveFlow()}, ExportOptions{})
	if got := skippedKeys(res.Config); !res.Incomplete() || !slices.Equal(got, []string{"template/feature"}) {
		t.Errorf("skipped = %v", got)
	}
	p := mustPlan(t, res.Config, mustExport(t, liveFlow(), ExportOptions{}).Config)
	if !p.Empty() || !slices.Equal(p.Kept, []ObjectRef{{KindTemplate, "feature"}}) {
		t.Errorf("actions = %+v, kept = %v", p.Actions, p.Kept)
	}
}

type unreadableTemplate struct{ *fakeReader }

func (unreadableTemplate) GetTemplate(context.Context, string) (*client.Template, error) {
	return nil, &client.APIError{StatusCode: http.StatusForbidden}
}

// Every kind of reference is exported as its ID, loads only while it is listed
// as unresolved, and is not written back by apply.
func TestExport_EveryUnresolvedReference(t *testing.T) {
	broken := liveFlow()
	broken.projects[0].TemplateID, broken.projects[0].VocabularyID = "tpl_x", "voc_x"
	broken.instances[1].TemplateID, broken.instances[1].ProjectID = "tpl_x", "prj_x"
	tpl := &broken.templates[2]
	tpl.Transitions[0].FromStepID, tpl.Transitions[1].ToStepID = "stp_x", "stp_y"
	tpl.IntegrationHooks[0].TransitionID = "trn_x"
	res := mustExport(t, broken, ExportOptions{})
	want := []string{
		"instance/features project=prj_x", "instance/features template=tpl_x",
		"project/flow template=tpl_x", "project/flow vocabulary=voc_x",
		"template/feature integration_hooks.on_transition/sharkfin/post.transition=trn_x",
		"template/feature transitions.approve.from=stp_x", "template/feature transitions.submit.to=stp_y",
	}
	if got := unresolvedRefs(res.Config); !slices.Equal(got, want) {
		t.Fatalf("unresolved = %q, want %q", got, want)
	}

	data, err := Marshal(res.Config, FormatYAML)
	if err != nil {
		t.Fatal(err)
	}
	desired, err := Parse("flow.yaml", data)
	if err != nil {
		t.Fatal(err)
	}
	for name, live := range map[string]*fakeReader{"broken": broken, "repaired": liveFlow()} {
		if name == "repaired" { // the project of the instance is set, too
			live.instances[1].ProjectID = "prj_1"
		}
		if p := mustPlan(t, desired, mustExport(t, live, ExportOptions{}).Config); !p.Empty() {
			t.Errorf("%s: actions = %+v", name, p.Actions)
		}
	}

	unlisted := desired.Clone()
	unlisted.Unresolved = nil
	if data, err = Marshal(unlisted, FormatYAML); err != nil {
		t.Fatal(err)
	}
	var loadErr *LoadError
	if _, err := Parse("flow.yaml", data); !errors.As(err, &loadErr) || len(loadErr.Errors) != len(want) {
		t.Errorf("without the unresolved list: %v", err)
	}

	// Another edit of the objects: only the instance's does not write the IDs.
	desired.Projects[0].Name, desired.Templates[0].Name, desired.Instances[0].Name = "a", "b", "c"
	f := newFakeFlow()
	var refused *RefusedError
	_, err = Apply(context.Background(), f, mustPlan(t, desired, res.Config), ApplyOptions{})
	if !errors.As(err, &refused) || len(refused.Reasons) != 5 || strings.Contains(err.Error(), "features") || len(f.calls) != 0 {
		t.Errorf("err = %v, calls = %v", err, f.calls)
	}
	// Nothing can be created with them.
	if _, err = Apply(context.Background(), f, mustPlan(t, desired, &Config{}), ApplyOptions{}); !errors.As(err, &refused) || len(refused.Reasons) != 7 {
		t.Errorf("create: err = %v", err)
	}
}

func TestExport_OtherErrorsStopIt(t *testing.T) {
	down := errors.New("connection refused")
	if _, err := Export(context.Background(), failingProjects{brokenFlow(), down}, ExportOptions{}); !errors.Is(err, down) {
		t.Errorf("err = %v", err)
	}
	refused := &client.APIError{StatusCode: http.StatusBadGateway}
	if _, err := Export(context.Background(), failingProjects{brokenFlow(), refused}, ExportOptions{}); !errors.Is(err, refused) {
		t.Errorf("err = %v", err)
	}
}

type failingProjects struct {
	*fakeReader
	err error
}

func (f failingProjects) GetProject(context.Context, string) (*client.Project, error) {
	return nil, f.err
}

// Declared objects whose live state is not known in full are neither created
// nor updated, and apply refuses the plan before it writes anything. A reference
// that is known to be wrong can be corrected.
func TestPlan_DeclaredButNotExportable(t *testing.T) {
	desired := mustExport(t, fullView(), ExportOptions{Policy: PolicySkip}).Config
	live := mustExport(t, brokenFlow(), ExportOptions{Policy: PolicySkip}).Config
	desired.Vocabularies = slices.DeleteFunc(desired.Vocabularies, func(v Vocabulary) bool { return v.Key == "hidden-voc" })
	for i := range desired.Projects {
		desired.Projects[i].Vocabulary = "sdlc"
	}
	live.Projects[0].Vocabulary = "sdlc"
	p := mustPlan(t, desired, live)
	if len(p.Actions) != 1 || p.Actions[0].Key != "bad" || len(p.Actions[0].Changes) != 1 || len(p.Actions[0].Unresolved) != 0 {
		t.Errorf("actions = %+v, want the correction of the template", p.Actions)
	}
	var got []string
	for _, s := range p.NotCompared {
		got = append(got, string(s.Kind)+"/"+s.Key)
	}
	if want := []string{"project/hidden", "instance/hidden-queue"}; !slices.Equal(got, want) {
		t.Errorf("not compared = %v, want %v", got, want)
	}
	var out bytes.Buffer
	if err := p.WriteText(&out, TextOptions{}); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); strings.Contains(s, "No changes") || !strings.Contains(s, `! not compared: instance "hidden-queue"`) || !strings.Contains(s, "2 not compared") {
		t.Errorf("text:\n%s", s)
	}
	f := newFakeFlow()
	if _, err := Apply(context.Background(), f, p, ApplyOptions{AllowDestructive: true}); !errors.Is(err, ErrRefused) {
		t.Errorf("apply = %v", err)
	}
	if len(f.calls) != 0 {
		t.Errorf("apply wrote %v", f.calls)
	}
}

// Declaring an instance of an unreadable project in a readable one leaves only
// the instance out of the comparison, not the readable project.
func TestPlan_UnreadableProjectDeclaredAsReadable(t *testing.T) {
	live := mustExport(t, brokenFlow(), ExportOptions{Policy: PolicySkip}).Config
	desired := live.Clone()
	for i := range desired.Instances {
		if desired.Instances[i].Key == "hidden-queue" {
			desired.Instances[i].Project = "flow"
		}
	}
	desired.Projects[0].Name = "Renamed"
	p := mustPlan(t, desired, live)
	if len(p.NotCompared) != 1 || p.NotCompared[0].Key != "hidden-queue" || len(p.Actions) != 1 || p.Actions[0].Kind != KindProject {
		t.Errorf("not compared = %v, actions = %+v", p.NotCompared, p.Actions)
	}
}

func TestLoad_SkippedAndUnresolvedEntriesAreChecked(t *testing.T) {
	_, err := Parse("x.yaml", []byte("skipped:\n  - {kind: widget, key: a}\n  - {kind: template}\n"+
		"unresolved:\n  - {kind: gadget, key: a, field: b, id: c}\n  - {kind: instance, key: a}\n"))
	for _, want := range []string{`unknown kind "widget"`, "key is required", `unknown kind "gadget"`, "key, field and id are required"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want %q", err, want)
		}
	}
}
