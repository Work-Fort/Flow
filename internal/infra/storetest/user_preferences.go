// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunUserPreferences runs the UserPreferenceStore contract tests.
func RunUserPreferences(t *testing.T, open func(t *testing.T) domain.Store) {
	s, ctx := open(t), context.Background()
	want := func(who string, d *time.Duration) {
		t.Helper()
		p, err := s.GetUserPreferences(ctx, who)
		if err != nil {
			t.Fatal(err)
		}
		if got := p.BadgeDueWithin; (got == nil) != (d == nil) || got != nil && *got != *d {
			t.Fatalf("window of %s = %v, want %v", who, got, d)
		}
	}
	set := func(who string, d *time.Duration) {
		t.Helper()
		if err := s.SetBadgeDueWithin(ctx, who, d); err != nil {
			t.Fatal(err)
		}
	}
	day, zero, long := 24*time.Hour, time.Duration(0), time.Duration(1<<63-2)
	want("kaz", nil)
	set("kaz", nil) // clearing nothing is fine
	want("kaz", nil)
	set("Kaz", &day)
	want("kaz", &day)
	want(" KAZ ", &day)
	want("ann", nil)
	set("ann", &long)
	set("kaz", &zero)
	want("kaz", &zero)
	want("ann", &long)
	set("kaz", nil)
	want("kaz", nil)
	want("ann", &long)

	yes, no := true, false
	mentions := func(who string, want domain.NoticeMentions) {
		t.Helper()
		p, err := s.GetUserPreferences(ctx, who)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(p.NoticeMentions, want) {
			t.Fatalf("notice mentions of %s = %+v, want %+v", who, p.NoticeMentions, want)
		}
	}
	setMentions := func(who string, m domain.NoticeMentions) {
		t.Helper()
		if err := s.SetNoticeMentions(ctx, who, m); err != nil {
			t.Fatal(err)
		}
	}
	mentions("ann", domain.NoticeMentions{})
	setMentions("Ann", domain.NoticeMentions{Comments: &yes, Status: &no})
	setMentions("ann", domain.NoticeMentions{Comments: &no, Reviews: &yes, GateCards: &yes})
	mentions("ANN", domain.NoticeMentions{Comments: &no, Reviews: &yes, Status: &no, GateCards: &yes})
	setMentions("bob", domain.NoticeMentions{Status: &yes}) // a new row
	want("ann", &long)
	want("bob", nil)
	for _, who := range []string{" Ann", "nobody"} {
		if err := s.ClearNoticeMentions(ctx, who); err != nil {
			t.Fatal(err)
		}
	}
	mentions("ann", domain.NoticeMentions{})
	want("ann", &long)
	mentions("bob", domain.NoticeMentions{Status: &yes})

	ui := func(who string, hidden *bool, views, scopes map[string]string) {
		t.Helper()
		p, err := s.GetUserPreferences(ctx, who)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(p.QuickViewDiscussionHidden, hidden) || !maps.Equal(p.WorkspaceViews, views) || !maps.Equal(p.WorkspaceScopes, scopes) {
			t.Fatalf("UI preferences of %s = %v %v %v, want %v %v %v", who, p.QuickViewDiscussionHidden, p.WorkspaceViews, p.WorkspaceScopes, hidden, views, scopes)
		}
	}
	setWorkspace := func(who string, views, scopes map[string]string) {
		t.Helper()
		if err := s.SetWorkspacePreferences(ctx, who, views, scopes); err != nil {
			t.Fatal(err)
		}
	}
	type m = map[string]string
	ui("ann", nil, nil, nil)
	for _, hidden := range []bool{true, false} {
		for _, who := range []string{"Ann", "cem"} { // cem has no row yet
			if err := s.SetQuickViewDiscussionHidden(ctx, who, hidden); err != nil {
				t.Fatal(err)
			}
			ui(who, &hidden, nil, nil)
		}
	}
	want("ann", &long)
	setWorkspace("dee", nil, nil)
	setWorkspace(" Dee", m{"ins_1": "list", "ins_2": "kanban"}, m{"ins_2": "all", "ins_3": "all"})
	ui("dee", nil, m{"ins_1": "list", "ins_2": "kanban"}, m{"ins_2": "all", "ins_3": "all"})
	// Merged by key; an empty value removes the entry, also one that isn't there.
	setWorkspace("dee", m{"ins_1": "kanban", "ins_2": "", "ins_9": ""}, m{"ins_3": ""})
	ui("dee", nil, m{"ins_1": "kanban"}, m{"ins_2": "all"})
	ui("ann", &no, nil, nil)

	full := m{}
	for i := range domain.MaxWorkspacePreferences {
		full[fmt.Sprintf("ins_%04d", i)] = "list"
	}
	setWorkspace("eve", full, nil)
	if err := s.SetWorkspacePreferences(ctx, "eve", m{"ins_0000": "kanban", "one_more": "list"}, nil); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("an entry over the limit: %v, want ErrValidation", err)
	}
	ui("eve", nil, full, nil)
	setWorkspace("eve", m{"ins_0000": "", "one_more": "list"}, m{"one_more": "all"}) // room again
	delete(full, "ins_0000")
	full["one_more"] = "list"
	ui("eve", nil, full, m{"one_more": "all"})
}
