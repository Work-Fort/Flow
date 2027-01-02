// SPDX-License-Identifier: Apache-2.0
package bundle_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	armoryv1 "github.com/Work-Fort/Proto/gen/go/workfort/armory/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/cel"
	"github.com/Work-Fort/Flow/internal/infra/cron"
	"github.com/Work-Fort/Flow/internal/jcs"
	"github.com/Work-Fort/Flow/internal/workflow/bundle"
)

type vectors struct {
	ReservedFields []string `json:"reserved_fields"`
	Bundles        []struct {
		ID           string
		Canonical    string
		BundleDigest string `json:"bundle_digest"`
	}
	RefusedBytes   []struct{ ID, Why, Bytes string } `json:"refused_bytes"`
	InvalidBundles []struct {
		ID       string
		Path     []any
		Value    any
		Location string
	} `json:"invalid_bundles"`
	Responses []struct {
		ID, Bundle string
		Body       json.RawMessage
	}
}

// contract reads a file of the contract tests of the Proto version that Flow uses.
func contract(t *testing.T, name string, v any) {
	t.Helper()
	dir, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/Work-Fort/Proto").Output()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), "contract-tests", name))
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		t.Fatal(err)
	}
}

func checker() bundle.Checker {
	return bundle.Checker{Evaluators: domain.Evaluators{Expressions: cel.Engine{}, Cron: cron.Parser{}}}
}

func decode(t *testing.T, raw string) *flowv1.WorkflowBundle {
	t.Helper()
	b, err := bundle.Decode([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestContractBundles(t *testing.T) {
	var v vectors
	contract(t, "flow_template_import_v1.json", &v)
	for _, x := range v.Bundles {
		t.Run(x.ID, func(t *testing.T) {
			b := decode(t, x.Canonical)
			if got := bundle.Digest([]byte(x.Canonical)); got != x.BundleDigest {
				t.Errorf("digest %s, want %s", got, x.BundleDigest)
			}
			if p := checker().Check(b); len(p) > 0 {
				t.Errorf("problems: %v", p)
			}
		})
	}
	for _, x := range v.RefusedBytes {
		t.Run(x.ID, func(t *testing.T) {
			if _, err := bundle.Decode([]byte(x.Bytes)); err == nil {
				t.Errorf("accepted: %s", x.Why)
			}
		})
	}
	for _, name := range v.ReservedFields {
		if !bundle.ReservedField(name) {
			t.Errorf("%s is not reserved", name)
		}
	}
}

// setPath sets the value at path in doc, or removes it if the value is nil.
func setPath(doc any, path []any, value any) any {
	if len(path) == 0 {
		return value
	}
	switch k := path[0].(type) {
	case string:
		m := doc.(map[string]any)
		if x := setPath(m[k], path[1:], value); x == nil {
			delete(m, k)
		} else {
			m[k] = x
		}
	case json.Number:
		i, _ := k.Int64()
		l := doc.([]any)
		l[i] = setPath(l[i], path[1:], value)
	case int:
		l := doc.([]any)
		l[k] = setPath(l[k], path[1:], value)
	}
	return doc
}

// change returns the bundle raw with another value at path.
func change(t *testing.T, raw string, path []any, value any) *flowv1.WorkflowBundle {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		t.Fatal(err)
	}
	out, err := jcs.Marshal(setPath(doc, path, value))
	if err != nil {
		t.Fatal(err)
	}
	return decode(t, string(out))
}

func locations(problems []bundle.Problem) []string {
	var out []string
	for _, p := range problems {
		out = append(out, p.Location)
	}
	return out
}

func TestContractInvalidBundles(t *testing.T) {
	var v vectors
	contract(t, "flow_template_import_v1.json", &v)
	for _, x := range v.InvalidBundles {
		t.Run(x.ID, func(t *testing.T) {
			p := checker().Check(change(t, v.Bundles[1].Canonical, x.Path, x.Value))
			if !slices.Contains(locations(p), x.Location) {
				t.Errorf("problems %v, want one at %s", p, x.Location)
			}
		})
	}
}

// What the contract's vectors don't cover.
func TestCheckRefuses(t *testing.T) {
	var v vectors
	contract(t, "flow_template_import_v1.json", &v)
	full := v.Bundles[1].Canonical
	deep := strings.Repeat("(", 90) + "true" + strings.Repeat(" && true)", 90)
	card := []any{"ui_config", "content_blocks", 1, "text"}
	for _, x := range []struct {
		name     string
		path     []any
		value    any
		location string
	}{
		{"guard is no condition", []any{"transitions", 1, "guard"}, `"yes"`, "transitions[1].guard"},
		{"guard doesn't compile", []any{"transitions", 1, "guard"}, `item.(`, "transitions[1].guard"},
		{"guard reads the caller by index", []any{"transitions", 1, "guard"}, `actor["agent_id"] == "a"`, "transitions[1].guard"},
		{"guard reads a milestone by index", []any{"transitions", 1, "guard"}, `item["milestone_key"] == "a"`, "transitions[1].guard"},
		{"guard computes a name", []any{"transitions", 1, "guard"}, `item["mile" + "stone_id"] == "a"`, "transitions[1].guard"},
		{"guard takes the whole item", []any{"transitions", 1, "guard"}, `[item].exists(i, i.title == "a")`, "transitions[1].guard"},
		{"guard nests too deep", []any{"transitions", 1, "guard"}, deep, "transitions[1].guard"},
		{"filter reads the instance", []any{"starter_rules", 1, "when"}, `instance.key == "a"`, "starter_rules[1].when"},
		{"filter reads who did it", []any{"starter_rules", 1, "when"}, `event.actor == "a"`, "starter_rules[1].when"},
		{"filter reads who did it by name", []any{"starter_rules", 1, "when"}, `actor == "a"`, "starter_rules[1].when"},
		{"hook text about something else", []any{"hooks", 3, "text"}, "{{instance.id}}", "hooks[3].text"},
		{"hook text about the whole item", []any{"hooks", 3, "text"}, "{{item}}", "hooks[3].text"},
		{"wake prompt with a field", []any{"steps", 0, "timed_wake", "prompt"}, "{{item.fields.notes}}", "steps[0].timed_wake.prompt"},
		{"wake at no time", []any{"steps", 0, "timed_wake", "default_time_utc"}, "25:00", "steps[0].timed_wake.default_time_utc"},
		{"huge number of approvers", []any{"steps", 2, "approval", "required_approvers"}, json.Number("4294967295"), "steps[2].approval.required_approvers"},
		{"card label with a placeholder", []any{"starter_rules", 1, "actions", 0, "gate_card", "options", 0, "label"}, "{{item.title}}", "starter_rules[1].actions[0].gate_card.options[0].label"},
		{"rule sets where to publish", []any{"starter_rules", 1, "actions", 1, "update_fields", "fields"}, map[string]any{"github_pr_number": "1"}, "starter_rules[1].actions[1].update_fields.fields.github_pr_number"},
		{"cooldown is no time", []any{"starter_rules", 0, "cooldown"}, "soon", "starter_rules[0]"},
		{"reserved variable", []any{"starter_rules", 1, "vars"}, map[string]any{"item": "x"}, "starter_rules[1]"},
		{"secret in a prompt", []any{"starter_rules", 0, "actions", 0, "wake", "prompt"}, "Use ghp_" + strings.Repeat("a1B2", 10), "starter_rules[0].actions[0].wake.prompt"},
		{"secret in an example", []any{"preview_screens", 3, "items", 0, "title"}, "ghp_" + strings.Repeat("a1B2", 10), "preview_screens[3].items[0].title"},
		{"long name", []any{"steps", 0, "name"}, strings.Repeat("x", 121), "steps[0].name"},
		{"HTML", card, "a <b>bold</b> word", "ui_config.content_blocks[1].text"},
		{"HTML comment", card, "<!-- x -->", "ui_config.content_blocks[1].text"},
		{"image", card, "![x](https://example.org/x.png)", "ui_config.content_blocks[1].text"},
		{"script link", card, "[x](javascript:alert(1))", "ui_config.content_blocks[1].text"},
		{"script link in pieces", card, "[x]( <java&#115;cript:alert(1)>)", "ui_config.content_blocks[1].text"},
		{"link by reference", card, "[x]\n\n[x]: data:text/html,hi", "ui_config.content_blocks[1].text"},
		{"relative link", card, "[x](/v1/items)", "ui_config.content_blocks[1].text"},
		{"http link", card, "see http://example.org", "ui_config.content_blocks[1].text"},
		{"bare host", card, "see www.example.org", "ui_config.content_blocks[1].text"},
		{"password in a link", card, "[x](https://a:b@example.org)", "ui_config.content_blocks[1].text"},
		{"unsafe link in an example", []any{"preview_screens", 2, "items", 0, "fields", 0, "text"}, "[x](javascript:alert(1))", "preview_screens[2].items[0].fields[0]"},
		{"unsafe link in a title", []any{"preview_screens", 3, "items", 0, "title"}, "javascript:alert(1)", "preview_screens[3].items[0].title"},
	} {
		t.Run(x.name, func(t *testing.T) {
			p := checker().Check(change(t, full, x.path, x.value))
			if !slices.Contains(locations(p), x.location) {
				t.Errorf("problems %v, want one at %s", p, x.location)
			}
		})
	}
	for _, text := range []string{
		"See the [guide](https://example.org/a?b=c), then **submit**.", "The data: a < b, 3 > 2.", "<https://example.org>", "- [ ] one\n- [x] two",
		"Plain https://example.org/releases.", "`item[0]` is first",
	} {
		if p := checker().Check(change(t, full, card, text)); len(p) > 0 {
			t.Errorf("%q: %v", text, p)
		}
	}
}

func TestDecodeRefusesOtherFiles(t *testing.T) {
	for name, raw := range map[string]string{
		"nothing": "", "zip": "PK\x03\x04", "gzip": "\x1f\x8b\x08", "a list": "[]",
		"deep":     `{"a":` + strings.Repeat("[", 100000),
		"large":    `{"name":"` + strings.Repeat("x", bundle.MaxBytes) + `"}`,
		"two":      `{"schema_version":1}{"schema_version":1}`,
		"bad utf8": "{\"name\":\"\xff\"}",
	} {
		if _, err := bundle.Decode([]byte(raw)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestContractSummaryAndTemplate(t *testing.T) {
	var v vectors
	contract(t, "flow_template_import_v1.json", &v)
	for _, x := range v.Responses {
		t.Run(x.ID, func(t *testing.T) {
			var r flowv1.ImportTemplateResponse
			if err := protojson.Unmarshal(x.Body, &r); err != nil {
				t.Fatal(err)
			}
			var b *flowv1.WorkflowBundle
			for _, c := range v.Bundles {
				if c.ID == x.Bundle {
					b = decode(t, c.Canonical)
				}
			}
			if got := bundle.Summary(b); !proto.Equal(got, r.Summary) {
				t.Errorf("summary:\n got %v\nwant %v", got, r.Summary)
			}
			if r.Template == nil {
				return
			}
			tmpl := bundle.Template(b, func(prefix string) string { return prefix + "_" })
			for i, h := range tmpl.IntegrationHooks {
				want, _ := protojson.Marshal(r.Template.IntegrationHooks[i].Config)
				wantC, _ := jcs.Transform(want)
				gotC, err := jcs.Transform(h.Config)
				if err != nil || string(wantC) != string(gotC) {
					t.Errorf("hook %d: config %s, want %s", i, gotC, wantC)
				}
			}
			for i, s := range tmpl.Steps {
				want := r.Template.Steps[i]
				if s.Key != want.Key || s.Position != int(want.Position) || s.Approval != nil && s.Approval.ApproverRoleID != want.Approval.ApproverRoleId {
					t.Errorf("step %+v, want %v", s, want)
				}
			}
		})
	}
}

func TestContractEntryDigest(t *testing.T) {
	var v struct {
		Entries []struct {
			ID          string
			Published   json.RawMessage
			EntryDigest string `json:"entry_digest"`
		}
		Responses []struct {
			Type string
			Body json.RawMessage
		}
	}
	contract(t, "armory_workflows_v1.json", &v)
	for _, e := range v.Entries {
		var w armoryv1.CatalogWorkflow
		if err := protojson.Unmarshal(e.Published, &w); err != nil {
			t.Fatal(err)
		}
		if got, err := bundle.EntryDigest(&w); err != nil || got != e.EntryDigest {
			t.Errorf("%s: digest %s, %v, want %s", e.ID, got, err, e.EntryDigest)
		}
	}
	for _, r := range v.Responses {
		if !strings.HasSuffix(r.Type, "GetCatalogWorkflowResponse") {
			continue
		}
		w, err := bundle.DecodeEntry(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := bundle.EntryDigest(w); err != nil || got != w.EntryDigest {
			t.Errorf("%s: digest %s, %v, want %s", w.Id, got, err, w.EntryDigest)
		}
	}
}
