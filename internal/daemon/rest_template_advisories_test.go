// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	armoryv1 "github.com/Work-Fort/Proto/gen/go/workfort/armory/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/catalog"
	"github.com/Work-Fort/Flow/internal/infra/catalog/catalogtest"
	"github.com/Work-Fort/Flow/internal/infra/pylon"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// advisory is a published one about the workflow release-approval.
func advisory(id string, version int, status string, entries, contents []string, extra map[string]any) map[string]any {
	a := map[string]any{
		"advisory_id": id, "advisory_version": version, "status": "ADVISORY_STATUS_" + status, "entry_kind": "CATALOG_ENTRY_KIND_WORKFLOW",
		"entry_id": "release-approval", "affected_entry_digests": append([]string{}, entries...), "affected_content_digests": append([]string{}, contents...),
		"severity": "SECURITY_SCAN_SEVERITY_CRITICAL", "summary": "A hook merges without a review.",
		"published_at": "2027-01-02T03:04:05Z", "updated_at": "2027-01-02T03:04:05Z",
	}
	maps.Copy(a, extra)
	return a
}

// advisories returns the IDs in the answer about a template, or the code of the problem.
func (e *importEnv) advisories(template string) string {
	e.t.Helper()
	w := e.do("reader", "GET", "/v1/templates/"+template+"/advisories", "")
	if w.Code != http.StatusOK {
		var p commonv1.Problem
		if err := protojson.Unmarshal(w.Body.Bytes(), &p); err != nil || int(p.Status) != w.Code || p.Code == "" {
			e.t.Errorf("advisories of %s = %d: %s", template, w.Code, w.Body)
		}
		return fmt.Sprint(w.Code, " ", p.Code)
	}
	var feed armoryv1.AdvisoryFeed
	if err := protojson.Unmarshal(w.Body.Bytes(), &feed); err != nil || feed.SchemaVersion != 1 || feed.GeneratedAt == "" || !strings.Contains(w.Body.String(), `"advisories":`) {
		e.t.Errorf("advisories of %s: %v: %s", template, err, w.Body)
	}
	ids := []string{}
	for _, a := range feed.Advisories {
		ids = append(ids, a.AdvisoryId)
	}
	return fmt.Sprint(ids)
}

func execSQL(t *testing.T, driver, dsn, query string) {
	t.Helper()
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(query); err != nil {
		t.Fatal(err)
	}
}

func advisoryEvents(t *testing.T, store domain.Store) []string {
	t.Helper()
	list, err := store.ListAuditEventsFiltered(context.Background(), domain.AuditFilter{EventType: string(domain.AuditEventTemplateAdvisory)})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range list {
		var p struct {
			Template string `json:"template_id"`
			Advisory string `json:"advisory_id"`
		}
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			t.Fatal(err)
		}
		out = append(out, p.Advisory+" "+p.Template)
	}
	slices.Sort(out)
	return out
}

// Flow compares the published advisories with what it imported, here and without asking
// a catalog about it. None of this needs the chat: the server has none.
func TestAdvisoryLocalMatchNoInventory(t *testing.T) {
	onBothDatabases(t, func(t *testing.T, store domain.Store, driver, dsn string) {
		e := newImportEnv(t, store)
		ctx := context.Background()
		sources, err := pylon.NewOrigins(svcclient.Config{BaseURL: e.catalog.URL, Token: pylonToken})
		if err != nil {
			t.Fatal(err)
		}
		poller := workflow.TemplateAdvisories{Store: store, Sources: sources, Catalog: catalog.New()}
		refresh := func(ok bool) {
			t.Helper()
			if err := poller.Refresh(ctx); (err == nil) != ok {
				t.Errorf("refresh: %v", err)
			}
		}
		want := func(when, template, answer string) {
			t.Helper()
			if got := e.advisories(template); got != answer {
				t.Errorf("%s: advisories of %s = %s, want %s", when, template, got, answer)
			}
		}
		wantEvents := func(when string, events ...string) {
			t.Helper()
			slices.Sort(events)
			if got := advisoryEvents(t, store); !slices.Equal(got, events) {
				t.Errorf("%s: reported %v, want %v", when, got, events)
			}
		}

		// Version N is installed, and then N+1 is published and installed too.
		bundleN := catalogtest.Bundle(t, "release-approval")
		entryN, digestN := e.catalog.Publish("release-approval", "1.0.0", bundleN, nil)
		old := e.ok(http.StatusCreated, "author", importBody(entryN, nil)).Template.Id
		bundleNext := catalogtest.Edit(t, bundleN, func(doc map[string]any) { doc["name"] = "Release approval 2" })
		entryNext, _ := e.catalog.Publish("release-approval", "1.1.0", bundleNext, nil)
		fixed := e.ok(http.StatusCreated, "author", importBody(entryNext, map[string]any{"key_override": "fixed"})).Template.Id
		if err := store.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl_own", Key: "own", Name: "Own", Version: 1,
			Steps: []domain.Step{{ID: "stp_own", TemplateID: "tpl_own", Key: "open", Name: "Open", Type: domain.StepTypeTask}}}); err != nil {
			t.Fatal(err)
		}

		// Nothing was read yet, or the catalog is from before the feed: unknown, not safe.
		want("before the first feed", old, "503 advisories_unavailable")
		refresh(false)
		want("without a feed", old, "503 advisories_unavailable")
		want("without a feed", "own", "409 provenance_unknown")

		e.catalog.Advise()
		refresh(true)
		want("with an empty feed", old, "[]")
		want("with an empty feed", "own", "409 provenance_unknown")
		wantEvents("with an empty feed")

		// The daemon reads it at its start by itself, and nobody opens anything.
		active := advisory("CVE-2027-1", 1, "ACTIVE", []string{entryN}, nil, nil)
		e.catalog.Advise(active)
		runCtx, cancel := context.WithCancel(ctx)
		stopped := make(chan struct{})
		go func() { defer close(stopped); poller.Run(runCtx, time.Hour) }()
		for deadline := time.Now().Add(10 * time.Second); len(advisoryEvents(t, store)) == 0 && time.Now().Before(deadline); {
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
		<-stopped
		want("after the start", "release-approval", "[CVE-2027-1]")
		want("after the start", fixed, "[]")
		wantEvents("after the start", "CVE-2027-1 "+old)

		// A fix and a waiver change neither what is installed nor the report of it.
		for version, status := range []string{"", "", "RESOLVED", "WAIVED"} {
			if status != "" {
				e.catalog.Advise(advisory("CVE-2027-1", version, status, []string{entryN}, nil, map[string]any{"fixed_version": "1.1.0"}))
				refresh(true)
				refresh(true) // the same again
				want(status, old, "[CVE-2027-1]")
				want(status, fixed, "[]")
				wantEvents(status, "CVE-2027-1 "+old)
			}
		}

		// Delisted, and matched by the bundle alone.
		e.catalog.Withdraw("release-approval")
		byContent := advisory("unsafe_hook", 1, "ACTIVE", nil, []string{digestN}, nil)
		other := advisory("CVE-2027-9", 1, "ACTIVE", []string{catalogtest.Digest([]byte("x"))}, nil, nil)
		resolved := advisory("CVE-2027-1", 4, "RESOLVED", []string{entryN}, []string{digestN}, map[string]any{"fixed_version": "1.1.0"})
		// The same problem and content in another entry is one advisory for the template.
		twin := advisory("CVE-2027-1", 1, "ACTIVE", nil, []string{digestN}, map[string]any{"entry_id": "a-copy"})
		e.catalog.Advise(twin, resolved, other, byContent)
		refresh(true)
		want("delisted", old, "[CVE-2027-1 unsafe_hook]")
		want("delisted", fixed, "[]")
		wantEvents("delisted", "CVE-2027-1 "+old, "unsafe_hook "+old)
		if w := e.do("reader", "GET", "/v1/templates/"+old+"/advisories", ""); !strings.Contains(w.Body.String(), "ADVISORY_STATUS_RESOLVED") || strings.Contains(w.Body.String(), "a-copy") {
			t.Errorf("the advisory isn't the one about the entry: %s", w.Body)
		}

		// A replay of an older feed, a broken one and a catalog that is no longer approved
		// leave what is known.
		e.catalog.Advise(active)
		refresh(true)
		want("old feed", old, "[CVE-2027-1 unsafe_hook]")
		e.catalog.Advise(advisory("CVE-2027-1", 5, "WITHDRAWN", []string{entryN}, nil, nil))
		refresh(true)
		want("withdrawn for one entry", old, "[CVE-2027-1 unsafe_hook]") // still the copy's
		twin = advisory("CVE-2027-1", 2, "WITHDRAWN", nil, []string{digestN}, map[string]any{"entry_id": "a-copy"})
		e.catalog.Advise(twin)
		refresh(true)
		want("withdrawn", old, "[unsafe_hook]")
		e.catalog.Approve(false)
		refresh(true)
		want("not approved", old, "[unsafe_hook]")
		e.catalog.Approve(true)
		wantEvents("in the end", "CVE-2027-1 "+old, "unsafe_hook "+old)

		// A template whose digests were lost can be affected, and one that is checked no
		// longer isn't known to be safe.
		execSQL(t, driver, dsn, "UPDATE template_imports SET entry_digest = '', bundle_digest = '' WHERE template_id = '"+fixed+"'")
		want("lost digests", fixed, "409 provenance_unknown")
		if w := e.do("reader", "GET", "/v1/templates/"+fixed+"/advisories", ""); !strings.Contains(w.Body.String(), "unsafe_hook") || strings.Contains(w.Body.String(), "CVE-2027-1") {
			t.Errorf("the problem doesn't name what may affect the template: %s", w.Body)
		}
		execSQL(t, driver, dsn, "UPDATE template_imports SET entry_digest = '"+entryNext+"', bundle_digest = '"+catalogtest.Digest(bundleNext)+"' WHERE template_id = '"+fixed+"'")
		want("digests again", fixed, "[]")
		feed, err := store.GetAdvisoryFeed(ctx, catalogtest.Source)
		if err != nil {
			t.Fatal(err)
		}
		feed.CheckedAt = time.Now().Add(-8 * 24 * time.Hour)
		if err := store.SaveAdvisoryFeed(ctx, feed); err != nil {
			t.Fatal(err)
		}
		want("old check", fixed, "503 advisories_unavailable")
		want("old check", old, "[unsafe_hook]")

		// The catalog only ever saw requests for the whole feed, besides the imports.
		conditional := 0
		for _, r := range e.catalog.Requests() {
			method, rest, _ := strings.Cut(r, " ")
			path, rest, _ := strings.Cut(rest, " ")
			if !strings.HasPrefix(path, "/advisories.json") {
				continue
			}
			size, etag, _ := strings.Cut(rest, " ")
			if method != "GET" || path != "/advisories.json" || size != "0" {
				t.Errorf("the catalog was asked %q", r)
			}
			if etag != "" {
				conditional++
			}
		}
		if conditional == 0 {
			t.Error("no request had the ETag of the last feed")
		}
		if got := e.catalog.Credentials(); len(got) != 0 {
			t.Errorf("the catalog was sent %d credentials", len(got))
		}

		for user, status := range map[string]int{"": http.StatusUnauthorized, "worker-wi-2": http.StatusForbidden} {
			if w := e.do(user, "GET", "/v1/templates/"+old+"/advisories", ""); w.Code != status {
				t.Errorf("advisories for %q = %d, want %d", user, w.Code, status)
			}
		}
		if w := e.do("reader", "GET", "/v1/templates/none/advisories", ""); w.Code != http.StatusNotFound {
			t.Errorf("advisories of no template = %d", w.Code)
		}
	})
}

// A redirect of the feed is refused, and nothing is stored.
func TestAdvisoriesRefuseRedirect(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		followed := false
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/catalog-sources":
				fmt.Fprintf(w, `{"catalog_sources":[{"id":"cat_1","name":"A","url":%q}]}`, srv.URL+"/catalog.json")
			case "/advisories.json":
				http.Redirect(w, r, "/elsewhere.json", http.StatusFound)
			default:
				followed = true
				fmt.Fprint(w, `{"schema_version":1,"advisories":[]}`)
			}
		}))
		defer srv.Close()
		sources, err := pylon.NewOrigins(svcclient.Config{BaseURL: srv.URL, Token: pylonToken})
		if err != nil {
			t.Fatal(err)
		}
		if err := (workflow.TemplateAdvisories{Store: store, Sources: sources, Catalog: catalog.New()}).Refresh(context.Background()); err == nil || followed {
			t.Errorf("refresh = %v, followed %v", err, followed)
		}
		if _, err := store.GetAdvisoryFeed(context.Background(), "cat_1"); err == nil {
			t.Error("a feed was stored")
		}
	})
}

// Whether installs are paused is asked at the moment of the import, whoever imports and
// whatever they saw before.
func TestPausedCatalogInstall(t *testing.T) {
	onBothDatabases(t, func(t *testing.T, store domain.Store, driver, dsn string) {
		e := newImportEnv(t, store)
		bundle := catalogtest.Bundle(t, "release-approval")
		scan := func(critical int, more map[string]any) map[string]any {
			s := map[string]any{"status": "passed", "severity_counts": map[string]any{"critical": critical}}
			maps.Copy(s, more)
			return map[string]any{"security_scan": s}
		}
		entry, digest := e.catalog.Publish("release-approval", "1.0.0", bundle, scan(0, nil))
		made := e.ok(http.StatusCreated, "author", importBody(entry, map[string]any{"key_override": "before"}))
		green := e.ok(http.StatusOK, "author", importBody(entry, map[string]any{"dry_run": true}))
		if green.EntryDigest != entry {
			t.Fatalf("preview = %v", green)
		}

		// The pause doesn't change the digest, so what the preview gave still fits.
		paused, _ := e.catalog.Publish("release-approval", "1.0.0", bundle, scan(1, map[string]any{"status": "failed", "installs_paused": true, "advisory_id": "CVE-2027-1"}))
		if paused != entry {
			t.Fatalf("the scan changed the digest")
		}
		before := countRows(t, driver, dsn)
		for _, user := range []string{"author", "worker-wi-1"} {
			for name, extra := range map[string]map[string]any{
				"import": nil, "both digests": {"expected_bundle_digest": digest}, "other key": {"key_override": "other"},
				"dry run": {"dry_run": true}, "the same again": {"key_override": "before"},
			} {
				if p := e.refused(http.StatusConflict, "installs_paused", user, importBody(green.EntryDigest, extra)); !strings.Contains(p.Detail, "CVE-2027-1") {
					t.Errorf("%s: %q doesn't name the advisory", name, p.Detail)
				}
			}
		}
		if w := e.do("reader", "POST", "/v1/templates/import", importBody(entry, nil)); w.Code != http.StatusForbidden {
			t.Errorf("without the right = %d", w.Code)
		}
		if after := countRows(t, driver, dsn); !maps.Equal(before, after) {
			t.Errorf("the rows changed from %v to %v", before, after)
		}
		if w := e.do("author", "PATCH", "/v1/templates/before", `{"name":"Still ours"}`); w.Code != http.StatusOK {
			t.Errorf("the template from before can't be changed: %d: %s", w.Code, w.Body)
		}
		if got, err := store.GetTemplate(context.Background(), made.Template.Id); err != nil || got.Name != "Still ours" || !got.Imported {
			t.Errorf("the template from before = %+v, %v", got, err)
		}

		// A waiver of these bytes ends it, and so does a fixed version.
		e.catalog.Publish("release-approval", "1.0.0", bundle, scan(1, map[string]any{"status": "failed", "waived": true, "waiver_disclosure": "Accepted."}))
		e.ok(http.StatusCreated, "author", importBody(entry, map[string]any{"key_override": "waived"}))
		e.catalog.Publish("release-approval", "1.0.0", bundle, scan(1, map[string]any{"status": "failed", "installs_paused": true}))
		e.refused(http.StatusConflict, "installs_paused", "author", importBody(entry, nil))
		fixedEntry, _ := e.catalog.Publish("release-approval", "1.0.1", catalogtest.Edit(t, bundle, func(doc map[string]any) { doc["name"] = "Fixed" }), scan(0, nil))
		e.refused(http.StatusConflict, "entry_digest_mismatch", "author", importBody(entry, nil))
		e.ok(http.StatusCreated, "worker-wi-1", importBody(fixedEntry, nil))
	})
}
