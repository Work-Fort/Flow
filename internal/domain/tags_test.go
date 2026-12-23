// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestNormalizeTags(t *testing.T) {
	got, err := NormalizeTags([]string{" ACP ", "docs", "acp", "1-a", strings.Repeat("a", 32)})
	if want := []string{"1-a", strings.Repeat("a", 32), "acp", "docs"}; err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, %v, want %v", got, err, want)
	}
	for _, bad := range []string{"", "-a", "a_b", "a b", "a%", `a"`, "é", strings.Repeat("a", 33)} {
		if _, err := NormalizeTags([]string{"ok", bad}); !errors.Is(err, ErrValidation) || !strings.Contains(err.Error(), "tag ") {
			t.Errorf("%q: err = %v", bad, err)
		}
	}
}

func TestPatchTags(t *testing.T) {
	ten := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"}
	for name, tc := range map[string]struct {
		have  []string
		patch WorkItemPatch
		want  []string
		fails string
	}{
		"add and remove":     {[]string{"bug", "docs"}, WorkItemPatch{AddTags: []string{"GA", "bug"}, RemoveTags: []string{"docs", "none"}}, []string{"bug", "ga"}, ""},
		"replace":            {[]string{"bug"}, WorkItemPatch{Tags: &[]string{"docs"}}, []string{"docs"}, ""},
		"clear":              {[]string{"bug"}, WorkItemPatch{Tags: &[]string{}}, []string{}, ""},
		"untouched":          {[]string{"bug"}, WorkItemPatch{}, []string{"bug"}, ""},
		"swap at the limit":  {ten, WorkItemPatch{AddTags: []string{"k"}, RemoveTags: []string{"a"}}, append(append([]string{}, ten[1:]...), "k"), ""},
		"too many":           {ten, WorkItemPatch{AddTags: []string{"k"}}, nil, "at most 10"},
		"too many at once":   {nil, WorkItemPatch{Tags: ptrTo(append([]string{"k"}, ten...))}, nil, "at most 10"},
		"replace and add":    {nil, WorkItemPatch{Tags: &[]string{}, AddTags: []string{"a"}}, nil, "can't be combined"},
		"added and removed":  {nil, WorkItemPatch{AddTags: []string{"a"}, RemoveTags: []string{"A"}}, nil, `"a" is both`},
		"bad tag is refused": {nil, WorkItemPatch{AddTags: []string{"a.b"}}, nil, `"a.b"`},
	} {
		w := &WorkItem{Tags: tc.have}
		err := tc.patch.Apply(w)
		if tc.fails != "" {
			if !errors.Is(err, ErrValidation) || !strings.Contains(err.Error(), tc.fails) {
				t.Errorf("%s: err = %v", name, err)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(w.Tags, tc.want) {
			t.Errorf("%s: tags = %v, %v, want %v", name, w.Tags, err, tc.want)
		}
	}
}

func ptrTo[T any](v T) *T { return &v }

func TestChangeBetween(t *testing.T) {
	before := &WorkItem{Title: "a", Priority: PriorityLow, Tags: []string{"bug"}, Fields: json.RawMessage(`{"x":1,"y":2,"other":1}`)}
	after := &WorkItem{Title: "b", Priority: PriorityHigh, Tags: []string{"docs"}, Fields: json.RawMessage(`{"x":1,"z":3,"other":2}`)}
	p := &WorkItemPatch{
		Title: ptrTo("b"), Description: ptrTo(""), AddTags: []string{"docs"}, RemoveTags: []string{"bug"},
		FieldsPatch: map[string]json.RawMessage{"x": nil, "y": nil, "z": nil},
	}
	// The priority and fields.other were changed by someone else.
	want := WorkItemChange{Changed: []string{"title", "fields", "tags"}, Fields: []string{"y", "z"}, TagsAdded: []string{"docs"}, TagsRemoved: []string{"bug"}}
	if got := p.ChangeBetween(before, after); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if got := p.ChangeBetween(before, before); !got.Empty() {
		t.Errorf("no change = %+v", got)
	}
}
