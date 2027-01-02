// SPDX-License-Identifier: Apache-2.0
package bundle_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/workflow/bundle"
)

type exportVectors struct {
	MaxExcerpt int `json:"max_excerpt_characters"`
	Requests   []struct {
		ID     string
		Body   json.RawMessage
		Status int
		Code   string
	}
	Responses []struct {
		ID   string
		Body json.RawMessage
	}
}

func (v exportVectors) response(t *testing.T, id string) *flowv1.ExportTemplateResponse {
	t.Helper()
	for _, r := range v.Responses {
		if r.ID == id {
			var out flowv1.ExportTemplateResponse
			if err := protojson.Unmarshal(r.Body, &out); err != nil {
				t.Fatal(err)
			}
			return &out
		}
	}
	t.Fatalf("no response %s", id)
	return nil
}

// contractShare is the template and instance of the contract's fort.
func contractShare(t *testing.T, v exportVectors) bundle.Share {
	t.Helper()
	b := v.response(t, "with-rules").Bundle
	here := map[string]string{"news": "#releases-internal", "reviewer": "release-bot"}
	inst := &domain.WorkflowInstance{
		ID: "ins_releases", TeamID: "team_ops", AcceptsItemsFrom: []string{"other"},
		IntegrationConfigs: []domain.IntegrationConfig{{AdapterType: "github", Config: json.RawMessage(`{"repo":"acme/storefront","channel":"#releases-internal"}`)}},
	}
	for _, r := range b.StarterRules {
		rule, err := bundle.Rule(r, func(slot string) string { return here[slot] })
		if err != nil {
			t.Fatal(err)
		}
		inst.Rules = append(inst.Rules, rule)
	}
	tmpl := bundle.Template(b, func(prefix string) string { return prefix + "_" })
	// Their IDs are only different in a real store.
	return bundle.Share{
		Template: tmpl, Instance: inst, IncludeRules: true,
		Principals: []domain.Principal{{Kind: "user", Principal: "sub-1", Username: "mira", DisplayName: "Mira Holt"}, {Kind: "agent", Principal: "agt_77", Username: "release-bot"}},
	}
}

func TestContractExport(t *testing.T) {
	var v exportVectors
	contract(t, "flow_template_export_v1.json", &v)
	share := contractShare(t, v)
	got, err := checker().Share(share)
	if err != nil {
		t.Fatal(err)
	}
	type finding struct {
		location, text string
		kind           flowv1.ExportTextFindingKind
		excerpt        string
	}
	flat := func(list []*flowv1.ExportTextFinding) (out []finding) {
		for _, f := range list {
			if utf8.RuneCountInString(f.Excerpt) > v.MaxExcerpt {
				t.Errorf("excerpt of %d characters", utf8.RuneCountInString(f.Excerpt))
			}
			out = append(out, finding{f.Location, f.MatchedText, f.Kind, f.Excerpt})
		}
		return out
	}
	if got, want := flat(got.Findings), flat(v.response(t, "with-rules").Findings); !slices.Equal(got, want) {
		t.Errorf("findings\n%v\nwant\n%v", got, want)
	}
	for _, l := range v.response(t, "with-instance").LeftOut {
		if strings.HasPrefix(l.Part, "steps") { // a template made from a bundle has no role yet
			continue
		}
		s := share
		s.IncludeRules = false
		got, err := checker().Share(s)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(got.LeftOut, func(g *flowv1.ExportLeftOut) bool { return proto.Equal(g, l) }) {
			t.Errorf("%v isn't in %v", l, got.LeftOut)
		}
	}
	for _, r := range v.Requests {
		var req flowv1.ExportTemplateRequest
		if protojson.Unmarshal(r.Body, &req) != nil || len(req.Replacements) == 0 {
			continue
		}
		s := share
		s.Replacements, s.IncludeRules = req.Replacements, req.GetIncludeStarterRules()
		got, err := checker().Share(s)
		var misfits *bundle.Misfits
		if r.Status != 200 {
			if !errors.As(err, &misfits) || len(misfits.Problems) == 0 {
				t.Errorf("%s: %v, want it refused", r.ID, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", r.ID, err)
			continue
		}
		if r.ID == "replaced" && len(got.Findings) != 0 {
			t.Errorf("%s: findings %v", r.ID, got.Findings)
		}
	}
}

func TestShareExamplesAndCanonicalForm(t *testing.T) {
	var v exportVectors
	contract(t, "flow_template_export_v1.json", &v)
	share := contractShare(t, v)
	// An option that names someone also changes in the examples.
	share.Replacements = []*flowv1.ExportTextReplacement{
		{Location: "ui_config.field_hints[0].options[0]", MatchedText: "low", Replacement: "small"},
		{Location: "preview_screens[1].items[0].title", MatchedText: "Example item 1", Replacement: "New chairs"},
	}
	got, err := checker().Share(share)
	if err != nil {
		t.Fatal(err)
	}
	b, err := bundle.Decode([]byte(got.CanonicalBundle))
	if err != nil || !proto.Equal(b, got.Bundle) {
		t.Errorf("the text isn't the bundle: %v", err)
	}
	var kinds []string
	for _, s := range b.PreviewScreens {
		kinds = append(kinds, s.Kind)
	}
	if strings.Join(kinds, " ") != "board item form" || len(b.PreviewScreens[0].Items) != len(b.Steps) {
		t.Errorf("screens %v", b.PreviewScreens)
	}
	item := b.PreviewScreens[1].Items[0]
	if item.Title != "New chairs" || item.Fields[0].GetText() != "small" || len(item.Fields) != 5 {
		t.Errorf("item %v", item)
	}
	if again, err := checker().Share(share); err != nil || again.CanonicalBundle != got.CanonicalBundle {
		t.Errorf("another answer for the same request: %v", err)
	}
}

func TestShareFindsNames(t *testing.T) {
	tmpl := &domain.WorkflowTemplate{
		ID: "tpl", Key: "purchases", Name: "Purchases", Version: 1,
		Steps: []domain.Step{
			{ID: "s1", Key: "request", Name: "Request", Type: domain.StepTypeTask, TimedWake: &domain.StepTimedWake{AtField: "due_on", DefaultTimeUTC: "08:00", AgentID: "agt_1"}},
			{ID: "s2", Key: "manager", Name: "Manager", Position: 1, Type: domain.StepTypeGate, Approval: &domain.ApprovalConfig{Mode: domain.ApprovalModeAny, RequiredApprovers: 1, AllowedApprovers: []string{"maya"}}},
		},
		Transitions: []domain.Transition{{ID: "t1", Key: "ask", Name: "Ask", FromStepID: "s1", ToStepID: "s2"}},
		IntegrationHooks: []domain.IntegrationHook{
			{ID: "h1", TransitionID: "t1", AdapterType: "chat", Action: "post_message", Config: json.RawMessage(`{"channel":"purchases","template":"x"}`)},
			{ID: "h2", TransitionID: "t1", AdapterType: "combine", Action: "publish_branch", Config: json.RawMessage(`{"repo":"acme/studio-receipts"}`)},
		},
	}
	people := []domain.Principal{
		{Kind: "user", Principal: "sub-1", Username: "maya", DisplayName: "Maya Chen"},
		{Kind: "user", Principal: "sub-2", Username: "al", DisplayName: "Al"},
		{Kind: "agent", Principal: "agt_1", Username: "buyer-bot", DisplayName: "Buyer"},
	}
	for text, want := range map[string]string{
		"Ask Maya if the price went up by more than 5%.":              "Maya/PERSON/role_1",
		"Ask Maya Chen, then MAYA.":                                   "Maya Chen/PERSON/role_1 MAYA/PERSON/role_1",
		"Write it in #purchases.":                                     "#purchases/CHANNEL/channel_1",
		"List all purchases. Mayan art, also an alarm.":               "",
		"Put it into studio-receipts.":                                "studio-receipts/REPOSITORY/",
		"Ping @buyer-bot and @someone, or Al":                         "@buyer-bot/AGENT/agent_1 @someone/PERSON/ Al/PERSON/",
		"Mail a.b@corp.example or see https://corp.example/maya?x=1.": "a.b@corp.example/EMAIL/ https://corp.example/maya?x=1/URL/",
		"{{item.title}} and item #12":                                 "",
		"Ask Zoë, İpek or Maya":                                       "Maya/PERSON/role_1",
	} {
		tmpl.Steps[0].TimedWake.Prompt = text
		got, err := checker().Share(bundle.Share{Template: tmpl, Principals: people})
		if err != nil {
			t.Errorf("%q: %v", text, err)
			continue
		}
		var found []string
		for _, f := range got.Findings {
			if f.Location == "steps[0].timed_wake.prompt" {
				found = append(found, f.MatchedText+"/"+strings.TrimPrefix(f.Kind.String(), "EXPORT_TEXT_FINDING_KIND_")+"/"+f.SuggestedSlotKey)
			}
		}
		if s := strings.Join(found, " "); s != want {
			t.Errorf("%q: %q, want %q", text, s, want)
		}
	}
	long := strings.Repeat("é", 500) + " Maya " + strings.Repeat("ü", 500)
	tmpl.Steps[0].TimedWake.Prompt = long
	got, err := checker().Share(bundle.Share{Template: tmpl, Principals: people})
	if err != nil || len(got.Findings) != 1 {
		t.Fatalf("%v, %v", got, err)
	}
	if e := got.Findings[0].Excerpt; utf8.RuneCountInString(e) != 240 || !strings.Contains(e, " Maya ") || !utf8.ValidString(e) {
		t.Errorf("excerpt %q", e)
	}
}
