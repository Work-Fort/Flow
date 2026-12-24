// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

const (
	sqliteMigrations   = "internal/infra/sqlite/migrations/"
	postgresMigrations = "internal/infra/postgres/migrations/"
)

func TestReleaseRules_HandoffListsNewMigrations(t *testing.T) {
	f := newHandoffFixture(t, `{"github_pr_merge_sha":"`+mergeSHA+`","deploy_changes":"new flag --x"}`)
	old := map[string]string{sqliteMigrations + "001_init.sql": "DROP TABLE a;", postgresMigrations + "001_init.sql": "DROP TABLE a;"}
	f.gh.refs = map[string]map[string]string{
		"v0.9.0": {}, "v0.116.0": old, "v0.118.0": {},
		"v0.117.0": {
			sqliteMigrations + "001_init.sql": "DROP TABLE a;", postgresMigrations + "001_init.sql": "DROP TABLE a;",
			sqliteMigrations + "048_gates.sql": "CREATE TABLE g (id TEXT);", postgresMigrations + "048_gates.sql": "CREATE TABLE g (id TEXT);",
			sqliteMigrations + "049_fix.sql": "CREATE INDEX i ON g (id);", postgresMigrations + "049_fix.sql": "UPDATE g SET id = '';",
		},
	}
	f.feed.add(readyRelease("v0.117.0"))
	f.pollAndWait(t)
	const want = "new database migrations since v0.116.0: `048_gates.sql` (sqlite: additive, postgres: additive), " +
		"`049_fix.sql` (sqlite: additive, postgres: not additive); new flag --x"
	deploys := f.deployItems(t)
	if len(deploys) != 1 {
		t.Fatalf("deploy items = %d", len(deploys))
	}
	if got := stringFields(t, deploys[0])["deploy_changes"]; got != want {
		t.Errorf("deploy_changes =\n%s\nwant\n%s", got, want)
	}
	posts := f.noticesTo("infrastructure")
	if len(posts) != 1 || !strings.Contains(posts[0].Content, "Operational changes: "+want+"\n") {
		t.Errorf("handoff posts = %+v", posts)
	}
	if f.gh.refRead != 1 {
		t.Errorf("releases compared %d times, want once per run", f.gh.refRead)
	}
}

func TestReleaseRules_UnknownMigrationsAreNotNone(t *testing.T) {
	for name, tc := range map[string]struct {
		refs  map[string]map[string]string
		err   error
		reads int
	}{
		"github down":    {err: errors.New("github down"), reads: ruleAttempts},
		"tag unreadable": {refs: map[string]map[string]string{"v4.0.0": {}}, reads: 1},
	} {
		t.Run(name, func(t *testing.T) {
			f := newHandoffFixture(t, `{"github_pr_merge_sha":"`+mergeSHA+`","deploy_changes":"none"}`)
			f.gh.refs, f.gh.refsErr = tc.refs, tc.err
			f.feed.add(readyRelease("v5.0.0"))
			f.pollAndWait(t)
			deploys := f.deployItems(t)
			if len(deploys) != 1 {
				t.Fatalf("deploy items = %d, want the handoff anyway", len(deploys))
			}
			if got := stringFields(t, deploys[0])["deploy_changes"]; got != migrationsUnknown {
				t.Errorf("deploy_changes = %q", got)
			}
			if f.gh.refRead != tc.reads {
				t.Errorf("attempts = %d, want %d", f.gh.refRead, tc.reads)
			}
		})
	}
}

func TestPreviousRelease(t *testing.T) {
	tags := []string{"v0.9.0", "v0.116.0", "v0.116.1", "v0.117.0-rc.1", "v0.117.0", "v0.118.0", "witness-v0.116.5", "nightly", "v1"}
	for tag, want := range map[string]string{
		"v0.117.0": "v0.116.1", "v0.116.2": "v0.116.1", "v0.117.0-rc.2": "v0.117.0-rc.1", "v0.9.0": "",
		"witness-v0.117.0": "witness-v0.116.5", "v0.10.0": "v0.9.0",
	} {
		if got, err := previousRelease(tags, tag); err != nil || got != want {
			t.Errorf("previousRelease(%s) = %q, %v, want %q", tag, got, err, want)
		}
	}
	if _, err := previousRelease(tags, "vnext"); !errors.Is(err, domain.ErrValidation) {
		t.Errorf("vnext: err = %v", err)
	}
}

func TestAdditiveMigration(t *testing.T) {
	for sql, want := range map[string]bool{
		"-- +goose Up\nCREATE TABLE a (id TEXT, n INT);\nALTER TABLE a ADD COLUMN b TEXT DEFAULT 'x; DROP';\n-- +goose Down\nDROP TABLE a;": true,
		"create table if not exists a (id text);\ncreate index if not exists i\n on a (id)":                                                 true,
		"ALTER TABLE IF EXISTS ONLY a ADD COLUMN b NUMERIC(4, 2), ADD COLUMN c TEXT;":                                                       true,
		"/* DROP TABLE a; */ CREATE TABLE a (id TEXT); -- it's fine; DROP TABLE a":                                                          true,
		`ALTER TABLE "my table" ADD COLUMN b TEXT;`:                                                                                         true,
		"ALTER TABLE a ADD COLUMN b TEXT, DROP COLUMN c;":                                                                                   false,
		"ALTER TABLE a ADD CONSTRAINT u UNIQUE (b);":                                                                                        false,
		"ALTER TABLE a RENAME TO b;":                                                                                                        false,
		"CREATE UNIQUE INDEX i ON a (id);":                                                                                                  false,
		"CREATE TABLE a (id TEXT); INSERT INTO a SELECT 1;":                                                                                 false,
		"-- '\nDROP TABLE a; -- '":                                                                                                          false,
		"DO $$ BEGIN DROP TABLE a; END $$;":                                                                                                 false,
		"-- +goose Down\nCREATE TABLE a (id TEXT);\n-- +goose Up\nDROP TABLE a;":                                                            false,
	} {
		if got := additiveMigration(sql); got != want {
			t.Errorf("additive = %v, want %v:\n%s", got, want, sql)
		}
	}
}

func TestDescribeMigrations_NonAdditiveFirstWhenTooMany(t *testing.T) {
	var found []newMigration
	for i := range maxListedMigrations + 2 {
		found = append(found, newMigration{name: fmt.Sprintf("%03d.sql", i), dbs: []migrationDB{{"sqlite", i != maxListedMigrations+1}}})
	}
	got := describeMigrations("", found)
	if !strings.HasPrefix(got, "new database migrations in the first release: `021.sql` (sqlite: not additive), `000.sql`") || !strings.HasSuffix(got, " and 2 more") {
		t.Errorf("text = %s", got)
	}
}
