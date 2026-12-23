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

func mustPlan(t *testing.T, desired, live *Config) *PlanResult {
	t.Helper()
	p, err := Plan(desired, live)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestExport_SkipsWhatCannotBeExported(t *testing.T) {
	res := mustExport(t, brokenFlow(), ExportOptions{})
	if !res.Incomplete() {
		t.Error("the export is not marked incomplete")
	}
	if got, want := skippedKeys(res.Config), []string{"instance/hidden-queue", "template/bad"}; !slices.Equal(got, want) {
		t.Errorf("skipped = %v, want %v", got, want)
	}
	warnings := strings.Join(res.Warnings, "\n")
	for _, want := range []string{`template "bad"`, "rejection step stp_a is not a step", `instance "hidden-queue"`, "project not readable (needs project:read)"} {
		if !strings.Contains(warnings, want) {
			t.Errorf("warnings lack %q:\n%s", want, warnings)
		}
	}
	// The rest is there, also the instance of the skipped template.
	if len(res.Config.Templates) != 1 || len(res.Config.Instances) != 3 || len(res.Config.Projects) != 1 || res.Config.Policy == nil {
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
		// Nor does it delete anything once everything can be exported.
		full := mustExport(t, fullView(), ExportOptions{})
		if full.Incomplete() {
			t.Fatalf("full export: %v", full.Warnings)
		}
		p := mustPlan(t, desired, full.Config)
		if !p.Empty() {
			t.Errorf("%s: plan against the full configuration = %+v", format, p.Actions)
		}
		want := []ObjectRef{{KindVocabulary, "hidden-voc"}, {KindTemplate, "bad"}, {KindProject, "hidden"}, {KindInstance, "hidden-queue"}}
		if !slices.Equal(p.Kept, want) {
			t.Errorf("%s: kept = %v, want %v", format, p.Kept, want)
		}
	}
}

func TestExport_PolicyRuleOfUnreadableProject(t *testing.T) {
	f := liveFlow()
	f.policy.Flow = append(f.policy.Flow, client.PolicyRule{ID: "polr_h", Project: "prj_hid", Principals: []string{"x"}, Capabilities: []string{"instance:read"}})

	// A rule for a project that does not exist is kept as it is.
	res := mustExport(t, f, ExportOptions{Policy: PolicyInclude})
	if res.Incomplete() || res.Config.Policy == nil {
		t.Fatalf("dangling rule: %v", res.Warnings)
	}
	full := res.Config

	f.hidden = map[string]bool{"prj_hid": true}
	res = mustExport(t, f, ExportOptions{Policy: PolicyInclude})
	if res.Config.Policy != nil || !slices.Equal(skippedKeys(res.Config), []string{"policy/policy"}) {
		t.Errorf("policy = %+v, skipped = %v", res.Config.Policy, res.Config.Skipped)
	}
	if p := mustPlan(t, res.Config, full); !p.Empty() {
		t.Errorf("plan = %+v", p.Actions)
	}
	// Files that declare the policy can't be compared by this caller.
	if p := mustPlan(t, full, res.Config); !p.Empty() || len(p.NotCompared) != 1 {
		t.Errorf("plan = %+v", p)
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

// Declared objects whose live state is unknown are neither created nor
// updated, and apply refuses the plan before it writes anything.
func TestPlan_DeclaredButNotExportable(t *testing.T) {
	desired := mustExport(t, fullView(), ExportOptions{Policy: PolicySkip}).Config
	live := mustExport(t, brokenFlow(), ExportOptions{Policy: PolicySkip}).Config
	desired.Vocabularies = slices.DeleteFunc(desired.Vocabularies, func(v Vocabulary) bool { return v.Key == "hidden-voc" })
	for i := range desired.Projects {
		desired.Projects[i].Vocabulary = "sdlc"
	}
	live.Projects[0].Vocabulary = "sdlc"
	p := mustPlan(t, desired, live)
	if !p.Empty() {
		t.Errorf("actions = %+v", p.Actions)
	}
	var got []string
	for _, s := range p.NotCompared {
		got = append(got, string(s.Kind)+"/"+s.Key)
	}
	if want := []string{"template/bad", "project/hidden", "instance/hidden-queue"}; !slices.Equal(got, want) {
		t.Errorf("not compared = %v, want %v", got, want)
	}
	var out bytes.Buffer
	if err := p.WriteText(&out, TextOptions{}); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); strings.Contains(s, "No changes") || !strings.Contains(s, `! not compared: template "bad"`) || !strings.Contains(s, "3 not compared") {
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

func TestLoad_SkippedEntriesAreChecked(t *testing.T) {
	_, err := Parse("x.yaml", []byte("skipped:\n  - {kind: widget, key: a}\n  - {kind: template}\n"))
	if err == nil || !strings.Contains(err.Error(), `unknown kind "widget"`) || !strings.Contains(err.Error(), "key is required") {
		t.Errorf("err = %v", err)
	}
}
