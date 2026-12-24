// SPDX-License-Identifier: Apache-2.0
package config

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Op is what an action does to an object.
type Op string

// The operations of a plan.
const (
	OpCreate Op = "create"
	OpUpdate Op = "update"
	OpDelete Op = "delete"
)

// Change is one field-level difference of an update. Path names the field
// with dots; entries of keyed lists are named by their key, as in
// "steps.review.name" or "transitions.approve.to".
type Change struct {
	Path string `json:"path"`
	// Old is the live value, nil when the field is being added.
	Old any `json:"old,omitempty"`
	// New is the desired value, nil when the field is being removed.
	New any `json:"new,omitempty"`
	// Destructive marks the removal of a sub-object: a step, transition,
	// integration hook or config, instance rule, vocabulary event, policy group
	// or rule.
	Destructive bool `json:"destructive,omitempty"`
}

// Action is a change to one object.
type Action struct {
	Kind Kind   `json:"kind"`
	Key  string `json:"key"`
	Op   Op     `json:"op"`
	// Destructive is set for deletes and for updates that remove
	// sub-objects (see Change.Destructive). Apply refuses destructive
	// actions unless they are explicitly allowed.
	Destructive bool `json:"destructive,omitempty"`
	// Changes are the field-level differences of an update.
	Changes []Change `json:"changes,omitempty"`
	// Desired is the declared object (*Project, *Template, ...) for creates
	// and updates.
	Desired any `json:"desired,omitempty"`
	// Live is the live object for updates and deletes.
	Live any `json:"live,omitempty"`
	// Unresolved lists the references of Desired that are still raw IDs (see
	// [Config].Unresolved).
	Unresolved []UnresolvedReference `json:"unresolved,omitempty"`
}

// ObjectRef names one object.
type ObjectRef struct {
	Kind Kind   `json:"kind"`
	Key  string `json:"key"`
}

// Summary counts a plan's actions.
type Summary struct {
	Create      int `json:"create"`
	Update      int `json:"update"`
	Delete      int `json:"delete"`
	Unchanged   int `json:"unchanged"`
	Destructive int `json:"destructive"`
}

// PlanResult is the difference between a desired and a live configuration.
type PlanResult struct {
	// Actions are in the order Apply runs them: creates and updates in
	// dependency order (vocabularies, templates, projects, instances,
	// policy), then deletes in reverse dependency order; within a kind,
	// by key.
	Actions []Action `json:"actions"`
	// Unchanged lists the declared objects that already match.
	Unchanged []ObjectRef `json:"unchanged,omitempty"`
	// NotCompared lists the declared objects whose live state could not be
	// exported, or has a reference that the caller may not read. What to do
	// with them is unknown, so Apply refuses the plan.
	NotCompared []SkippedObject `json:"not_compared,omitempty"`
	// Kept lists live objects that are not declared but are not deleted
	// either, because the export the files come from left them out (see
	// [Config].Skipped) or because such an object or an unresolved reference
	// uses them.
	Kept    []ObjectRef `json:"kept,omitempty"`
	Summary Summary     `json:"summary"`
}

// Empty reports whether the plan changes nothing.
func (p *PlanResult) Empty() bool { return len(p.Actions) == 0 }

// HasDestructive reports whether any action is destructive.
func (p *PlanResult) HasDestructive() bool { return p.Summary.Destructive > 0 }

// Plan compares desired with live by key and lists what would make live
// match desired. It is pure and deterministic: it reads nothing and the
// same inputs always give the same plan.
//
// Every declared kind is managed in full: a live object of a kind that
// desired does not declare is deleted. The policy is the exception: when
// desired.Policy is nil it is left alone. So are the objects that an export
// left out (see [Config].Skipped): those that desired lists as skipped are
// kept, and those that live lists are reported, not created. A reference that
// desired lists as unresolved is taken from live, and what it refers to is
// kept. Built-in templates are never part of a plan; declaring one is an error.
func Plan(desired, live *Config) (*PlanResult, error) {
	if desired == nil {
		desired = &Config{}
	}
	if live == nil {
		live = &Config{}
	}
	d, l := desired.Clone(), live.Clone()
	for _, t := range d.Templates {
		if IsBuiltinTemplateKey(t.Key) {
			return nil, fmt.Errorf("config: template %q is a built-in template and can't be declared", t.Key)
		}
	}
	l.Templates = slices.DeleteFunc(l.Templates, func(t Template) bool { return IsBuiltinTemplateKey(t.Key) })
	if err := Normalize(d); err != nil {
		return nil, err
	}
	if err := Normalize(l); err != nil {
		return nil, err
	}
	if d.Policy != nil && l.Policy != nil {
		adoptRuleIDs(d.Policy, l.Policy)
		if err := Normalize(d); err != nil {
			return nil, err
		}
	}

	res := &PlanResult{Actions: []Action{}}
	unresolved, used := adoptLiveReferences(d, l)
	if err := Normalize(d); err != nil { // adopted references are sorted by key
		return nil, err
	}
	// Clone drops what only Export knows, so use live's own list.
	keep, notCompared := keptObjects(d, l, used), notComparedObjects(d, l, live.Unresolved)
	var deletes [][]Action
	for _, kind := range Kinds {
		dObjs, lObjs, err := objectsOf(kind, d, l)
		if err != nil {
			return nil, err
		}
		var kindDeletes []Action
		for _, key := range sortedKeys(mergeKeys(dObjs, lObjs)) {
			dv, inD := dObjs[key]
			lv, inL := lObjs[key]
			ref := ObjectRef{Kind: kind, Key: key}
			reason, unknown := notCompared[ref]
			switch {
			case inD && unknown:
				res.NotCompared = append(res.NotCompared, SkippedObject{Kind: kind, Key: key, Reason: reason})
			case !inD && inL && keep[ref]:
				res.Kept = append(res.Kept, ref)
			case inD && !inL:
				res.Actions = append(res.Actions, Action{Kind: kind, Key: key, Op: OpCreate, Desired: dv.obj, Unresolved: unresolved[ref]})
			case !inD && inL:
				kindDeletes = append(kindDeletes, Action{Kind: kind, Key: key, Op: OpDelete, Destructive: true, Live: lv.obj})
			default:
				changes := diffValues("", lv.canon, dv.canon)
				if len(changes) == 0 {
					res.Unchanged = append(res.Unchanged, ref)
					continue
				}
				a := Action{Kind: kind, Key: key, Op: OpUpdate, Changes: changes, Desired: dv.obj, Live: lv.obj, Unresolved: unresolved[ref]}
				for _, ch := range changes {
					a.Destructive = a.Destructive || ch.Destructive
				}
				res.Actions = append(res.Actions, a)
			}
		}
		deletes = append(deletes, kindDeletes)
	}
	orderRuleTargets(res.Actions)
	for i := len(deletes) - 1; i >= 0; i-- {
		res.Actions = append(res.Actions, deletes[i]...)
	}

	for _, a := range res.Actions {
		switch a.Op {
		case OpCreate:
			res.Summary.Create++
		case OpUpdate:
			res.Summary.Update++
		case OpDelete:
			res.Summary.Delete++
		}
		if a.Destructive {
			res.Summary.Destructive++
		}
	}
	res.Summary.Unchanged = len(res.Unchanged)
	return res, nil
}

// keptObjects are the live objects that must not be deleted although desired
// may not declare them: those it lists as skipped, those that its unresolved
// references refer to (used), and what they refer to.
func keptObjects(desired, live *Config, used map[ObjectRef]bool) map[ObjectRef]bool {
	keep := maps.Clone(used)
	for _, s := range desired.Skipped {
		keep[ObjectRef{s.Kind, s.Key}] = true
	}
	for _, in := range live.Instances {
		if keep[ObjectRef{KindInstance, in.Key}] {
			keep[ObjectRef{KindTemplate, in.Template}] = true
			keep[ObjectRef{KindProject, in.Project}] = true
		}
	}
	for _, p := range live.Projects {
		if keep[ObjectRef{KindProject, p.Key}] {
			keep[ObjectRef{KindTemplate, p.Template}] = true
			keep[ObjectRef{KindVocabulary, p.Vocabulary}] = true
		}
	}
	return keep
}

// notComparedObjects are the objects that exist, or may exist, although live
// does not have them or knows them only in part, and why: those live lists as
// skipped, those with a reference that the caller may not read and that desired
// declares differently (it may be the same object), and the declared projects of
// such instances, which the caller may not be able to read.
func notComparedObjects(desired, live *Config, unresolved []UnresolvedReference) map[ObjectRef]string {
	out := map[ObjectRef]string{}
	for _, s := range live.Skipped {
		out[ObjectRef{s.Kind, s.Key}] = s.Reason
	}
	for _, u := range unresolved {
		if u.unreadable && !desired.has(u) {
			out[ObjectRef{u.Kind, u.Key}] = u.Field + ": " + u.Reason
		}
	}
	readable := map[string]bool{}
	for _, p := range live.Projects {
		readable[p.Key] = true
	}
	for _, in := range desired.Instances {
		ref := ObjectRef{KindProject, in.Project}
		if _, skipped := out[ObjectRef{KindInstance, in.Key}]; !skipped || in.Project == "" || readable[in.Project] {
			continue
		}
		if _, known := out[ref]; !known {
			out[ref] = fmt.Sprintf("not in the live configuration, but the project of instance %q is not known, so the project may exist and not be readable", in.Key)
		}
	}
	return out
}

// orderRuleTargets moves the creates and updates of instances that rules
// create items in before the instances whose rules do, so a target accepts
// its sources (accepts_items_from) before their rules are applied. Cycles
// keep key order.
func orderRuleTargets(actions []Action) {
	start, end := -1, -1
	for i, a := range actions {
		if a.Kind == KindInstance && a.Op != OpDelete {
			if start < 0 {
				start = i
			}
			end = i + 1
		}
	}
	if start < 0 {
		return
	}
	group := slices.Clone(actions[start:end])
	index := map[string]int{}
	for i, a := range group {
		index[a.Key] = i
	}
	var out []Action
	state := make([]int, len(group)) // 0 new, 1 visiting, 2 done
	var visit func(i int)
	visit = func(i int) {
		if state[i] != 0 {
			return
		}
		state[i] = 1
		if in, ok := group[i].Desired.(*Instance); ok {
			for _, key := range domain.CreateTargets(in.Rules) {
				if j, ok := index[key]; ok && j != i {
					visit(j)
				}
			}
		}
		state[i] = 2
		out = append(out, group[i])
	}
	for i := range group {
		visit(i)
	}
	copy(actions[start:end], out)
}

// adoptRuleIDs gives each desired rule without an ID the ID of an unpaired
// live rule with the same content, so rules can be declared without IDs.
func adoptRuleIDs(d, l *Policy) {
	taken := map[string]bool{}
	for _, r := range d.Rules {
		if r.ID != "" {
			taken[r.ID] = true
		}
	}
	for i := range d.Rules {
		if d.Rules[i].ID != "" {
			continue
		}
		sig := ruleSignature(d.Rules[i])
		for _, lr := range l.Rules {
			if lr.ID != "" && !taken[lr.ID] && ruleSignature(lr) == sig {
				d.Rules[i].ID = lr.ID
				taken[lr.ID] = true
				break
			}
		}
	}
}

type planObject struct {
	obj   any
	canon any
}

func mergeKeys(a, b map[string]planObject) map[string]bool {
	out := map[string]bool{}
	for k := range a {
		out[k] = true
	}
	for k := range b {
		out[k] = true
	}
	return out
}

func objectsOf(kind Kind, d, l *Config) (map[string]planObject, map[string]planObject, error) {
	collect := func(c *Config) (map[string]planObject, error) {
		out := map[string]planObject{}
		add := func(key string, obj any) error {
			cv, err := canonical(kind, obj)
			if err != nil {
				return fmt.Errorf("config: %s %q: %w", kind, key, err)
			}
			out[key] = planObject{obj: obj, canon: cv}
			return nil
		}
		var err error
		switch kind {
		case KindProject:
			for i := range c.Projects {
				err = firstErr(err, add(c.Projects[i].Key, &c.Projects[i]))
			}
		case KindVocabulary:
			for i := range c.Vocabularies {
				err = firstErr(err, add(c.Vocabularies[i].Key, &c.Vocabularies[i]))
			}
		case KindTemplate:
			for i := range c.Templates {
				err = firstErr(err, add(c.Templates[i].Key, &c.Templates[i]))
			}
		case KindInstance:
			for i := range c.Instances {
				err = firstErr(err, add(c.Instances[i].Key, &c.Instances[i]))
			}
		case KindPolicy:
			if c.Policy != nil {
				err = add(PolicyKey, c.Policy)
			}
		}
		return out, err
	}
	dm, err := collect(d)
	if err != nil {
		return nil, nil, err
	}
	lm, err := collect(l)
	if err != nil {
		return nil, nil, err
	}
	if kind == KindPolicy && d.Policy == nil {
		// An undeclared policy is not managed.
		lm = map[string]planObject{}
	}
	return dm, lm, nil
}

func firstErr(a, b error) error {
	if a != nil {
		return a
	}
	return b
}

// keyedLists names, per kind, the list fields whose entries have an
// identity; canonical turns them into maps by that identity so diffs name
// entries by key. Removing such an entry is destructive.
var keyedLists = map[Kind]map[string]func(map[string]any) string{
	KindVocabulary: {"events": field("event_type")},
	KindTemplate: {
		"steps":             field("key"),
		"transitions":       field("key"),
		"integration_hooks": func(m map[string]any) string { return joinFields(m, "transition", "event", "adapter_type", "action") },
	},
	KindInstance: {"integration_configs": field("adapter_type"), "rules": field("key")},
	KindPolicy:   {"rules": field("id")},
}

// destructiveMaps are map fields whose entries are sub-objects.
var destructiveMaps = map[Kind][]string{KindPolicy: {"groups"}}

func field(name string) func(map[string]any) string {
	return func(m map[string]any) string { s, _ := m[name].(string); return s }
}

func joinFields(m map[string]any, names ...string) string {
	parts := make([]string, len(names))
	for i, n := range names {
		parts[i], _ = m[n].(string)
	}
	return strings.Join(parts, "/")
}

// canonical turns obj into plain JSON values with its keyed lists turned
// into maps by identity. Entries with an empty or repeated identity get a
// "#n" suffix.
func canonical(kind Kind, obj any) (any, error) {
	data, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	for fieldName, ident := range keyedLists[kind] {
		list, ok := m[fieldName].([]any)
		if !ok {
			continue
		}
		byKey := make(map[string]any, len(list))
		for _, item := range list {
			im, _ := item.(map[string]any)
			k := ident(im)
			if k == "" {
				k = "#"
			}
			base := k
			for n := 2; ; n++ {
				if _, dup := byKey[k]; !dup {
					break
				}
				k = base + "#" + strconv.Itoa(n)
			}
			byKey[k] = item
		}
		m[fieldName] = byKey
	}
	// Policy rules without an ID (new ones) are keyed by content.
	if kind == KindPolicy {
		if rules, ok := m["rules"].(map[string]any); ok {
			for k, v := range rules {
				if strings.HasPrefix(k, "#") {
					delete(rules, k)
					rules["new:"+jsonString(v)] = v
				}
			}
		}
	}
	return markKeyed(kind, m), nil
}

// keyedMap marks a map that came from a keyed list or a destructive map
// field, so diffValues flags removals in it.
type keyedMap map[string]any

func markKeyed(kind Kind, m map[string]any) map[string]any {
	for name := range keyedLists[kind] {
		if v, ok := m[name].(map[string]any); ok {
			m[name] = keyedMap(v)
		}
	}
	for _, name := range destructiveMaps[kind] {
		if v, ok := m[name].(map[string]any); ok {
			m[name] = keyedMap(v)
		}
	}
	return m
}

// diffValues lists the differences from old (live) to new (desired).
func diffValues(path string, old, new any) []Change {
	switch o := old.(type) {
	case keyedMap:
		if n, ok := new.(keyedMap); ok {
			return diffMaps(path, o, n, true)
		}
	case map[string]any:
		if n, ok := new.(map[string]any); ok {
			return diffMaps(path, o, n, false)
		}
	}
	if old == nil {
		if n, ok := new.(keyedMap); ok {
			return diffMaps(path, keyedMap{}, n, true)
		}
	}
	if new == nil {
		if o, ok := old.(keyedMap); ok {
			return diffMaps(path, o, keyedMap{}, true)
		}
	}
	if reflect.DeepEqual(old, new) {
		return nil
	}
	return []Change{{Path: path, Old: plain(old), New: plain(new)}}
}

func diffMaps(path string, o, n map[string]any, keyed bool) []Change {
	keys := map[string]bool{}
	for k := range o {
		keys[k] = true
	}
	for k := range n {
		keys[k] = true
	}
	var out []Change
	for _, k := range sortedKeys(keys) {
		p := k
		if path != "" {
			p = path + "." + k
		}
		ov, inO := o[k]
		nv, inN := n[k]
		switch {
		case keyed && inO && !inN:
			out = append(out, Change{Path: p, Old: plain(ov), Destructive: true})
		case keyed && !inO && inN:
			out = append(out, Change{Path: p, New: plain(nv)})
		default:
			out = append(out, diffValues(p, ov, nv)...)
		}
	}
	return out
}

// plain strips keyedMap markers so changes marshal as ordinary JSON.
func plain(v any) any {
	switch t := v.(type) {
	case keyedMap:
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[k] = plain(x)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[k] = plain(x)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = plain(x)
		}
		return out
	}
	return v
}
