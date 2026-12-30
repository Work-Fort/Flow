// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/postgres"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/pkg/client"
	"github.com/Work-Fort/Flow/pkg/config"
)

// migratedSQLite is a migrated database file. Tests copy it, because running all
// the migrations takes seconds with -race.
var migratedSQLite = sync.OnceValues(func() ([]byte, error) {
	dir, err := os.MkdirTemp("", "flow-daemon-test")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "flow.db")
	s, err := sqlite.Open(file)
	if err != nil {
		return nil, err
	}
	if err := s.Close(); err != nil {
		return nil, err
	}
	return os.ReadFile(file)
})

// migratedPostgres is the name of a migrated database for tests to copy, "" until
// one needs it. TestMain drops it.
var migratedPostgres struct {
	sync.Mutex
	name string
}

func TestMain(m *testing.M) {
	code := m.Run()
	if name := migratedPostgres.name; name != "" {
		admin, _, err := testPostgres()
		if err == nil {
			_, err = admin.Exec("DROP DATABASE " + name + " WITH (FORCE)")
			admin.Close()
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "drop the migrated database:", err)
			code = max(code, 1)
		}
	}
	os.Exit(code)
}

// testPostgres connects to FLOW_DB. dsn gives the DSN of another database there.
func testPostgres() (admin *sql.DB, dsn func(name string) string, err error) {
	u, err := url.Parse(os.Getenv("FLOW_DB"))
	if err != nil || u.Host == "" {
		return nil, nil, errors.New("FLOW_DB is not set to a Postgres URL; `mise run test` sets a default")
	}
	admin, err = sql.Open("pgx", u.String())
	return admin, func(name string) string {
		at := *u
		at.Path = "/" + name
		return at.String()
	}, err
}

// copyMigratedPostgres creates the database name.
func copyMigratedPostgres(admin *sql.DB, dsn func(string) string, name string) error {
	migratedPostgres.Lock()
	defer migratedPostgres.Unlock()
	if migratedPostgres.name == "" {
		from := "flow_daemon_" + strings.ToLower(rand.Text())
		if _, err := admin.Exec("CREATE DATABASE " + from); err != nil {
			return err
		}
		migratedPostgres.name = from
		s, err := postgres.Open(dsn(from))
		if err != nil {
			return err
		}
		if err := s.Close(); err != nil { // nobody may be connected to it when it is copied
			return err
		}
	}
	_, err := admin.Exec("CREATE DATABASE " + name + " TEMPLATE " + migratedPostgres.name)
	return err
}

// onBothStores runs a test on SQLite and on a Postgres database of its own.
func onBothStores(t *testing.T, test func(*testing.T, domain.Store)) {
	onBothDatabases(t, func(t *testing.T, s domain.Store, _, _ string) { test(t, s) })
}

// onBothDatabases is onBothStores for a test that also needs the database itself.
func onBothDatabases(t *testing.T, test func(t *testing.T, s domain.Store, driver, dsn string)) {
	t.Run("sqlite", func(t *testing.T) {
		migrated, err := migratedSQLite()
		if err != nil {
			t.Fatal(err)
		}
		// A file: a database in memory is gone once its connection is closed.
		file := filepath.Join(t.TempDir(), "flow.db")
		if err := os.WriteFile(file, migrated, 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := sqlite.Open(file)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		test(t, s, "sqlite", file+"?_pragma=busy_timeout(15000)")
	})
	t.Run("postgres", func(t *testing.T) {
		admin, dsn, err := testPostgres()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { admin.Close() })
		// The Postgres store's own tests reset FLOW_DB while this runs.
		name := "flow_daemon_" + strings.ToLower(rand.Text())
		if err := copyMigratedPostgres(admin, dsn, name); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := admin.Exec("DROP DATABASE " + name + " WITH (FORCE)"); err != nil {
				t.Error(err)
			}
		})
		s, err := postgres.Open(dsn(name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		test(t, s, "pgx", dsn(name))
	})
}

// TestTemplateRefs covers a template whose gate rejects to a step of another
// template: saving one is refused, and one stored before the check can be
// read, exported around and repaired, but never moves an item.
func TestTemplateRefs(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		ctx := context.Background()
		if err := store.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc_sdlc", Key: "sdlc", Name: "sdlc"}); err != nil {
			t.Fatal(err)
		}
		mgr, err := policy.NewManager(ctx, store, nil, []string{"root"})
		if err != nil {
			t.Fatal(err)
		}
		offline := policy.Change{Caller: policy.Caller{Name: "cli", Offline: true}, Source: policy.RevisionImport}
		if _, err := mgr.Replace(ctx, offline, &policy.Policy{Flow: []policy.Rule{
			{Project: "*", Principals: []string{"lead", "limited"}, Capabilities: []string{"project:write",
				"template:read", "template:write", "instance:read", "instance:write", "vocabulary:read",
				"work_item:read", "work_item:write", "work_item:transition"}},
			{Project: "*", Principals: []string{"lead"}, Capabilities: []string{"project:read"}},
		}}); err != nil {
			t.Fatal(err)
		}
		srv, _ := NewServer(ServerConfig{Evaluators: evaluators.New(), Store: store, Health: NewHealthService(), Policy: mgr})
		ts := httptest.NewServer(srv.Handler)
		t.Cleanup(ts.Close)
		api := func(user string) *client.APIClient {
			plain, id, hash, err := flowauth.GenerateKey()
			if err != nil {
				t.Fatal(err)
			}
			if err := store.CreateAPIKey(ctx, &domain.APIKey{ID: id, Name: user, Principal: user, KeyHash: hash}); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(t.TempDir(), "token")
			if err := os.WriteFile(file, []byte(plain), 0o600); err != nil {
				t.Fatal(err)
			}
			c, err := (&client.Options{BaseURL: ts.URL, TokenFile: file}).NewAPIClient(0)
			if err != nil {
				t.Fatal(err)
			}
			return c
		}
		lead, limited := api("lead"), api("limited")
		do := func(method, path string, body any, want int, contains string) {
			t.Helper()
			got, status, err := lead.Do(ctx, method, path, body)
			if err != nil || status != want {
				t.Fatalf("%s %s = %d %v, want %d: %s", method, path, status, err, want, got)
			}
			// JSON escapes the quotes in error messages.
			if text := strings.ReplaceAll(string(got), `\"`, `"`); !strings.Contains(text, contains) {
				t.Errorf("%s %s: %s lacks %q", method, path, text, contains)
			}
		}

		steps := func(prefix, rejection string) []map[string]any {
			return []map[string]any{
				{"id": prefix + "todo", "key": "todo", "name": "To do", "type": "task", "position": 0},
				{"id": prefix + "gate", "key": "gate", "name": "Gate", "type": "gate", "position": 1,
					"approval": map[string]any{"mode": "any", "required_approvers": 1, "approver_role_id": "", "rejection_step_id": rejection}},
			}
		}
		transitions := func(prefix, to string) []map[string]any {
			return []map[string]any{{"id": prefix + "submit", "key": "submit", "name": "Submit", "from_step_id": prefix + "todo", "to_step_id": to}}
		}
		for _, key := range []string{"good", "bad"} {
			do("POST", "/v1/templates", map[string]any{"name": key, "key": key}, http.StatusCreated, "")
		}
		do("PATCH", "/v1/templates/good", map[string]any{"steps": steps("g_", "g_todo"), "transitions": transitions("g_", "g_gate")}, http.StatusOK, "")

		// Steps can't be given at creation, so no reference can be either.
		do("POST", "/v1/templates", map[string]any{"name": "x", "steps": steps("x_", "g_todo")}, http.StatusUnprocessableEntity, "")
		do("PATCH", "/v1/templates/bad", map[string]any{"steps": steps("b_", "g_todo"), "transitions": transitions("b_", "b_gate")}, http.StatusUnprocessableEntity, `"g_todo" is not a step`)
		do("PATCH", "/v1/templates/bad", map[string]any{"steps": steps("b_", ""), "transitions": transitions("b_", "g_gate")}, http.StatusUnprocessableEntity, `"g_gate" is not a step`)
		do("PATCH", "/v1/templates/bad", map[string]any{"steps": steps("b_", "b_todo"), "transitions": transitions("b_", "b_gate"),
			"integration_hooks": []map[string]any{{"transition_id": "g_submit", "adapter_type": "sharkfin", "action": "post"}}}, http.StatusUnprocessableEntity, `"g_submit" is not a transition`)
		do("PATCH", "/v1/templates/bad", map[string]any{"steps": steps("b_", "b_todo"), "transitions": transitions("b_", "b_gate")}, http.StatusOK, "")
		// Removing the step that a gate rejects to.
		do("PATCH", "/v1/templates/bad", map[string]any{"steps": steps("b_", "b_todo")[1:], "transitions": []any{}}, http.StatusUnprocessableEntity, `"b_todo" is not a step`)

		do("POST", "/v1/projects", map[string]any{"name": "Secret", "key": "secret", "channel_name": "#s", "channel_already_exists": true}, http.StatusCreated, "")
		do("POST", "/v1/instances", map[string]any{"name": "Bad queue", "key": "bad-queue", "template_id": "bad", "team_id": "t"}, http.StatusCreated, "")
		do("POST", "/v1/instances", map[string]any{"name": "Secret queue", "key": "secret-queue", "template_id": "good", "project_id": "secret", "team_id": "t"}, http.StatusCreated, "")
		var item client.WorkItemRef
		if _, err := lead.DoJSON(ctx, "POST", "/v1/instances/bad-queue/items", map[string]any{"title": "x"}, &item); err != nil {
			t.Fatal(err)
		}
		do("POST", "/v1/items/"+item.ID+"/transition", map[string]any{"transition_id": "b_submit"}, http.StatusOK, "")

		// A template stored before the check.
		stored, err := store.GetTemplateByKey(ctx, "bad")
		if err != nil {
			t.Fatal(err)
		}
		stored.Steps[1].Approval.RejectionStepID = "g_todo"
		if err := store.UpdateTemplate(ctx, stored); err != nil {
			t.Fatal(err)
		}
		do("GET", "/v1/templates/bad", nil, http.StatusOK, "")
		do("POST", "/v1/items/"+item.ID+"/reject", map[string]any{"comment": "no"}, http.StatusConflict, "not a step of the item's template")
		if w, err := store.GetWorkItem(ctx, item.ID); err != nil || w.CurrentStepID != "b_gate" {
			t.Errorf("item = %+v, %v; want it at the gate", w, err)
		}
		if a, err := store.ListApprovals(ctx, item.ID, "b_gate"); err != nil || len(a) != 0 {
			t.Errorf("approvals = %+v, %v; want none", a, err)
		}

		export := func(c *client.APIClient, want ...string) *config.Config {
			t.Helper()
			res, err := config.Export(ctx, c, config.ExportOptions{Policy: config.PolicySkip})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, u := range res.Config.Unresolved {
				got = append(got, string(u.Kind)+"/"+u.Key)
			}
			if strings.Join(got, " ") != strings.Join(want, " ") {
				t.Errorf("unresolved = %v, want %v", res.Config.Unresolved, want)
			}
			return res.Config
		}
		noChanges := func(desired, live *config.Config) {
			t.Helper()
			if p, err := config.Plan(desired, live); err != nil || !p.Empty() {
				t.Errorf("plan = %+v, %v; want no changes", p, err)
			}
		}
		partial := export(limited, "instance/secret-queue", "template/bad")
		noChanges(partial, export(lead, "template/bad"))

		// The repair.
		do("PATCH", "/v1/templates/bad", map[string]any{"steps": steps("b_", "b_todo")}, http.StatusOK, "")
		noChanges(partial, export(lead))
		do("POST", "/v1/items/"+item.ID+"/reject", map[string]any{"comment": "no"}, http.StatusOK, "")
		if w, err := store.GetWorkItem(ctx, item.ID); err != nil || w.CurrentStepID != "b_todo" {
			t.Errorf("item = %+v, %v; want it sent back", w, err)
		}
	})
}
