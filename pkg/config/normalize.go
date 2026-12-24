// SPDX-License-Identifier: Apache-2.0
package config

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// defaultHookEvent is the event Flow gives a hook that names none.
const defaultHookEvent = "on_transition"

// defaultInstanceStatus is the status Flow gives a new instance; a declared
// instance without a status has it.
const defaultInstanceStatus = "active"

// Normalize puts c into its canonical form in place: every list sorted by
// its identity, empty lists and maps dropped, defaults made implicit, and
// opaque JSON values (ui_config, adapter configs) turned into plain JSON
// values. Load and Export return normalized configs; Plan normalizes copies
// of its inputs. It fails only on an opaque value that is not JSON.
func Normalize(c *Config) error {
	if c == nil {
		return nil
	}
	var err error
	slices.SortStableFunc(c.Projects, func(a, b Project) int { return cmp.Compare(a.Key, b.Key) })
	c.Projects = emptyNil(c.Projects)

	for i := range c.Vocabularies {
		v := &c.Vocabularies[i]
		for j := range v.Events {
			v.Events[j].MetadataKeys = sortedStrings(v.Events[j].MetadataKeys)
		}
		slices.SortStableFunc(v.Events, func(a, b VocabularyEvent) int { return cmp.Compare(a.EventType, b.EventType) })
		v.Events = emptyNil(v.Events)
	}
	slices.SortStableFunc(c.Vocabularies, func(a, b Vocabulary) int { return cmp.Compare(a.Key, b.Key) })
	c.Vocabularies = emptyNil(c.Vocabularies)

	for i := range c.Templates {
		t := &c.Templates[i]
		if t.UIConfig, err = normalizeJSON(t.UIConfig); err != nil {
			return fmt.Errorf("template %q: ui_config: %w", t.Key, err)
		}
		slices.SortStableFunc(t.Steps, func(a, b Step) int {
			return cmp.Or(cmp.Compare(a.Position, b.Position), cmp.Compare(a.Key, b.Key))
		})
		t.Steps = emptyNil(t.Steps)
		slices.SortStableFunc(t.Transitions, func(a, b Transition) int { return cmp.Compare(a.Key, b.Key) })
		t.Transitions = emptyNil(t.Transitions)
		for j := range t.IntegrationHooks {
			h := &t.IntegrationHooks[j]
			if h.Event == "" {
				h.Event = defaultHookEvent
			}
			if h.Config, err = normalizeJSON(h.Config); err != nil {
				return fmt.Errorf("template %q: integration_hooks[%d].config: %w", t.Key, j, err)
			}
		}
		slices.SortStableFunc(t.IntegrationHooks, func(a, b IntegrationHook) int {
			return cmp.Compare(hookIdentity(a)+"\x00"+jsonString(a.Config), hookIdentity(b)+"\x00"+jsonString(b.Config))
		})
		t.IntegrationHooks = emptyNil(t.IntegrationHooks)
	}
	slices.SortStableFunc(c.Templates, func(a, b Template) int { return cmp.Compare(a.Key, b.Key) })
	c.Templates = emptyNil(c.Templates)

	for i := range c.Instances {
		in := &c.Instances[i]
		if in.Status == defaultInstanceStatus {
			in.Status = ""
		}
		if in.UIConfig, err = normalizeJSON(in.UIConfig); err != nil {
			return fmt.Errorf("instance %q: ui_config: %w", in.Key, err)
		}
		for j := range in.IntegrationConfigs {
			if in.IntegrationConfigs[j].Config, err = normalizeJSON(in.IntegrationConfigs[j].Config); err != nil {
				return fmt.Errorf("instance %q: integration_configs[%d].config: %w", in.Key, j, err)
			}
		}
		slices.SortStableFunc(in.IntegrationConfigs, func(a, b IntegrationConfig) int {
			return cmp.Or(cmp.Compare(a.AdapterType, b.AdapterType), cmp.Compare(jsonString(a.Config), jsonString(b.Config)))
		})
		in.IntegrationConfigs = emptyNil(in.IntegrationConfigs)
		in.Lead = strings.TrimSpace(in.Lead)
		in.AcceptsItemsFrom = sortedStrings(in.AcceptsItemsFrom)
		for j := range in.Rules {
			normalizeRule(&in.Rules[j])
		}
		slices.SortStableFunc(in.Rules, func(a, b Rule) int { return cmp.Compare(a.Key, b.Key) })
		in.Rules = emptyNil(in.Rules)
	}
	slices.SortStableFunc(c.Instances, func(a, b Instance) int { return cmp.Compare(a.Key, b.Key) })
	c.Instances = emptyNil(c.Instances)

	slices.SortStableFunc(c.Skipped, func(a, b SkippedObject) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Key, b.Key))
	})
	c.Skipped = emptyNil(c.Skipped)
	slices.SortStableFunc(c.Unresolved, func(a, b UnresolvedReference) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Key, b.Key), cmp.Compare(a.Field, b.Field), cmp.Compare(a.ID, b.ID))
	})
	c.Unresolved = emptyNil(c.Unresolved)

	if p := c.Policy; p != nil {
		groups := make(map[string][]string, len(p.Groups))
		for name, members := range p.Groups {
			groups[name] = sortedStrings(members)
			if groups[name] == nil {
				groups[name] = []string{}
			}
		}
		p.Groups = groups
		if len(p.Groups) == 0 {
			p.Groups = nil
		}
		for i := range p.Rules {
			p.Rules[i].Instances = emptyNil(sortedStrings(p.Rules[i].Instances))
			p.Rules[i].Principals = sortedStrings(p.Rules[i].Principals)
			p.Rules[i].Capabilities = sortedStrings(p.Rules[i].Capabilities)
		}
		slices.SortStableFunc(p.Rules, func(a, b PolicyRule) int {
			return cmp.Or(cmp.Compare(a.ID, b.ID), cmp.Compare(ruleSignature(a), ruleSignature(b)))
		})
		p.Rules = emptyNil(p.Rules)
	}
	return nil
}

// normalizeRule drops a rule's empty maps, so declared and exported rules
// compare equal. Actions keep their order: it is the order they run in.
func normalizeRule(r *Rule) {
	if len(r.Vars) == 0 {
		r.Vars = nil
	}
	for i := range r.Do {
		a := &r.Do[i]
		if a.CreateItem != nil && len(a.CreateItem.Fields) == 0 {
			a.CreateItem.Fields = nil
		}
		if a.CreateItem != nil && a.CreateItem.Priority == "normal" {
			a.CreateItem.Priority = ""
		}
	}
}

// Clone returns a deep copy of c.
func (c *Config) Clone() *Config {
	if c == nil {
		return nil
	}
	data, err := json.Marshal(c)
	if err != nil {
		// Unreachable for a normalized config; fall back to a shallow copy.
		cp := *c
		return &cp
	}
	var out Config
	_ = json.Unmarshal(data, &out)
	return &out
}

// hookIdentity is the identity of an integration hook within its template.
func hookIdentity(h IntegrationHook) string {
	return strings.Join([]string{h.Transition, h.Event, h.AdapterType, h.Action}, "/")
}

// ruleSignature is a policy rule's content without its ID.
func ruleSignature(r PolicyRule) string {
	r.ID = ""
	r.Instances = emptyNil(sortedStrings(r.Instances))
	r.Principals = sortedStrings(r.Principals)
	r.Capabilities = sortedStrings(r.Capabilities)
	return jsonString(r)
}

// normalizeJSON turns an opaque value into plain JSON values (maps,
// []any, float64, string, bool, nil), so values read from YAML, JSON and
// the API compare equal.
func normalizeJSON(v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	if raw, ok := v.(json.RawMessage); ok {
		raw = bytes.TrimSpace(raw)
		if len(raw) == 0 || string(raw) == "null" {
			return nil, nil
		}
		var out any
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, err
		}
		return out, nil
	}
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func jsonString(v any) string {
	data, _ := json.Marshal(v)
	return string(data)
}

func sortedStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := slices.Clone(in)
	slices.Sort(out)
	return out
}

func emptyNil[T any](in []T) []T {
	if len(in) == 0 {
		return nil
	}
	return in
}

func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}
