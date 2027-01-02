// SPDX-License-Identifier: Apache-2.0
package bundle

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"google.golang.org/protobuf/reflect/protoreflect"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Share is what an export of a template to share is made from.
type Share struct {
	Template *domain.WorkflowTemplate
	// Instance is nil for only the template. Its items are never read.
	Instance     *domain.WorkflowInstance
	IncludeRules bool
	Replacements []*flowv1.ExportTextReplacement
	// Principals are the people and agents whose names are looked for.
	Principals []domain.Principal
}

// Misfits are the replacements that don't fit, and where the changed texts break a rule.
// Nothing in it quotes a text.
type Misfits struct{ Problems []Problem }

func (e *Misfits) Error() string { return "the replacements don't fit" }

// Share answers an export (template_export.proto). Its errors are an *Invalid for the
// template and a *Misfits for the replacements.
func (c Checker) Share(s Share) (*flowv1.ExportTemplateResponse, error) {
	var rules []domain.InstanceRule
	var left []Left
	if i := s.Instance; i != nil {
		for _, l := range []struct {
			has bool
			Left
		}{
			{i.TeamID != "", Left{"team_id", "A team belongs to one Fort."}},
			{i.ProjectID != "", Left{"project_id", "A project belongs to one Fort."}},
			{i.Lead != "", Left{"lead", whyPeople}},
			{len(i.IntegrationConfigs) > 0, Left{"integration_configs", whyConnected}},
			{len(i.AcceptsItemsFrom) > 0, Left{"accepts_items_from", whyBoards}},
			{len(i.Rules) > 0 && !s.IncludeRules, Left{"rules", "Rules are only shared if you choose to."}},
		} {
			if l.has {
				left = append(left, l.Left)
			}
		}
		if s.IncludeRules {
			rules = i.Rules
		}
	}
	x, err := c.Export(s.Template, rules)
	if err != nil {
		return nil, err
	}
	b := x.Bundle
	b.PreviewScreens = Examples(b)
	if problems := c.Check(b); len(problems) > 0 {
		return nil, &Invalid{Problems: problems}
	}
	if err := c.replace(b, s.Replacements); err != nil {
		return nil, err
	}
	raw, err := Encode(b)
	if err != nil {
		return nil, err
	}
	if len(raw) > MaxBytes {
		return nil, &Invalid{Problems: []Problem{{Message: fmt.Sprintf("the workflow is larger than %d bytes", MaxBytes)}}}
	}
	out := &flowv1.ExportTemplateResponse{CanonicalBundle: string(raw), Bundle: b, Summary: Summary(b), Findings: find(b, s.names(x))}
	for _, l := range append(left, x.Left...) {
		out.LeftOut = append(out.LeftOut, &flowv1.ExportLeftOut{Part: l.Part, Why: l.Why})
	}
	return out, nil
}

func (c Checker) replace(b *flowv1.WorkflowBundle, replacements []*flowv1.ExportTextReplacement) error {
	if len(replacements) == 0 {
		return nil
	}
	at := map[string]textRef{}
	for _, t := range texts(b) {
		at[t.location] = t
	}
	var bad []Problem
	for i, r := range replacements {
		t, ok := at[r.GetLocation()]
		switch {
		case !ok:
			bad = append(bad, Problem{fmt.Sprintf("replacements[%d].location", i), "is not a text of the workflow that can be changed"})
		case r.GetMatchedText() == "" || !strings.Contains(t.get(), r.GetMatchedText()):
			bad = append(bad, Problem{fmt.Sprintf("replacements[%d].matched_text", i), "is not in that text"})
		default:
			t.set(strings.ReplaceAll(t.get(), r.GetMatchedText(), r.GetReplacement()))
		}
		if len(bad) == maxProblems {
			break
		}
	}
	if len(bad) > 0 {
		return &Misfits{Problems: bad}
	}
	followOptions(b)
	for _, p := range c.Check(b) { // its messages could quote a text
		bad = append(bad, Problem{p.Location, "breaks a rule for shared workflows after the replacements"})
	}
	if len(bad) > 0 {
		return &Misfits{Problems: bad}
	}
	return nil
}

// textRef is one string in a bundle that a person may have written.
type textRef struct {
	location string
	get      func() string
	set      func(string)
}

// fixedRE matches where a value has a fixed meaning, which no replacement changes.
var fixedRE = regexp.MustCompile(`(^|[._])(key|slot|step|kind|type|action|transition|on|mode|item|from|to|fields?|view)$|(_slots|views|fields|_columns|_steps)\[\d+\]$`)

// texts returns the texts of b in the order of the contract's fields.
func texts(b *flowv1.WorkflowBundle) []textRef {
	var out []textRef
	add := func(location string, get func() string, set func(string)) {
		if !fixedRE.MatchString(location) {
			out = append(out, textRef{location, get, set})
		}
	}
	var walk func(m protoreflect.Message, at string)
	walk = func(m protoreflect.Message, at string) {
		fields := m.Descriptor().Fields()
		for i := range fields.Len() {
			f := fields.Get(i)
			if !m.Has(f) {
				continue
			}
			path := strings.TrimPrefix(at+"."+string(f.Name()), ".")
			isText := f.Kind() == protoreflect.StringKind
			switch {
			case f.IsMap():
				values := m.Mutable(f).Map()
				var keys []string
				values.Range(func(k protoreflect.MapKey, _ protoreflect.Value) bool { keys = append(keys, k.String()); return true })
				slices.Sort(keys)
				for _, k := range keys {
					key := protoreflect.ValueOfString(k).MapKey()
					// The value of a map is text, whatever its key is called.
					out = append(out, textRef{path + "." + k, func() string { return values.Get(key).String() }, func(s string) { values.Set(key, protoreflect.ValueOfString(s)) }})
				}
			case f.IsList():
				list := m.Mutable(f).List()
				for j := range list.Len() {
					path := path + "[" + strconv.Itoa(j) + "]"
					if f.Message() != nil {
						walk(list.Get(j).Message(), path)
					} else if isText {
						add(path, func() string { return list.Get(j).String() }, func(s string) { list.Set(j, protoreflect.ValueOfString(s)) })
					}
				}
			case f.Message() != nil:
				walk(m.Mutable(f).Message(), path)
			case isText:
				add(path, func() string { return m.Get(f).String() }, func(s string) { m.Set(f, protoreflect.ValueOfString(s)) })
			}
		}
	}
	walk(b.ProtoReflect(), "")
	return out
}

// Examples makes up preview screens for b: the board, one item and the form for a new one.
// It knows nothing but the steps and fields in b.
func Examples(b *flowv1.WorkflowBundle) []*flowv1.WorkflowPreviewScreen {
	if len(b.Steps) == 0 {
		return nil
	}
	example := func(n, step int) *flowv1.WorkflowPreviewExample {
		e := &flowv1.WorkflowPreviewExample{Title: "Example item " + strconv.Itoa(n+1), Step: b.Steps[step].Key}
		for _, h := range b.GetUiConfig().GetFieldHints() {
			if f := exampleField(h, n); f != nil && len(e.Fields) < maxEntries {
				e.Fields = append(e.Fields, f)
			}
		}
		return e
	}
	board := &flowv1.WorkflowPreviewScreen{Name: "Board", Kind: "board"}
	for i := range min(len(b.Steps), maxExamples-2) {
		board.Items = append(board.Items, example(i, i))
	}
	return []*flowv1.WorkflowPreviewScreen{
		board,
		{Name: "Item", Kind: "item", Items: []*flowv1.WorkflowPreviewExample{example(0, 0)}},
		{Name: "New item", Kind: "form", Items: []*flowv1.WorkflowPreviewExample{example(1, 0)}},
	}
}

// exampleField is the value of the n-th example for h; nil for a field that has none.
func exampleField(h *flowv1.WorkflowFieldHint, n int) *flowv1.WorkflowPreviewField {
	f := &flowv1.WorkflowPreviewField{Key: h.Key}
	switch h.Type {
	case "string", "markdown":
		f.Value = &flowv1.WorkflowPreviewField_Text{Text: "Example text"}
	case "enum":
		if len(h.Options) == 0 {
			return nil
		}
		f.Value = &flowv1.WorkflowPreviewField_Text{Text: h.Options[n%len(h.Options)]}
	case "string_list":
		f.Value = &flowv1.WorkflowPreviewField_TextList{TextList: &flowv1.WorkflowPreviewTextList{Items: []string{"Example entry"}}}
	case "number":
		f.Value = &flowv1.WorkflowPreviewField_Number{Number: strconv.Itoa((n%4 + 1) * 25)}
	case "boolean":
		f.Value = &flowv1.WorkflowPreviewField_Boolean{Boolean: n%2 == 0}
	default:
		return nil
	}
	return f
}

// followOptions gives an example another option if the one that it had was changed.
func followOptions(b *flowv1.WorkflowBundle) {
	options := map[string][]string{}
	for _, h := range b.GetUiConfig().GetFieldHints() {
		if h.Type == "enum" && len(h.Options) > 0 {
			options[h.Key] = h.Options
		}
	}
	for _, s := range b.PreviewScreens {
		for _, e := range s.Items {
			for _, f := range e.Fields {
				if o := options[f.Key]; o != nil && !slices.Contains(o, f.GetText()) {
					f.Value = &flowv1.WorkflowPreviewField_Text{Text: o[0]}
				}
			}
		}
	}
}
