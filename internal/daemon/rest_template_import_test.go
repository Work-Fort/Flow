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
	"sync"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/catalog"
	"github.com/Work-Fort/Flow/internal/infra/catalog/catalogtest"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/pylon"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
	"github.com/Work-Fort/Flow/internal/policy"
)

const pylonToken = "pylon-only-token"

// importEnv is a Flow with a policy, and the catalog that its Pylon approves.
type importEnv struct {
	t       *testing.T
	store   domain.Store
	catalog *catalogtest.Catalog
	h       http.Handler
	keys    map[string]string
}

func newImportEnv(t *testing.T, store domain.Store) *importEnv {
	t.Helper()
	ctx := context.Background()
	mgr, err := policy.NewManager(ctx, store, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Replace(ctx, policy.Change{Caller: policy.Caller{Name: "cli", Offline: true}, Source: policy.RevisionImport}, &policy.Policy{Flow: []policy.Rule{
		{Project: "*", Principals: []string{"author", "worker-wi-1"}, Capabilities: []string{"template:read", "template:write", "instance:read"}},
		{Project: "*", Principals: []string{"reader"}, Capabilities: []string{"template:read"}},
	}}); err != nil {
		t.Fatal(err)
	}
	e := &importEnv{t: t, store: store, catalog: catalogtest.New(t), keys: map[string]string{}}
	sources, err := pylon.NewOrigins(svcclient.Config{BaseURL: e.catalog.URL, Token: pylonToken})
	if err != nil {
		t.Fatal(err)
	}
	srv, _ := NewServer(ServerConfig{
		Evaluators: evaluators.New(), Store: store, Health: NewHealthService(), Policy: mgr, RequireAuth: true, Version: "v1.4.0",
		CatalogSources: sources, WorkflowCatalog: catalog.New(),
	})
	e.h = srv.Handler
	for _, user := range []string{"author", "worker-wi-1", "reader", "worker-wi-2"} {
		plain, id, hash, err := flowauth.GenerateKey()
		if err != nil {
			t.Fatal(err)
		}
		if err := store.CreateAPIKey(ctx, &domain.APIKey{ID: id, Name: user, Principal: user, KeyHash: hash}); err != nil {
			t.Fatal(err)
		}
		e.keys[user] = plain
	}
	return e
}

func (e *importEnv) do(user, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if user != "" {
		r.Header.Set("Authorization", "Bearer "+e.keys[user])
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	return w
}

func importBody(digest string, extra map[string]any) string {
	body := map[string]any{"source_id": catalogtest.Source, "entry_id": "release-approval", "expected_digest": digest}
	maps.Copy(body, extra)
	raw, _ := json.Marshal(body)
	return string(raw)
}

// ok imports and checks the status.
func (e *importEnv) ok(status int, user, body string) *flowv1.ImportTemplateResponse {
	e.t.Helper()
	w := e.do(user, "POST", "/v1/templates/import", body)
	var out flowv1.ImportTemplateResponse
	if w.Code != status {
		e.t.Fatalf("import = %d, want %d: %s", w.Code, status, w.Body)
	}
	if err := protojson.Unmarshal(w.Body.Bytes(), &out); err != nil {
		e.t.Fatal(err)
	}
	return &out
}

// refused checks that an import is refused for the reason code.
func (e *importEnv) refused(status int, code, user, body string) *commonv1.Problem {
	e.t.Helper()
	w := e.do(user, "POST", "/v1/templates/import", body)
	var p commonv1.Problem
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(w.Body.Bytes(), &p); err != nil {
		e.t.Fatalf("%v: %s", err, w.Body)
	}
	if w.Code != status || p.Code != code {
		e.t.Errorf("import = %d %q, want %d %q: %s", w.Code, p.Code, status, code, w.Body)
	}
	return &p
}

// countRows counts the rows of every table.
func countRows(t *testing.T, driver, dsn string) map[string]int {
	t.Helper()
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	list := `SELECT tablename FROM pg_tables WHERE schemaname = 'public'`
	if driver == "sqlite" {
		list = `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`
	}
	q, err := db.Query(list)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	var names []string
	for q.Next() {
		var name string
		if err := q.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	if err := q.Err(); err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	for _, name := range names {
		var n int
		if err := db.QueryRow(fmt.Sprintf(`SELECT count(*) FROM %q`, name)).Scan(&n); err != nil {
			t.Fatal(err)
		}
		out[name] = n
	}
	return out
}

// An import takes exactly the published workflow that was reviewed, and only adds a
// template in which nothing runs and nobody has a right.
func TestMarketplaceImportPinnedAndInert(t *testing.T) {
	onBothDatabases(t, func(t *testing.T, store domain.Store, driver, dsn string) {
		e := newImportEnv(t, store)
		ctx := context.Background()
		release := catalogtest.Edit(t, catalogtest.Bundle(t, "release-approval"), func(doc map[string]any) {
			doc["steps"].([]any)[2].(map[string]any)["approval"].(map[string]any)["human_only"] = true
		})
		entry, digest := e.catalog.Publish("release-approval", "1.2.0", release, map[string]any{"min_flow_version": "1.4.0"})
		before := countRows(t, driver, dsn)
		unchanged := func(when string) {
			t.Helper()
			if after := countRows(t, driver, dsn); !maps.Equal(before, after) {
				t.Errorf("%s: the rows changed from %v to %v", when, before, after)
			}
		}

		// Who may not change templates learns nothing, not even whether the body is right.
		for _, user := range []string{"reader", "worker-wi-2"} {
			if w := e.do(user, "POST", "/v1/templates/import", `{"x`); w.Code != http.StatusForbidden {
				t.Errorf("%s: %d: %s", user, w.Code, w.Body)
			}
		}
		if w := e.do("", "POST", "/v1/templates/import", importBody(entry, nil)); w.Code != http.StatusUnauthorized {
			t.Errorf("without credentials: %d: %s", w.Code, w.Body)
		}

		// The caller can only name what is published.
		for name, body := range map[string]string{
			"no JSON": `{`, "nothing": `{}`, "own bundle": importBody(entry, map[string]any{"bundle": string(release)}),
			"own address": importBody(entry, map[string]any{"url": e.catalog.URL}), "own bundle address": importBody(entry, map[string]any{"bundle_url": "/x"}),
			"camelCase":         strings.Replace(importBody(entry, nil), "source_id", "sourceId", 1),
			"repeated key":      strings.Replace(importBody(entry, nil), "{", `{"dry_run":true,"dry_run":false,`, 1),
			"no digest":         importBody("", nil),
			"uppercase digest":  importBody(strings.ToUpper(entry), nil),
			"bad bundle digest": importBody(entry, map[string]any{"expected_bundle_digest": "x"}),
			"empty key":         importBody(entry, map[string]any{"key_override": ""}),
			"key like an ID":    importBody(entry, map[string]any{"key_override": "tpl_x"}),
			"other directory":   importBody(entry, map[string]any{"entry_id": ".."}),
			"hidden character":  importBody(entry, map[string]any{"entry_id": "release-approval\u200b"}),
			"too long":          importBody(entry, map[string]any{"key_override": strings.Repeat("x", 20<<10)}),
		} {
			t.Run(name, func(t *testing.T) { e.refused(http.StatusUnprocessableEntity, "invalid_request", "author", body) })
		}
		e.refused(http.StatusNotFound, "source_not_approved", "author", importBody(entry, map[string]any{"source_id": "cat_other"}))
		e.refused(http.StatusNotFound, "entry_not_found", "author", importBody(entry, map[string]any{"entry_id": "other"}))
		e.refused(http.StatusConflict, "entry_digest_mismatch", "author", importBody(digest, nil))
		e.refused(http.StatusConflict, "bundle_digest_mismatch", "author", importBody(entry, map[string]any{"expected_bundle_digest": entry}))

		// A forged workflow whose digests fit together isn't the published one.
		forged := catalogtest.Edit(t, release, func(doc map[string]any) {
			doc["steps"].([]any)[2].(map[string]any)["approval"] = map[string]any{"mode": "any", "required_approvers": 1}
		})
		forger := catalogtest.New(t)
		forgedEntry, forgedDigest := forger.Publish("release-approval", "1.2.0", forged, nil)
		e.refused(http.StatusConflict, "entry_digest_mismatch", "author", importBody(forgedEntry, map[string]any{"expected_bundle_digest": forgedDigest}))
		e.catalog.Swap(digest, forged)
		e.refused(http.StatusConflict, "bundle_digest_mismatch", "author", importBody(entry, nil))
		e.catalog.Swap(digest, append(slices.Clone(release), ' '))
		e.refused(http.StatusConflict, "bundle_digest_mismatch", "author", importBody(entry, nil))
		e.catalog.Swap(digest, nil)

		// What the catalog itself publishes is checked too.
		for name, x := range map[string]struct {
			code     string
			status   int
			bundle   []byte
			extra    map[string]any
			location string
		}{
			"needs a newer Flow": {"unsupported_flow_version", 422, release, map[string]any{"min_flow_version": "1.5.0"}, ""},
			"archive":            {"invalid_bundle", 422, []byte("PK\x03\x04"), nil, ""},
			"own target": {"invalid_bundle", 422, catalogtest.Edit(t, release, func(doc map[string]any) {
				doc["hooks"].([]any)[2].(map[string]any)["action"] = "promote_release"
			}), nil, "hooks[2].action"},
			"team": {"invalid_bundle", 422, catalogtest.Edit(t, release, func(doc map[string]any) { doc["team_id"] = "t" }), nil, ""},
			"Go template": {"invalid_bundle", 422, catalogtest.Edit(t, release, func(doc map[string]any) {
				doc["hooks"].([]any)[3].(map[string]any)["text"] = `{{printf "%s" .}}`
			}), nil, "hooks[3].text"},
			"internal address":    {"source_unavailable", 502, release, map[string]any{"bundle_url": "https://127.0.0.1:9/x"}, ""},
			"another http server": {"source_unavailable", 502, release, map[string]any{"bundle_url": e.catalog.URL + "/x"}, ""},
			"wrong size":          {"bundle_digest_mismatch", 409, release, map[string]any{"bundle_size_bytes": 10}, ""},
			"huge":                {"source_unavailable", 502, release, map[string]any{"bundle_size_bytes": 512<<10 + 1}, ""},
		} {
			t.Run(name, func(t *testing.T) {
				d, _ := e.catalog.Publish("bad", "1.0.0", x.bundle, x.extra)
				p := e.refused(x.status, x.code, "author", importBody(d, map[string]any{"entry_id": "bad"}))
				if x.code == "invalid_bundle" && (len(p.Errors) == 0 || p.Errors[0].Location != x.location) {
					t.Errorf("errors = %v, want one at %q", p.Errors, x.location)
				}
			})
		}
		unchanged("after the refused imports")

		dry := e.ok(http.StatusOK, "author", importBody(entry, map[string]any{"dry_run": true}))
		if dry.Template != nil || dry.Provenance.ImportedAt != nil || dry.KeyTaken || dry.EntryDigest != entry || dry.BundleDigest != digest || dry.TemplateKey != "release-approval" {
			t.Errorf("dry run = %v", dry)
		}
		if s := dry.Summary; len(s.Hooks) != 5 || len(s.Prompts) != 6 || len(s.Gates) != 1 || len(s.StarterRules) != 2 || len(s.Slots) != 4 || len(s.GuardedTransitions) != 2 {
			t.Errorf("summary = %v", s)
		}
		unchanged("after the dry run")

		// Another version between review and import.
		second := catalogtest.Edit(t, release, func(doc map[string]any) { doc["name"] = "Release approval 2" })
		secondEntry, _ := e.catalog.Publish("release-approval", "1.3.0", second, nil)
		reviewed := importBody(dry.EntryDigest, map[string]any{"expected_bundle_digest": dry.BundleDigest})
		e.refused(http.StatusConflict, "entry_digest_mismatch", "author", reviewed)
		e.catalog.Withdraw("release-approval")
		e.refused(http.StatusNotFound, "entry_not_found", "author", reviewed)
		e.catalog.Publish("release-approval", "1.2.0", release, map[string]any{"min_flow_version": "1.4.0"})
		e.catalog.Approve(false)
		e.refused(http.StatusNotFound, "source_not_approved", "author", reviewed)
		e.catalog.Approve(true)
		unchanged("after the withdrawal")

		made := e.ok(http.StatusCreated, "author", reviewed)
		want := maps.Clone(before)
		for table, n := range map[string]int{"workflow_templates": 1, "steps": 4, "transitions": 4, "integration_hooks": 5, "template_imports": 1, "audit_events": 1} {
			if _, ok := want[table]; !ok {
				t.Fatalf("no table %s", table)
			}
			want[table] += n
		}
		if after := countRows(t, driver, dsn); !maps.Equal(after, want) {
			t.Errorf("rows after the import: %v, want %v", after, want)
		}
		if made.Provenance.ImportedAt == nil || made.Provenance.SourceName != "Armory" || made.Provenance.EntryVersion != "1.2.0" || made.Provenance.EntryDigest != entry {
			t.Errorf("provenance = %v", made.Provenance)
		}
		stored, err := store.GetTemplate(ctx, made.Template.Id)
		if err != nil {
			t.Fatal(err)
		}
		if a := stored.Steps[2].Approval; stored.Protected || !stored.Imported || len(stored.RoleMappings) != 0 || a.ApproverRoleID != "slot:approvers" || len(a.AllowedApprovers) != 0 ||
			stored.Transitions[2].RequiredRoleID != "slot:approvers" {
			t.Errorf("template = %+v", stored)
		}
		for i, key := range []string{"start", "submit", "release", "drop"} {
			if stored.Transitions[i].Key != key {
				t.Errorf("transition %d is %s, want %s", i, stored.Transitions[i].Key, key)
			}
		}
		if raw, _ := protojson.Marshal(made.Template); strings.Contains(string(raw), "Faster search") || strings.Contains(string(raw), "All releases") {
			t.Error("the template has something of the preview")
		}

		// What is left to choose: the slots in the author's words, and the suggested
		// rules, which an instance can't have before their slots are filled.
		var setup struct {
			Slots        []templateSlotResponse `json:"slots"`
			StarterRules []domain.InstanceRule  `json:"starter_rules"`
		}
		if w := e.do("reader", "GET", "/v1/templates/release-approval", ""); w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &setup) != nil {
			t.Fatalf("GET = %d: %s", w.Code, w.Body)
		}
		if want := []templateSlotResponse{
			{Key: "approvers", Kind: "role", Label: "Who approves a release"},
			{Key: "reviewer", Kind: "agent", Label: "Agent that reviews changes"},
			{Key: "news", Kind: "channel", Label: "Channel for updates", Description: "Gets a message for every release."},
			{Key: "checks", Kind: "job", Label: "Job that runs the checks", Optional: true},
		}; !slices.Equal(setup.Slots, want) {
			t.Errorf("slots = %+v, want %+v", setup.Slots, want)
		}
		if r := setup.StarterRules; len(r) != 2 || r[0].Do[0].Wake.AgentID != "slot:reviewer" || r[1].Do[0].GateCard.Channel != "slot:news" {
			t.Errorf("starter rules = %+v", r)
		} else if err := evaluators.New().ValidateRules(r); err == nil {
			t.Error("rules with empty slots are valid")
		}

		// Again, also by a worker with the same right, and after a change here.
		again := e.ok(http.StatusOK, "worker-wi-1", reviewed)
		if again.Template.Id != made.Template.Id || !again.Provenance.ImportedAt.AsTime().Equal(made.Provenance.ImportedAt.AsTime()) {
			t.Errorf("the same import gave %s", again.Template.Id)
		}
		if w := e.do("author", "PATCH", "/v1/templates/release-approval", `{"name":"Ours"}`); w.Code != http.StatusOK {
			t.Fatalf("PATCH = %d: %s", w.Code, w.Body)
		}
		if again = e.ok(http.StatusOK, "author", reviewed); again.Template.Name != "Ours" {
			t.Errorf("the same import changed the name to %q", again.Template.Name)
		}
		if dry = e.ok(http.StatusOK, "author", importBody(entry, map[string]any{"dry_run": true})); dry.KeyTaken {
			t.Error("a dry run of the same import says that the key is taken")
		}

		// A newer version never replaces the template.
		e.catalog.Publish("release-approval", "1.3.0", second, nil)
		if dry = e.ok(http.StatusOK, "author", importBody(secondEntry, map[string]any{"dry_run": true})); !dry.KeyTaken {
			t.Error("the dry run doesn't say that the key is taken")
		}
		e.refused(http.StatusConflict, "key_taken", "author", importBody(secondEntry, nil))
		if next := e.ok(http.StatusCreated, "worker-wi-1", importBody(secondEntry, map[string]any{"key_override": "release-2"})); next.Template.Id == made.Template.Id || next.Template.Key != "release-2" {
			t.Errorf("template = %v", next.Template)
		}

		// Someone else's text never gets to be a Go template.
		hooks := func(text string, keep int) string {
			var list []any
			for i, h := range stored.IntegrationHooks[:keep] {
				if i == 3 {
					h.Config, _ = json.Marshal(map[string]any{"channel": "general", "template": text})
				}
				list = append(list, map[string]any{"id": h.ID, "transition_id": h.TransitionID, "adapter_type": h.AdapterType, "action": h.Action, "config": h.Config})
			}
			raw, _ := json.Marshal(map[string]any{"integration_hooks": list})
			return string(raw)
		}
		if w := e.do("author", "PATCH", "/v1/templates/release-approval", hooks(`{{if item.title}}x{{end}}`, 5)); w.Code != http.StatusUnprocessableEntity {
			t.Errorf("PATCH with a Go template = %d: %s", w.Code, w.Body)
		}
		if w := e.do("author", "PATCH", "/v1/templates/release-approval", hooks(`{{item.title | upper}}`, 5)); w.Code != http.StatusOK {
			t.Errorf("PATCH = %d: %s", w.Code, w.Body)
		}
		// The gate is guarded like any other: without its last hook, "drop" would go
		// past the gate, and that takes a person.
		if w := e.do("author", "PATCH", "/v1/templates/release-approval", hooks("x", 4)); w.Code != http.StatusForbidden {
			t.Errorf("PATCH that weakens the gate = %d: %s", w.Code, w.Body)
		}

		// At the same time, one is created.
		third, _ := e.catalog.Publish("release-approval", "1.4.0", second, nil)
		codes := make([]int, 6)
		var wg sync.WaitGroup
		for i := range codes {
			wg.Go(func() {
				codes[i] = e.do("author", "POST", "/v1/templates/import", importBody(third, map[string]any{"key_override": "release-3"})).Code
			})
		}
		wg.Wait()
		slices.Sort(codes)
		if !slices.Equal(codes, []int{200, 200, 200, 200, 200, 201}) {
			t.Errorf("imports at the same time = %v", codes)
		}
		if got := e.catalog.Credentials(); len(got) != 0 {
			t.Errorf("the catalog was sent %d credentials", len(got))
		}
	})
}

// Without Pylon nothing is taken from anywhere.
func TestTemplateImportWithoutPylon(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		srv, _ := NewServer(ServerConfig{Evaluators: evaluators.New(), Store: store, Health: NewHealthService()})
		w := httptest.NewRecorder()
		srv.Handler.ServeHTTP(w, httptest.NewRequest("POST", "/v1/templates/import", strings.NewReader(importBody(catalogtest.Digest(nil), nil))))
		if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), `"source_unavailable"`) {
			t.Errorf("import = %d: %s", w.Code, w.Body)
		}
	})
}
