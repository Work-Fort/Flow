// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// DependsOnField is the fields key people take for a dependency. Flow keeps
// dependencies as blocked_by links, never under this key.
const DependsOnField = "depends_on"

// ParseDependsOn reads work item IDs from JSON: an array of strings, or one
// string with IDs separated by commas or spaces. null gives none.
func ParseDependsOn(raw json.RawMessage) ([]string, error) {
	if len(raw) == 0 || IsJSONNull(raw) {
		return nil, nil
	}
	var list []string
	if json.Unmarshal(raw, &list) != nil {
		var one string
		if json.Unmarshal(raw, &one) != nil {
			return nil, fmt.Errorf("%w: depends_on must be a list of work item IDs", ErrValidation)
		}
		list = []string{one}
	}
	return SplitItemIDs(list), nil
}

// SplitItemIDs splits each entry at commas and spaces and drops empty and
// repeated IDs.
func SplitItemIDs(entries []string) []string {
	var ids []string
	for _, e := range entries {
		for _, id := range strings.FieldsFunc(e, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' }) {
			if !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

// TakeDependsOn removes the depends_on key from a fields object and returns
// the IDs it named. Fields without the key, or that are not an object, are
// returned as they are.
func TakeDependsOn(fields json.RawMessage) (rest json.RawMessage, ids []string, err error) {
	var m map[string]json.RawMessage
	if json.Unmarshal(fields, &m) != nil {
		return fields, nil, nil
	}
	raw, ok := m[DependsOnField]
	if !ok {
		return fields, nil, nil
	}
	if ids, err = ParseDependsOn(raw); err != nil {
		return nil, nil, err
	}
	delete(m, DependsOnField)
	if rest, err = json.Marshal(m); err != nil {
		return nil, nil, err
	}
	return rest, ids, nil
}

// DependencyLink is the link that makes an item wait for another one.
func DependencyLink(itemID, dependsOn string) ExternalLink {
	return ExternalLink{WorkItemID: itemID, Adapter: RuleLinkAdapter, ServiceType: LinkTypeBlockedBy, ExternalID: dependsOn}
}
