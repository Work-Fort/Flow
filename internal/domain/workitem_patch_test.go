// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestMergeFields(t *testing.T) {
	cases := []struct {
		existing string
		patch    map[string]json.RawMessage
		want     string
	}{
		{`{"a":1,"b":2}`, map[string]json.RawMessage{"a": json.RawMessage(`null`), "c": json.RawMessage(`[1]`)}, `{"b":2,"c":[1]}`},
		{``, map[string]json.RawMessage{"x": json.RawMessage(`"y"`)}, `{"x":"y"}`},
		{`null`, map[string]json.RawMessage{"gone": json.RawMessage(`null`)}, `{}`},
	}
	for _, tc := range cases {
		got, err := MergeFields(json.RawMessage(tc.existing), tc.patch)
		if err != nil || string(got) != tc.want {
			t.Errorf("MergeFields(%s) = %s, %v; want %s", tc.existing, got, err, tc.want)
		}
	}
	if _, err := MergeFields(json.RawMessage(`[1]`), nil); !errors.Is(err, ErrValidation) {
		t.Errorf("non-object existing err = %v", err)
	}
}

func TestWorkItemPatchValidate(t *testing.T) {
	s := func(v string) *string { return &v }
	p := func(v Priority) *Priority { return &v }
	bad := []WorkItemPatch{
		{Title: s("")},
		{Title: s(" \t")},
		{Priority: p("urgent")},
		{Fields: json.RawMessage(`{}`), FieldsPatch: map[string]json.RawMessage{}},
	}
	for _, b := range bad {
		if err := b.Validate(); !errors.Is(err, ErrValidation) {
			t.Errorf("Validate(%+v) = %v, want ErrValidation", b, err)
		}
	}
	ok := WorkItemPatch{Title: s("x"), Description: s(""), Priority: p(PriorityLow)}
	if err := ok.Validate(); err != nil {
		t.Errorf("Validate(ok) = %v", err)
	}
}

func TestIsJSONObject(t *testing.T) {
	for in, want := range map[string]bool{`{}`: true, ` {"a":1} `: true, `[]`: false, `"s"`: false, `1`: false, `true`: false, `null`: false, `{`: false} {
		if got := IsJSONObject(json.RawMessage(in)); got != want {
			t.Errorf("IsJSONObject(%q) = %v", in, got)
		}
	}
}

func TestNextUpdatedAtMonotonic(t *testing.T) {
	future := time.Now().Add(time.Hour)
	if got := NextUpdatedAt(future); !got.After(future.Truncate(TimestampPrecision)) {
		t.Errorf("NextUpdatedAt(future) = %v, want > %v", got, future)
	}
	if !SameTimestamp(time.Unix(0, 1500), time.Unix(0, 1999)) {
		t.Error("SameTimestamp should ignore sub-microsecond differences")
	}
}
