// SPDX-License-Identifier: Apache-2.0
package config

import (
	"cmp"
	"fmt"
)

// UnresolvedReference is a reference that Export could not resolve to a key.
// The object is exported with the raw ID in that field.
type UnresolvedReference struct {
	// Kind and Key name the object that has the reference.
	Kind Kind   `json:"kind" yaml:"kind"`
	Key  string `json:"key" yaml:"key"`
	// Field is the path of the reference in the object, for example
	// "project" or "steps.review.approval.rejection_step".
	Field string `json:"field" yaml:"field"`
	// ID is the raw ID, which is the field's value.
	ID     string `json:"id" yaml:"id"`
	Reason string `json:"reason,omitempty" yaml:"reason,omitempty"`

	// unreadable is set when the referenced object exists but the caller may
	// not read it, so that its key is unknown.
	unreadable bool
}

func (u UnresolvedReference) String() string {
	return fmt.Sprintf("%s: %s: %s", objectLabel(u.Kind, u.Key), u.Field, u.Reason)
}

// reference is a field of an object that refers to something by key, or by
// raw ID if it is unresolved.
type reference struct {
	field string
	// target is the kind of the referenced object, empty for a step or
	// transition of the same template.
	target Kind
	// value holds the reference. A policy rule has a second field, byKey,
	// that is used instead when its project is named by key.
	value, byKey *string
}

func (r reference) get() string {
	if r.byKey != nil && *r.byKey != "" {
		return *r.byKey
	}
	return *r.value
}

// set makes r refer to what from refers to.
func (r reference) set(from reference) {
	*r.value = *from.value
	if r.byKey != nil && from.byKey != nil {
		*r.byKey = *from.byKey
	}
}

func rejectionStepField(step string) string { return "steps." + step + ".approval.rejection_step" }

func transitionField(transition, end string) string { return "transitions." + transition + "." + end }

// hookTransitionField names a hook without its transition, which is the
// reference itself. Hooks may share a name.
func hookTransitionField(h IntegrationHook) string {
	return "integration_hooks." + cmp.Or(h.Event, defaultHookEvent) + "/" + h.AdapterType + "/" + h.Action + ".transition"
}

func ruleProjectField(rule string) string { return "rules." + rule + ".project" }

func ruleInstancesField(rule string) string { return "rules." + rule + ".instances" }

// references returns the references of the object kind/key in c. Setting them
// changes c.
func (c *Config) references(kind Kind, key string) []reference {
	var out []reference
	add := func(field string, target Kind, value *string) {
		out = append(out, reference{field: field, target: target, value: value})
	}
	switch kind {
	case KindProject:
		for i := range c.Projects {
			if p := &c.Projects[i]; p.Key == key {
				add("template", KindTemplate, &p.Template)
				add("vocabulary", KindVocabulary, &p.Vocabulary)
			}
		}
	case KindInstance:
		for i := range c.Instances {
			if in := &c.Instances[i]; in.Key == key {
				add("template", KindTemplate, &in.Template)
				add("project", KindProject, &in.Project)
			}
		}
	case KindTemplate:
		for i := range c.Templates {
			t := &c.Templates[i]
			if t.Key != key {
				continue
			}
			for j := range t.Steps {
				if a := t.Steps[j].Approval; a != nil {
					add(rejectionStepField(t.Steps[j].Key), "", &a.RejectionStep)
				}
			}
			for j := range t.Transitions {
				tr := &t.Transitions[j]
				add(transitionField(tr.Key, "from"), "", &tr.From)
				add(transitionField(tr.Key, "to"), "", &tr.To)
			}
			for j := range t.IntegrationHooks {
				h := &t.IntegrationHooks[j]
				add(hookTransitionField(*h), "", &h.Transition)
			}
		}
	case KindPolicy:
		if c.Policy == nil {
			break
		}
		for i := range c.Policy.Rules {
			r := &c.Policy.Rules[i]
			if r.ID == "" {
				continue
			}
			out = append(out, reference{field: ruleProjectField(r.ID), target: KindProject, value: &r.Project, byKey: &r.ProjectKey})
			for j := range r.Instances {
				add(ruleInstancesField(r.ID), KindInstance, &r.Instances[j])
			}
		}
	}
	return out
}

// has reports whether u's field in c still holds u's raw ID.
func (c *Config) has(u UnresolvedReference) bool {
	for _, r := range c.references(u.Kind, u.Key) {
		if r.field == u.Field && r.get() == u.ID {
			return true
		}
	}
	return false
}

// adoptLiveReferences gives each unresolved reference of desired the value
// that live has there: the raw ID in the files says that the export did not
// know the key, not that the reference should change. It returns the
// references that stay unresolved, by object, and the live objects that the
// others refer to.
//
// A list (the instances of a policy rule, hooks with the same name) is left as
// it is unless exactly the unresolved entries differ from live.
func adoptLiveReferences(desired, live *Config) (left map[ObjectRef][]UnresolvedReference, used map[ObjectRef]bool) {
	left, used = map[ObjectRef][]UnresolvedReference{}, map[ObjectRef]bool{}
	for _, u := range desired.Unresolved {
		if !desired.has(u) {
			continue // corrected in the files
		}
		obj := ObjectRef{u.Kind, u.Key}
		if live.has(u) {
			left[obj] = append(left[obj], u)
			continue
		}
		// The values of the field that only one side has.
		ours := onlyIn(desired, live, u)
		theirs := onlyIn(live, desired, u)
		if len(theirs) == 0 || len(ours) != len(theirs) || !allUnresolved(desired, u, ours) {
			left[obj] = append(left[obj], u)
			continue
		}
		for _, r := range ours {
			if r.get() == u.ID {
				r.set(theirs[0])
				break
			}
		}
		if theirs[0].target != "" {
			used[ObjectRef{theirs[0].target, theirs[0].get()}] = true
		}
	}
	return left, used
}

// onlyIn returns the references of u's field in a whose value b does not have
// there.
func onlyIn(a, b *Config, u UnresolvedReference) []reference {
	other := map[string]bool{}
	for _, r := range b.references(u.Kind, u.Key) {
		if r.field == u.Field {
			other[r.get()] = true
		}
	}
	var out []reference
	for _, r := range a.references(u.Kind, u.Key) {
		if r.field == u.Field && !other[r.get()] {
			out = append(out, r)
		}
	}
	return out
}

func allUnresolved(c *Config, u UnresolvedReference, refs []reference) bool {
	ids := map[string]bool{}
	for _, o := range c.Unresolved {
		if o.Kind == u.Kind && o.Key == u.Key && o.Field == u.Field {
			ids[o.ID] = true
		}
	}
	for _, r := range refs {
		if !ids[r.get()] {
			return false
		}
	}
	return true
}
