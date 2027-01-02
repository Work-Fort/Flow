// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	armoryv1 "github.com/Work-Fort/Proto/gen/go/workfort/armory/v1"

	"github.com/Work-Fort/Flow/internal/domain"
)

// The contract's cases, with every installation as an import.
func TestMatchAdvisoriesContract(t *testing.T) {
	dir, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/Work-Fort/Proto").Output()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), "contract-tests", "armory_advisories_v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases struct {
		Feeds []struct {
			ID   string
			Body json.RawMessage
		}
		Newer   json.RawMessage `json:"newer_feed"`
		Matches []struct {
			ID, Feed     string
			Installation struct {
				EntryID string   `json:"entry_id"`
				Entry   string   `json:"entry_digest"`
				Content []string `json:"content_digests"`
			}
			// Result is null if it isn't known.
			Result []string
		}
	}
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases.Matches) == 0 {
		t.Fatalf("%d cases, %v", len(cases.Matches), err)
	}
	feeds := map[string]json.RawMessage{"newer": cases.Newer}
	for _, f := range cases.Feeds {
		feeds[f.ID] = f.Body
	}
	for _, c := range cases.Matches {
		feed, err := decodeFeed(feeds[c.Feed])
		if err != nil {
			t.Fatalf("%s: %v", c.ID, err)
		}
		// Each digest of its content on its own: an import has one.
		var got []string
		for _, content := range append([]string{""}, c.Installation.Content...) {
			matched, known := matchAdvisories(feed, &domain.TemplateImport{EntryID: c.Installation.EntryID, EntryDigest: c.Installation.Entry, BundleDigest: content})
			if c.Result == nil && known {
				t.Errorf("%s: known", c.ID)
			}
			for _, m := range matched {
				if !slices.Contains(got, m.GetAdvisoryId()) {
					got = append(got, m.GetAdvisoryId())
				}
			}
		}
		if !slices.Equal(got, c.Result) {
			t.Errorf("%s = %v, want %v", c.ID, got, c.Result)
		}
	}
}

func TestDecodeFeedRefuses(t *testing.T) {
	for _, body := range []string{"", "{}", "<html>", `{"schema_version":2,"advisories":[]}`} {
		if _, err := decodeFeed([]byte(body)); err == nil {
			t.Errorf("%q was taken as a feed", body)
		}
	}
}

// An old cache neither takes an advisory back nor lowers its version.
func TestMergeFeeds(t *testing.T) {
	adv := func(id string, version uint32) *armoryv1.SecurityAdvisory {
		return &armoryv1.SecurityAdvisory{EntryId: "e", AdvisoryId: id, AdvisoryVersion: version}
	}
	last := &armoryv1.AdvisoryFeed{GeneratedAt: "2027-01-02T00:00:00Z", Advisories: []*armoryv1.SecurityAdvisory{adv("b", 3), adv("c", 1)}}
	next := &armoryv1.AdvisoryFeed{GeneratedAt: "2027-01-01T00:00:00Z", Advisories: []*armoryv1.SecurityAdvisory{adv("a", 1), adv("b", 2), adv("c", 2)}}
	got := mergeFeeds(last, next)
	var list []string
	for _, a := range got.Advisories {
		list = append(list, a.AdvisoryId+string(rune('0'+a.AdvisoryVersion)))
	}
	if !slices.Equal(list, []string{"a1", "b3", "c2"}) || got.GeneratedAt != last.GeneratedAt || got.SchemaVersion != 1 {
		t.Errorf("merged = %v, %v", list, got)
	}
	if got := mergeFeeds(nil, next); len(got.Advisories) != 3 {
		t.Errorf("first feed = %v", got)
	}
}

// countingSources counts the refreshes, and fails as long as it is told to.
type countingSources struct {
	calls int
	err   error
}

func (c *countingSources) CatalogSources(context.Context) ([]domain.CatalogSource, error) {
	c.calls++
	return nil, c.err
}

type noImports struct{ domain.Store }

func (noImports) ListTemplateImports(context.Context) ([]*domain.TemplateImport, error) {
	return nil, nil
}

// The loop reads at the start, once an interval, after the computer slept, and sooner
// after a failure.
func TestAdvisoryLoop(t *testing.T) {
	src := &countingSources{}
	now := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	clock, ticks := make(chan time.Time), make(chan time.Time)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		// The clock is asked before and after a refresh, and only before without one.
		TemplateAdvisories{Store: noImports{}, Sources: src}.run(ctx, time.Hour, time.Minute, func() time.Time { return <-clock }, ticks)
	}()
	pass := func(what string, refresh bool) {
		t.Helper()
		before := src.calls
		clock <- now
		if refresh {
			clock <- now
		}
		ticks <- now // taken only once the pass is over
		if got := src.calls - before; got != map[bool]int{true: 1}[refresh] {
			t.Errorf("%s: %d refreshes", what, got)
		}
	}
	step := func(what string, d time.Duration, refresh bool) {
		t.Helper()
		now = now.Add(d)
		pass(what, refresh)
	}
	pass("start", true)
	for range 59 {
		step("within the interval", time.Minute, false)
	}
	step("interval", time.Minute, true)
	step("after it", time.Minute, false)
	step("resume", 20*time.Minute, true)
	step("after the resume", time.Minute, false)
	step("resume with a broken Pylon", 20*time.Minute, func() bool { src.err = errors.New("down"); return true }())
	step("first retry", time.Minute, true)
	step("backing off", time.Minute, false)
	src.err = nil
	step("second retry", time.Minute, true)
	step("after it", time.Minute, false)
	step("clock set back", -48*time.Hour, true)
	cancel()
	select {
	case clock <- now: // the pass that the last tick started
	case <-done:
	}
	<-done
}
