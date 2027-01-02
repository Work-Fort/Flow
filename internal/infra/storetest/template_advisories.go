// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunTemplateAdvisories runs the contract tests of the advisories of imported templates.
func RunTemplateAdvisories(t *testing.T, open func(t *testing.T) domain.Store) {
	s, ctx := open(t), context.Background()
	if _, err := s.GetAdvisoryFeed(ctx, "cat_1"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("feed before the first: %v", err)
	}
	at := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, etag := range []string{`"1"`, `W/"2"`} {
		want := domain.AdvisoryFeed{SourceID: "cat_1", URL: "https://example.org/catalog.json", ETag: etag, Feed: []byte(`{"schema_version":1,"x":` + etag[len(etag)-2:len(etag)-1] + `}`), CheckedAt: at}
		if err := s.SaveAdvisoryFeed(ctx, &want); err != nil {
			t.Fatal(err)
		}
		if got, err := s.GetAdvisoryFeed(ctx, "cat_1"); err != nil || fmt.Sprintf("%+v", *got) != fmt.Sprintf("%+v", want) {
			t.Errorf("feed = %+v, %v, want %+v", got, err, want)
		}
		at = at.Add(time.Hour)
	}

	for _, id := range []string{"1", "2"} {
		tmpl := &domain.WorkflowTemplate{ID: "tpl_" + id, Key: "t" + id, Name: "T", Version: 1,
			Steps: []domain.Step{{ID: "stp_" + id, TemplateID: "tpl_" + id, Key: "open", Name: "Open", Type: domain.StepTypeTask}}}
		if err := s.ImportTemplate(ctx, tmpl, &domain.TemplateImport{SourceID: "cat_1", SourceName: "Armory", EntryID: "e", EntryLabel: "E", EntryVersion: "1.0.0",
			EntryDigest: "sha256:e", BundleDigest: "sha256:b", Key: tmpl.Key, Kept: []byte(`{}`)}); err != nil {
			t.Fatal(err)
		}
	}
	list, err := s.ListTemplateImports(ctx)
	if err != nil || len(list) != 2 || list[0].TemplateID != "tpl_1" || list[0].EntryDigest != "sha256:e" || list[0].BundleDigest != "sha256:b" || list[0].SourceID != "cat_1" {
		t.Errorf("imports = %+v, %v", list, err)
	}
	if got, err := s.GetTemplateImport(ctx, "tpl_2"); err != nil || got.TemplateID != "tpl_2" || got.Key != "t2" || got.ImportedAt.IsZero() {
		t.Errorf("import = %+v, %v", got, err)
	}
	if _, err := s.GetTemplateImport(ctx, "tpl_3"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("import of a template without one: %v", err)
	}

	events := func() int {
		t.Helper()
		list, err := s.ListAuditEventsFiltered(ctx, domain.AuditFilter{})
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, e := range list {
			if e.Type == domain.AuditEventTemplateAdvisory {
				n++
			}
		}
		return n
	}
	report := func(template, advisory string) (bool, error) {
		return s.ReportTemplateAdvisory(ctx, template, advisory, &domain.AuditEvent{Type: domain.AuditEventTemplateAdvisory})
	}
	// Once for each pair, also at the same time.
	var first atomic.Int32
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			ok, err := report("tpl_1", "CVE-1")
			if err != nil {
				t.Errorf("report: %v", err)
			}
			if ok {
				first.Add(1)
			}
		})
	}
	wg.Wait()
	if first.Load() != 1 || events() != 1 {
		t.Errorf("%d calls were the first, %d events", first.Load(), events())
	}
	for _, x := range [][2]string{{"tpl_1", "CVE-2"}, {"tpl_2", "CVE-1"}} {
		if ok, err := report(x[0], x[1]); !ok || err != nil {
			t.Errorf("report %v = %v, %v", x, ok, err)
		}
	}
	if ok, err := report("tpl_gone", "CVE-1"); ok || err == nil {
		t.Errorf("report for no template = %v, %v", ok, err)
	}
	if events() != 3 {
		t.Errorf("%d events, want 3", events())
	}
	if err := s.DeleteTemplate(ctx, "tpl_1"); err != nil {
		t.Errorf("delete a reported template: %v", err)
	}
}
