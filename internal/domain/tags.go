// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// MaxTags is how many tags a work item may have.
const MaxTags = 10

var tagPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// NormalizeTags trims and lowercases tags, and returns them sorted and without
// duplicates. It fails with ErrValidation, naming the tag, when one is not a
// valid tag. It does not check MaxTags.
func NormalizeTags(tags []string) ([]string, error) {
	out := make([]string, 0, len(tags))
	for _, raw := range tags {
		tag := strings.ToLower(strings.TrimSpace(raw))
		if !tagPattern.MatchString(tag) {
			return nil, fmt.Errorf("%w: tag %q must be 1 to 32 letters, digits or hyphens, and must not start with a hyphen", ErrValidation, raw)
		}
		out = append(out, tag)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// CheckedTags is NormalizeTags for the tags an item gets: it also refuses more
// than MaxTags.
func CheckedTags(tags []string) ([]string, error) {
	out, err := NormalizeTags(tags)
	if err != nil {
		return nil, err
	}
	if len(out) > MaxTags {
		return nil, fmt.Errorf("%w: a work item has at most %d tags, not %d", ErrValidation, MaxTags, len(out))
	}
	return out, nil
}

// changesTags reports whether p sets, adds or removes tags.
func (p *WorkItemPatch) changesTags() bool {
	return p.Tags != nil || len(p.AddTags) > 0 || len(p.RemoveTags) > 0
}

// tagsOver returns the tags p leaves an item that has the tags current.
func (p *WorkItemPatch) tagsOver(current []string) ([]string, error) {
	if p.Tags != nil {
		return CheckedTags(*p.Tags)
	}
	add, err := NormalizeTags(p.AddTags)
	if err != nil {
		return nil, err
	}
	remove, err := NormalizeTags(p.RemoveTags)
	if err != nil {
		return nil, err
	}
	kept := slices.DeleteFunc(slices.Clone(current), func(t string) bool { return slices.Contains(remove, t) })
	return CheckedTags(append(kept, add...))
}

func (p *WorkItemPatch) validateTags() error {
	if p.Tags != nil && (len(p.AddTags) > 0 || len(p.RemoveTags) > 0) {
		return fmt.Errorf("%w: tags replaces all tags; it can't be combined with add_tags or remove_tags", ErrValidation)
	}
	add, err := NormalizeTags(p.AddTags)
	if err != nil {
		return err
	}
	remove, err := NormalizeTags(p.RemoveTags)
	if err != nil {
		return err
	}
	for _, tag := range add {
		if slices.Contains(remove, tag) {
			return fmt.Errorf("%w: tag %q is both added and removed", ErrValidation, tag)
		}
	}
	if p.Tags != nil {
		_, err = CheckedTags(*p.Tags)
	}
	return err
}

// TagCount is how many work items have a tag.
type TagCount struct {
	Tag   string `json:"tag"`
	Count int    `json:"count"`
}

// WorkItemChange is what an edit changed on a work item. It names fields but
// holds no values other than tags.
type WorkItemChange struct {
	// Changed names the changed properties, such as title or tags.
	Changed []string
	// Fields names the changed keys of the item's fields.
	Fields      []string
	TagsAdded   []string
	TagsRemoved []string
}

// Empty reports whether the edit changed nothing.
func (c WorkItemChange) Empty() bool { return len(c.Changed) == 0 }

// ChangeBetween returns what p changed, given the item before and after it.
// Properties p does not set are left out, as another writer changed them.
func (p *WorkItemPatch) ChangeBetween(before, after *WorkItem) WorkItemChange {
	var c WorkItemChange
	add := func(name string, set, differs bool) {
		if set && differs {
			c.Changed = append(c.Changed, name)
		}
	}
	add("title", p.Title != nil, before.Title != after.Title)
	add("description", p.Description != nil, before.Description != after.Description)
	add("assigned_agent_id", p.AssignedAgentID != nil, before.AssignedAgentID != after.AssignedAgentID)
	add("priority", p.Priority != nil, before.Priority != after.Priority)
	if p.Fields != nil || p.FieldsPatch != nil {
		c.Fields = changedKeys(before.Fields, after.Fields)
		if p.Fields == nil {
			c.Fields = slices.DeleteFunc(c.Fields, func(k string) bool { _, ok := p.FieldsPatch[k]; return !ok })
		}
		add("fields", true, len(c.Fields) > 0)
	}
	if p.changesTags() {
		c.TagsAdded, c.TagsRemoved = missingFrom(before.Tags, after.Tags), missingFrom(after.Tags, before.Tags)
		add("tags", true, len(c.TagsAdded)+len(c.TagsRemoved) > 0)
	}
	placed := !p.Placement.Empty()
	add("milestone_id", placed, before.MilestoneID != after.MilestoneID)
	add("bucket", placed, before.Bucket != after.Bucket)
	add("rank", placed, before.Rank != after.Rank)
	blockers := func(w *WorkItem) []string {
		var ids []string
		for _, l := range w.ExternalLinks {
			if l.Adapter == RuleLinkAdapter && l.ServiceType == LinkTypeBlockedBy {
				ids = append(ids, l.ExternalID)
			}
		}
		return ids
	}
	was, is := blockers(before), blockers(after)
	add("depends_on", len(p.DependsOn)+len(p.RemoveDependsOn) > 0, len(missingFrom(was, is))+len(missingFrom(is, was)) > 0)
	return c
}

// missingFrom returns the values of list that are not in from.
func missingFrom(from, list []string) []string {
	var out []string
	for _, v := range list {
		if !slices.Contains(from, v) {
			out = append(out, v)
		}
	}
	return out
}

// changedKeys returns the sorted keys whose values differ between two JSON
// objects.
func changedKeys(before, after json.RawMessage) []string {
	var a, b map[string]any
	_ = json.Unmarshal(before, &a)
	_ = json.Unmarshal(after, &b)
	same := func(k string) bool {
		x, inA := a[k]
		y, inB := b[k]
		xs, _ := json.Marshal(x)
		ys, _ := json.Marshal(y)
		return inA == inB && string(xs) == string(ys)
	}
	var out []string
	for k := range a {
		if !same(k) {
			out = append(out, k)
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}
