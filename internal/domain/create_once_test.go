// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestValidateIdempotencyKey(t *testing.T) {
	for _, ok := range []string{"a", "call 4711/é-日本", strings.Repeat("k", 128), strings.Repeat("é", 64)} {
		if err := ValidateIdempotencyKey(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{strings.Repeat("k", 129), strings.Repeat("é", 65), "a\nb", "a\x00", "\x7f", "a\u0085", "\xff"} {
		if err := ValidateIdempotencyKey(bad); !errors.Is(err, ErrValidation) {
			t.Errorf("%q: %v, want ErrValidation", bad, err)
		}
	}
}

func TestNewWorkItemRequestHash(t *testing.T) {
	hash := func(r NewWorkItemRequest) string {
		t.Helper()
		h, err := r.Hash()
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	// Stored hashes must keep matching: don't update this one, see Hash.
	if got, want := hash(NewWorkItemRequest{Title: "t"}), "77af7ce0e9f611407704041b01fb6d974f2b552a74a70ddc42539074ece9ed96"; got != want {
		t.Errorf("hash of a minimal request = %s, want %s", got, want)
	}

	rank := int64(7)
	base := func() NewWorkItemRequest {
		return NewWorkItemRequest{
			Title: "t", Description: "d", AssignedAgentID: "a", Priority: PriorityNormal, Fields: json.RawMessage(`{"a":1,"b":{"c":2,"d":[1,2]}}`),
			MilestoneID: "m", Bucket: BucketBacklog, Tags: []string{"docs", "ga"}, DependsOn: []string{"wi_1", "wi_2"},
		}
	}
	want := hash(base())
	same := map[string]func(*NewWorkItemRequest){
		"defaults":         func(r *NewWorkItemRequest) { r.Priority, r.Bucket = "", "" },
		"field order":      func(r *NewWorkItemRequest) { r.Fields = json.RawMessage(` {"b": {"d":[1,2], "c":2}, "a":1} `) },
		"tag order":        func(r *NewWorkItemRequest) { r.Tags = []string{"GA", "docs", "ga"} },
		"dependency order": func(r *NewWorkItemRequest) { r.DependsOn = []string{"wi_2,wi_1"} },
		"depends_on in fields": func(r *NewWorkItemRequest) {
			r.Fields, r.DependsOn = json.RawMessage(`{"a":1,"b":{"c":2,"d":[1,2]},"depends_on":["wi_2"]}`), []string{"wi_1"}
		},
	}
	for name, change := range same {
		r := base()
		if change(&r); hash(r) != want {
			t.Errorf("%s: another hash", name)
		}
	}
	other := map[string]func(*NewWorkItemRequest){
		"title":       func(r *NewWorkItemRequest) { r.Title = "T" },
		"description": func(r *NewWorkItemRequest) { r.Description = "" },
		"assignee":    func(r *NewWorkItemRequest) { r.AssignedAgentID = "b" },
		"priority":    func(r *NewWorkItemRequest) { r.Priority = PriorityHigh },
		"fields":      func(r *NewWorkItemRequest) { r.Fields = json.RawMessage(`{"a":1,"b":{"c":2,"d":[2,1]}}`) },
		"milestone":   func(r *NewWorkItemRequest) { r.MilestoneID = "" },
		"bucket":      func(r *NewWorkItemRequest) { r.Bucket = BucketIcebox },
		"rank":        func(r *NewWorkItemRequest) { r.Rank = &rank },
		"before":      func(r *NewWorkItemRequest) { r.BeforeItemID = "wi_9" },
		"after":       func(r *NewWorkItemRequest) { r.AfterItemID = "wi_9" },
		"tags":        func(r *NewWorkItemRequest) { r.Tags = []string{"docs"} },
		"depends_on":  func(r *NewWorkItemRequest) { r.DependsOn = nil },
	}
	seen := map[string]string{want: "base"}
	for name, change := range other {
		r := base()
		change(&r)
		h := hash(r)
		if was, ok := seen[h]; ok {
			t.Errorf("%s: same hash as %s", name, was)
		}
		seen[h] = name
	}

	// Large numbers are not rounded.
	a, b := NewWorkItemRequest{Fields: json.RawMessage(`{"n":9007199254740992}`)}, NewWorkItemRequest{Fields: json.RawMessage(`{"n":9007199254740993}`)}
	if hash(a) == hash(b) {
		t.Error("two large numbers have the same hash")
	}
	for _, none := range []string{"", "null", "{}"} {
		if hash(NewWorkItemRequest{Fields: json.RawMessage(none)}) != hash(NewWorkItemRequest{}) {
			t.Errorf("fields %q are not no fields", none)
		}
	}
	if _, err := (NewWorkItemRequest{Tags: []string{"a b"}}).Hash(); !errors.Is(err, ErrValidation) {
		t.Errorf("bad tag: %v", err)
	}
}
