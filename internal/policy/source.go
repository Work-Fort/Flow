// SPDX-License-Identifier: Apache-2.0
package policy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/tailscale/hujson"
)

// This file edits the HuJSON source of a policy, so that a change keeps the
// keys that Flow does not use and the comments of what it does not touch.

// modeledKeys are the top-level keys that Flow reads. All others belong to
// other services, or to nobody that it knows.
var modeledKeys = []string{"groups", "flow", "tests"}

// element is an array element or object member with the comments that belong to
// it: lead stands above it, and trail follows it on its last line.
type element struct {
	name  hujson.Value // of a member
	value hujson.Value
	lead  hujson.Extra
	trail hujson.Extra
}

// splitTrail splits extra after the comments that start on its first line.
func splitTrail(extra hujson.Extra) (trail, rest hujson.Extra) {
	end := 0
	for i := 0; i < len(extra); {
		switch {
		case extra[i] == '\n':
			return extra[:end], extra[end:]
		case extra[i] != '/':
			i++
		default:
			i += len(commentAt(extra[i:]))
			end = i
			if extra[i-1] == '\n' {
				return extra[:end], extra[end:]
			}
		}
	}
	return extra[:end], extra[end:]
}

// commentAt returns the comment at the start of b, with the newline that ends a
// line comment.
func commentAt(b []byte) []byte {
	end := "\n"
	if bytes.HasPrefix(b, []byte("/*")) {
		end = "*/"
	}
	if i := bytes.Index(b[min(2, len(b)):], []byte(end)); i >= 0 {
		return b[:2+i+len(end)]
	}
	return b
}

// comments returns the comments in extra, without surrounding whitespace.
func comments(extra hujson.Extra) []string {
	var out []string
	for i := 0; i < len(extra); {
		if extra[i] != '/' {
			i++
			continue
		}
		c := commentAt(extra[i:])
		out = append(out, strings.TrimSpace(string(c)))
		i += len(c)
	}
	return out
}

// valueComments returns every comment in v.
func valueComments(v *hujson.Value) []string {
	var out []string
	for w := range v.All() {
		out = append(out, comments(w.BeforeExtra)...)
		out = append(out, comments(w.AfterExtra)...)
		switch c := w.Value.(type) {
		case *hujson.Object:
			out = append(out, comments(c.AfterExtra)...)
		case *hujson.Array:
			out = append(out, comments(c.AfterExtra)...)
		}
	}
	return out
}

func (e *element) comments() []string {
	return slices.Concat(comments(e.lead), valueComments(&e.name), valueComments(&e.value), comments(e.trail))
}

// keepComments adds the comments of old that e lost above e.
func (e *element) keepComments(old element) {
	left := e.comments()
	for _, c := range old.comments() {
		if i := slices.Index(left, c); i >= 0 {
			left = slices.Delete(left, i, i+1)
			continue
		}
		e.lead = slices.Concat(e.lead, hujson.Extra("\n"+c+"\n"))
	}
}

// arrayElements splits v, which stays unchanged, or returns nil.
func arrayElements(v hujson.Value) []element {
	arr, ok := v.Clone().Value.(*hujson.Array)
	if !ok {
		return nil
	}
	out := make([]element, len(arr.Elements))
	for i, v := range arr.Elements {
		out[i] = element{value: v, lead: v.BeforeExtra}
		out[i].value.BeforeExtra = nil
	}
	assignTrails(out, arr.AfterExtra)
	return out
}

// objectMembers splits v, which stays unchanged, or returns nil.
func objectMembers(v hujson.Value) []element {
	obj, ok := v.Clone().Value.(*hujson.Object)
	if !ok {
		return nil
	}
	out := make([]element, len(obj.Members))
	for i, m := range obj.Members {
		out[i] = element{name: m.Name, value: m.Value, lead: m.Name.BeforeExtra}
		out[i].name.BeforeExtra = nil
	}
	assignTrails(out, obj.AfterExtra)
	return out
}

// assignTrails moves the comments on the line of each element from what follows
// it to the element. A comment on the line of the opening bracket belongs to no
// element, unless there is no line break at all.
func assignTrails(list []element, after hujson.Extra) {
	for i := range list {
		next := after
		if i+1 < len(list) {
			next = list[i+1].lead
		}
		trail, rest := splitTrail(next)
		list[i].trail = trail
		if i+1 < len(list) {
			list[i+1].lead = rest
		}
	}
	if len(list) > 0 {
		if trail, rest := splitTrail(list[0].lead); len(trail) > 0 && trail[len(trail)-1] == '\n' {
			list[0].lead = rest
		}
	}
}

// extras returns what stands before each element and before the closing bracket.
func extras(list []element) (before []hujson.Extra, after hujson.Extra) {
	var trail hujson.Extra
	for _, e := range list {
		// A comment above e must not end up on the line of what precedes it.
		if own, _ := splitTrail(e.lead); len(own) > 0 && !bytes.HasSuffix(trail, []byte("\n")) {
			trail = append(slices.Clone(trail), '\n')
		}
		before = append(before, slices.Concat(trail, e.lead))
		trail = e.trail
	}
	return before, trail
}

func joinArray(list []element) hujson.Value {
	arr := &hujson.Array{}
	before, after := extras(list)
	for i, e := range list {
		e.value.BeforeExtra = before[i]
		arr.Elements = append(arr.Elements, e.value)
	}
	arr.AfterExtra = after
	return hujson.Value{Value: arr}
}

func joinObject(list []element) hujson.Value {
	obj := &hujson.Object{}
	before, after := extras(list)
	for i, e := range list {
		e.name.BeforeExtra = before[i]
		obj.Members = append(obj.Members, hujson.ObjectMember{Name: e.name, Value: e.value})
	}
	obj.AfterExtra = after
	return hujson.Value{Value: obj}
}

func (e *element) key() string {
	if name, ok := e.name.Value.(hujson.Literal); ok {
		return name.String()
	}
	return ""
}

func newMember(key string, value hujson.Value) element {
	return element{name: hujson.Value{Value: hujson.String(key)}, value: value}
}

// toValue returns the JSON of v.
func toValue(v any) (hujson.Value, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return hujson.Value{}, fmt.Errorf("encode policy: %w", err)
	}
	out, err := hujson.Parse(buf.Bytes())
	out.BeforeExtra, out.AfterExtra = nil, nil
	return out, err
}

// plain returns the standard, minimal JSON of v, to compare values.
func plain(v hujson.Value) string {
	v = v.Clone()
	v.Minimize()
	return v.String()
}

// updateArray returns want with the elements that old has too, comments included.
func updateArray(old, want hujson.Value) hujson.Value {
	have := arrayElements(old)
	list := arrayElements(want)
	for i := range list {
		value := plain(list[i].value)
		if j := slices.IndexFunc(have, func(e element) bool { return plain(e.value) == value }); j >= 0 {
			list[i] = have[j]
			have = slices.Delete(have, j, j+1)
		}
	}
	return joinArray(list)
}

// updateObject returns want, an object without comments, as an edit of old.
func updateObject(old, want hujson.Value) hujson.Value {
	wanted := objectMembers(want)
	var list []element
	for _, e := range objectMembers(old) {
		i := slices.IndexFunc(wanted, func(w element) bool { return strings.EqualFold(w.key(), e.key()) })
		if i < 0 {
			continue
		}
		w := wanted[i]
		wanted = slices.Delete(wanted, i, i+1)
		if plain(e.value) != plain(w.value) {
			if w.value.Value.Kind() == '[' {
				e.value.Value = updateArray(e.value, w.value).Value
			} else {
				e.value.Value = w.value.Value
			}
		}
		list = append(list, e)
	}
	return joinObject(append(list, wanted...))
}

// rootMembers parses source. An empty one counts as an empty object.
func rootMembers(source []byte) (members []element, total int, err error) {
	if len(bytes.TrimSpace(source)) == 0 {
		return nil, 0, nil
	}
	root, err := hujson.Parse(source)
	if err != nil {
		return nil, 0, err
	}
	if root.Value.Kind() != '{' {
		return nil, 0, errors.New("the policy document is not an object")
	}
	return objectMembers(root), len(valueComments(&root)), nil
}

// lastMembers returns the index of each key in members. A key that is there
// twice counts as its last value, as in encoding/json.
func lastMembers(members []element) map[string]int {
	last := make(map[string]int, len(members))
	for i := range members {
		last[members[i].key()] = i
	}
	return last
}

// updateSource returns source with the groups, rules and tests of next, whose
// rules all have IDs. It keeps all other keys, and the comments of those, of
// groups and of rules with the same ID. dropped counts the comments that it
// cannot keep. Tests that are not in modeled stay as they are.
func updateSource(source []byte, next *Policy, modeled []string) (out []byte, dropped uint32, err error) {
	members, total, err := rootMembers(source)
	if err != nil {
		return nil, 0, fmt.Errorf("read policy source: %w", err)
	}
	last := lastMembers(members)
	section := func(key string) hujson.Value {
		if i, ok := last[key]; ok {
			return members[i].value
		}
		return hujson.Value{Value: hujson.Literal("null")}
	}

	values := map[string]hujson.Value{}
	if values["groups"], err = updateGroups(section("groups"), next.Groups); err != nil {
		return nil, 0, err
	}
	if values["flow"], err = updateRules(section("flow"), next.Flow); err != nil {
		return nil, 0, err
	}
	if len(next.tests) > 0 && slices.Contains(modeled, "tests") {
		if values["tests"], err = toValue(next.tests); err != nil {
			return nil, 0, err
		}
	}

	var list []element
	for i, e := range members {
		key := e.key()
		if !slices.Contains(modeled, key) {
			list = append(list, e)
			continue
		}
		if v, ok := values[key]; ok && last[key] == i {
			list = append(list, newMember(key, v))
			delete(values, key)
		}
	}
	for _, key := range modeled {
		if v, ok := values[key]; ok {
			list = append(list, newMember(key, v))
		}
	}
	root := joinObject(list)
	left := len(valueComments(&root))
	root.Format()
	out = root.Pack()
	if err := sameContent(out, next); err != nil {
		return nil, 0, err
	}
	return out, uint32(max(total-left, 0)), nil //nolint:gosec // bounded by the size of the document
}

// sameContent returns an error unless source says exactly what p does: a
// stored source must never disagree with the policy in force.
func sameContent(source []byte, p *Policy) error {
	got, err := Parse(source)
	if err != nil {
		return fmt.Errorf("edit policy source: %w", err)
	}
	got.normalize()
	for i := range got.Flow {
		if len(got.Flow[i].Instances) > 0 {
			got.Flow[i].Instances = dedupe(got.Flow[i].Instances)
		}
	}
	_, _, have, err := encode(got)
	if err != nil {
		return err
	}
	_, _, want, err := encode(p)
	if err != nil {
		return err
	}
	if have != want {
		return errors.New("edit policy source: the edited document does not match the change")
	}
	return nil
}

func dedupe(in []string) []string {
	var out []string
	for _, s := range in {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func updateGroups(old hujson.Value, groups map[string][]string) (hujson.Value, error) {
	members := objectMembers(old)
	last := lastMembers(members)
	var list []element
	for i, e := range members {
		name := e.key()
		want, ok := groups[name]
		if !ok || last[name] != i {
			continue
		}
		var have []string
		// The order of members means nothing, so it stays as written.
		if json.Unmarshal([]byte(plain(e.value)), &have) != nil || !slices.Equal(uniqueSorted(have), uniqueSorted(want)) {
			value, err := toValue(append([]string{}, want...))
			if err != nil {
				return hujson.Value{}, err
			}
			e.value.Value = updateArray(e.value, value).Value
			e.keepComments(members[i])
		}
		list = append(list, e)
	}
	for _, name := range slices.Sorted(maps.Keys(groups)) {
		if _, had := last[name]; had {
			continue
		}
		value, err := toValue(append([]string{}, groups[name]...))
		if err != nil {
			return hujson.Value{}, err
		}
		list = append(list, newMember(name, value))
	}
	return joinObject(list), nil
}

// updateRules returns rules as an edit of old, the source of other rules.
func updateRules(old hujson.Value, rules []Rule) (hujson.Value, error) {
	elements := arrayElements(old)
	had := make([]Rule, len(elements))
	for i, e := range elements {
		if err := json.Unmarshal([]byte(plain(e.value)), &had[i]); err != nil {
			return hujson.Value{}, fmt.Errorf("read rule %d of the policy source: %w", i, err)
		}
	}
	list := make([]element, 0, len(rules))
	for _, r := range rules {
		value, err := toValue(r)
		if err != nil {
			return hujson.Value{}, err
		}
		j := slices.IndexFunc(had, func(h Rule) bool { return r.ID != "" && h.ID == r.ID })
		if j < 0 {
			list = append(list, element{value: value})
			continue
		}
		e := elements[j]
		if ruleKey(had[j]) != ruleKey(r) {
			e.value.Value = updateObject(e.value, value).Value
			e.keepComments(elements[j])
		}
		list = append(list, e)
	}
	return joinArray(list), nil
}

// pinSource returns source, whose parsed form is next before it got rule IDs
// and before its instance keys became IDs, with both written into it. Nothing
// else changes, so a document that has them already stays as it is.
func pinSource(source []byte, next *Policy, instanceID func(ref string) (string, error)) ([]byte, error) {
	root, err := hujson.Parse(source)
	if err != nil {
		return nil, fmt.Errorf("read policy source: %w", err)
	}
	doc, ok := root.Value.(*hujson.Object)
	if !ok {
		return nil, errors.New("the policy document is not an object")
	}
	changed := false
	for i := len(doc.Members) - 1; i >= 0; i-- {
		if name, ok := doc.Members[i].Name.Value.(hujson.Literal); !ok || name.String() != "flow" {
			continue
		}
		rules, ok := doc.Members[i].Value.Value.(*hujson.Array)
		if !ok {
			break
		}
		for j := range rules.Elements {
			rule, ok := rules.Elements[j].Value.(*hujson.Object)
			if !ok || j >= len(next.Flow) {
				continue
			}
			hasID := false
			for k := range rule.Members {
				m := &rule.Members[k]
				name, _ := m.Name.Value.(hujson.Literal)
				switch {
				case strings.EqualFold(name.String(), "id"):
					hasID = true
					if v, ok := m.Value.Value.(hujson.Literal); !ok || v.Kind() != '"' || v.String() == "" {
						m.Value.Value, changed = hujson.String(next.Flow[j].ID), true
					}
				case strings.EqualFold(name.String(), "instances"):
					refs, ok := m.Value.Value.(*hujson.Array)
					if !ok {
						continue
					}
					for n := range refs.Elements {
						v, ok := refs.Elements[n].Value.(hujson.Literal)
						if !ok {
							continue
						}
						id, err := instanceID(v.String())
						if err != nil {
							return nil, err
						}
						if id != v.String() {
							refs.Elements[n].Value, changed = hujson.String(id), true
						}
					}
				}
			}
			if !hasID {
				if len(rule.Members) > 0 && len(rule.Members[0].Name.BeforeExtra) == 0 {
					rule.Members[0].Name.BeforeExtra = hujson.Extra(" ")
				}
				id := hujson.ObjectMember{Name: hujson.Value{Value: hujson.String("id")}, Value: hujson.Value{BeforeExtra: hujson.Extra(" "), Value: hujson.String(next.Flow[j].ID)}}
				rule.Members = slices.Insert(rule.Members, 0, id)
				changed = true
			}
		}
		break
	}
	if changed {
		source = root.Pack()
	}
	return source, sameContent(source, next)
}
