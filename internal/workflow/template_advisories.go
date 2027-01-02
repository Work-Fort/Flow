// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	armoryv1 "github.com/Work-Fort/Proto/gen/go/workfort/armory/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/liveness"
	"github.com/Work-Fort/Flow/internal/workflow/bundle"
)

const (
	// DefaultAdvisoryInterval is how often the advisories of the approved catalogs are
	// read.
	DefaultAdvisoryInterval = time.Hour
	// advisoryTick is how often the loop looks whether it is time. It is short, as the
	// timers of a computer that sleeps stand still.
	advisoryTick = time.Minute
	// advisoryFeedMaxAge is how long a feed that couldn't be read again still shows
	// that a template isn't in it.
	advisoryFeedMaxAge = 7 * 24 * time.Hour
)

// Reasons why Flow can't say whether an advisory affects a template.
const (
	AdvisoryProvenanceUnknown = "provenance_unknown"
	AdvisoriesUnavailable     = "advisories_unavailable"
)

// AdvisoryUnknown says that Flow doesn't know whether a template is affected, which
// never means that it isn't.
type AdvisoryUnknown struct{ Code, Detail string }

func (e *AdvisoryUnknown) Error() string { return e.Code + ": " + e.Detail }

// TemplateAdvisories compares the published advisories of the approved catalogs with
// where the templates came from. It does so here: no catalog learns what is imported.
type TemplateAdvisories struct {
	Store domain.Store
	// Sources and Catalog are as in TemplateImporter; nil without Pylon.
	Sources domain.CatalogSources
	Catalog domain.WorkflowCatalog
	Loops   *liveness.Loops
}

// Run reads the advisories at once, every interval and after the computer slept, until
// ctx ends; 0 turns it off. After a failure it tries again sooner.
func (a TemplateAdvisories) Run(ctx context.Context, interval time.Duration) {
	if a.Sources == nil || a.Catalog == nil {
		interval = 0
	}
	a.Loops.Add(liveness.Advisories, interval, 10*time.Minute)
	if interval <= 0 {
		return
	}
	tick := min(interval, advisoryTick)
	ticker := time.NewTicker(tick)
	defer ticker.Stop()
	a.run(ctx, interval, tick, time.Now, ticker.C)
}

func (a TemplateAdvisories) run(ctx context.Context, interval, tick time.Duration, clock func() time.Time, ticks <-chan time.Time) {
	// Without the monotonic reading, which doesn't count the time asleep.
	now := func() time.Time { return clock().Round(0) }
	var due, looked time.Time
	retry := tick
	for {
		t := now()
		slept := t.Sub(looked) > max(2*tick, time.Minute)
		if slept || !t.Before(due) || due.Sub(t) > interval { // the last one: the clock was set back
			wait := interval
			if err := a.Refresh(ctx); err != nil {
				if ctx.Err() != nil {
					return
				}
				wait, retry = min(retry, interval), min(2*retry, interval)
				log.Warn("security advisories of catalogs not read; keeping what they last said", "err", err, "retry_in", wait)
			} else {
				retry = tick
			}
			t = now()
			due = t.Add(wait)
		}
		looked = t
		a.Loops.Beat(liveness.Advisories)
		select {
		case <-ctx.Done():
			return
		case <-ticks:
		}
	}
}

// Refresh reads the feed of every approved catalog, whether or not anything was imported
// from it, and reports what affects a template. A feed that can't be read stays as it was.
func (a TemplateAdvisories) Refresh(ctx context.Context) error {
	sources, err := a.Sources.CatalogSources(ctx)
	errs := []error{err}
	for _, src := range sources {
		if err := a.read(ctx, src); err != nil {
			errs = append(errs, fmt.Errorf("catalog %q: %w", src.ID, err))
		}
	}
	return errors.Join(append(errs, a.report(ctx))...)
}

func (a TemplateAdvisories) read(ctx context.Context, src domain.CatalogSource) error {
	stored, last, err := a.stored(ctx, src.ID)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return err
	}
	etag := ""
	if stored != nil && stored.URL == src.URL {
		etag = stored.ETag
	}
	body, newETag, err := a.Catalog.Advisories(ctx, src.URL, etag)
	if err != nil {
		return err
	}
	next := &domain.AdvisoryFeed{SourceID: src.ID, URL: src.URL, ETag: newETag, CheckedAt: time.Now().UTC().Truncate(time.Microsecond)}
	if body == nil && stored != nil {
		next.Feed = stored.Feed
		return a.Store.SaveAdvisoryFeed(ctx, next)
	}
	feed, err := decodeFeed(body)
	if err != nil {
		return err
	}
	if next.Feed, err = wire.Marshal(mergeFeeds(last, feed)); err != nil {
		return err
	}
	return a.Store.SaveAdvisoryFeed(ctx, next)
}

// stored returns the last feed of a catalog.
func (a TemplateAdvisories) stored(ctx context.Context, sourceID string) (*domain.AdvisoryFeed, *armoryv1.AdvisoryFeed, error) {
	f, err := a.Store.GetAdvisoryFeed(ctx, sourceID)
	if err != nil {
		return nil, nil, err
	}
	feed, err := decodeFeed(f.Feed)
	return f, feed, err
}

func decodeFeed(raw []byte) (*armoryv1.AdvisoryFeed, error) {
	var feed armoryv1.AdvisoryFeed
	if err := wire.Unmarshal(raw, &feed); err != nil {
		return nil, fmt.Errorf("the advisories can't be read: %w", err)
	}
	if v := feed.GetSchemaVersion(); v != 1 {
		return nil, fmt.Errorf("the advisories have the unknown schema version %d", v)
	}
	return &feed, nil
}

// mergeFeeds returns next with what last has beyond it: a catalog never takes an advisory
// back or lowers its version, so next can be from an old cache. last can be nil.
func mergeFeeds(last, next *armoryv1.AdvisoryFeed) *armoryv1.AdvisoryFeed {
	type key struct {
		kind            armoryv1.CatalogEntryKind
		entry, advisory string
	}
	merged := map[key]*armoryv1.SecurityAdvisory{}
	for _, adv := range slices.Concat(last.GetAdvisories(), next.GetAdvisories()) {
		k := key{adv.GetEntryKind(), adv.GetEntryId(), adv.GetAdvisoryId()}
		if old := merged[k]; old == nil || adv.GetAdvisoryVersion() >= old.GetAdvisoryVersion() {
			merged[k] = adv
		}
	}
	return &armoryv1.AdvisoryFeed{
		SchemaVersion: 1,
		// Both are UTC in whole seconds, so their text has their order.
		GeneratedAt: max(last.GetGeneratedAt(), next.GetGeneratedAt()),
		Advisories: slices.SortedFunc(maps.Values(merged), func(x, y *armoryv1.SecurityAdvisory) int {
			return cmp.Or(cmp.Compare(x.GetEntryKind(), y.GetEntryKind()), strings.Compare(x.GetEntryId(), y.GetEntryId()), strings.Compare(x.GetAdvisoryId(), y.GetAdvisoryId()))
		}),
	}
}

// matchAdvisories returns the advisories in feed that affect what imp names, each ID once.
// known is whether the digests of imp are, so that no match means no known problem.
func matchAdvisories(feed *armoryv1.AdvisoryFeed, imp *domain.TemplateImport) (matched []*armoryv1.SecurityAdvisory, known bool) {
	has := func(list []string, digest string) bool {
		return bundle.ValidDigest(digest) && slices.Contains(list, digest)
	}
	for _, adv := range feed.GetAdvisories() {
		if adv.GetStatus() == armoryv1.AdvisoryStatus_ADVISORY_STATUS_WITHDRAWN ||
			!has(adv.GetAffectedEntryDigests(), imp.EntryDigest) && !has(adv.GetAffectedContentDigests(), imp.BundleDigest) {
			continue
		}
		// Another entry with the same content can have the same problem.
		i := slices.IndexFunc(matched, func(m *armoryv1.SecurityAdvisory) bool { return m.GetAdvisoryId() == adv.GetAdvisoryId() })
		if i < 0 {
			matched = append(matched, adv)
		} else if aboutEntry(adv, imp) {
			matched[i] = adv
		}
	}
	return matched, bundle.ValidDigest(imp.EntryDigest) && bundle.ValidDigest(imp.BundleDigest)
}

func aboutEntry(adv *armoryv1.SecurityAdvisory, imp *domain.TemplateImport) bool {
	return adv.GetEntryKind() == armoryv1.CatalogEntryKind_CATALOG_ENTRY_KIND_WORKFLOW && adv.GetEntryId() == imp.EntryID
}

// report writes an audit event for each advisory that affects a template, once.
func (a TemplateAdvisories) report(ctx context.Context) error {
	imports, err := a.Store.ListTemplateImports(ctx)
	if err != nil {
		return err
	}
	feeds := map[string]*armoryv1.AdvisoryFeed{}
	var errs []error
	for _, imp := range imports {
		feed, ok := feeds[imp.SourceID]
		if !ok {
			if _, feed, err = a.stored(ctx, imp.SourceID); err != nil && !errors.Is(err, domain.ErrNotFound) {
				errs = append(errs, err)
			}
			feeds[imp.SourceID] = feed
		}
		matched, _ := matchAdvisories(feed, imp)
		for _, adv := range matched {
			payload, err := json.Marshal(map[string]any{
				"template_id": imp.TemplateID, "source_id": imp.SourceID, "entry_id": imp.EntryID, "entry_version": imp.EntryVersion, "entry_digest": imp.EntryDigest,
				"advisory_id": adv.GetAdvisoryId(), "advisory_version": adv.GetAdvisoryVersion(), "status": adv.GetStatus().String(),
				"severity": adv.GetSeverity().String(), "fixed_version": adv.GetFixedVersion(),
			})
			if err != nil {
				return err
			}
			first, err := a.Store.ReportTemplateAdvisory(ctx, imp.TemplateID, adv.GetAdvisoryId(), &domain.AuditEvent{Type: domain.AuditEventTemplateAdvisory, Payload: payload})
			if err != nil {
				errs = append(errs, err)
			} else if first {
				log.Warn("a security advisory affects an imported template", "template", imp.TemplateID, "entry", imp.EntryID, "version", imp.EntryVersion,
					"advisory", adv.GetAdvisoryId(), "severity", adv.GetSeverity())
			}
		}
	}
	return errors.Join(errs...)
}

// Of returns the advisories that affect the template, as a feed with only those. It reads
// what Flow stored and asks no catalog. An *AdvisoryUnknown says that Flow can't tell.
func (a TemplateAdvisories) Of(ctx context.Context, templateID string) (*armoryv1.AdvisoryFeed, error) {
	imp, err := a.Store.GetTemplateImport(ctx, templateID)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, &AdvisoryUnknown{AdvisoryProvenanceUnknown, "Flow doesn't know which published workflow the template is from, if any"}
	}
	if err != nil {
		return nil, err
	}
	stored, feed, err := a.stored(ctx, imp.SourceID)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return nil, err
	}
	matched, known := matchAdvisories(feed, imp)
	switch {
	case len(matched) > 0:
	case !known:
		detail := "Flow doesn't know the digests of the published workflow that the template is from"
		var ids []string
		for _, adv := range feed.GetAdvisories() {
			if aboutEntry(adv, imp) && adv.GetStatus() != armoryv1.AdvisoryStatus_ADVISORY_STATUS_WITHDRAWN {
				ids = append(ids, fmt.Sprintf("%q", adv.GetAdvisoryId()))
			}
		}
		if len(ids) > 0 {
			detail += "; the workflow has advisories that may affect it: " + strings.Join(ids, ", ")
		}
		return nil, &AdvisoryUnknown{AdvisoryProvenanceUnknown, detail}
	case stored == nil || time.Since(stored.CheckedAt) > advisoryFeedMaxAge:
		return nil, &AdvisoryUnknown{AdvisoriesUnavailable, "Flow has no current advisories of the catalog that the template is from"}
	}
	return &armoryv1.AdvisoryFeed{SchemaVersion: 1, GeneratedAt: feed.GetGeneratedAt(), Advisories: matched}, nil
}
