// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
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
}
