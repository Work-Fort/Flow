// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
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
	f.feed.refs = map[string]map[string]string{
		"v0.9.0": {}, "v0.116.0": old, "v0.118.0": {},
		"v0.117.0": {
			sqliteMigrations + "001_init.sql": "DROP TABLE a;", postgresMigrations + "001_init.sql": "DROP TABLE a;",
			"README.md": "", sqliteMigrations + "old/001.sql": "",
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
	if f.feed.refRead != 1 || f.feed.refRepo != "pub" || f.gh.refRead != 0 {
		t.Errorf("combine read %d times (%s), github %d times; want combine once per run", f.feed.refRead, f.feed.refRepo, f.gh.refRead)
	}
}

func TestReleaseRules_WhereMigrationsAreRead(t *testing.T) {
	type refs = map[string]map[string]string
	const found = "new database migrations since v4.0.0: `002_a.sql` (sqlite: additive)"
	release := refs{"v4.0.0": {}, "v5.0.0": {sqliteMigrations + "002_a.sql": "CREATE TABLE a (id TEXT);"}}
	behind := refs{"v4.0.0": {}}
	down := errors.New("down")
	for name, tc := range map[string]struct {
		combine, github       refs
		combineErr, githubErr error
		noCombineRepo         bool
		want                  string
		combineReads, ghReads int
	}{
		"combine":                        {combine: release, want: found, combineReads: 1},
		"nothing new":                    {combine: refs{"v4.0.0": {}, "v5.0.0": {}}, want: "none", combineReads: 1},
		"combine down":                   {combineErr: down, github: release, want: migrationsUnknown, combineReads: ruleAttempts},
		"first release in combine":       {combine: refs{"v5.0.0": {}}, github: release, want: migrationsUnknown, combineReads: 1},
		"tag not in combine":             {combine: behind, github: release, want: found, combineReads: ruleAttempts, ghReads: 1},
		"tag nowhere":                    {combine: behind, github: behind, want: migrationsUnknown, combineReads: ruleAttempts, ghReads: ruleAttempts},
		"no combine repo":                {noCombineRepo: true, github: release, want: found, ghReads: 1},
		"no combine repo, github down":   {noCombineRepo: true, githubErr: down, want: migrationsUnknown, ghReads: ruleAttempts},
		"no combine repo, first release": {noCombineRepo: true, github: refs{"v5.0.0": release["v5.0.0"]}, want: strings.Replace(found, "since v4.0.0", "in the first release", 1), ghReads: 1},
	} {
		t.Run(name, func(t *testing.T) {
			f := newHandoffFixture(t, `{}`)
			f.feed.refs, f.feed.refsErr = tc.combine, tc.combineErr
			f.gh.refs, f.gh.refsErr = tc.github, tc.githubErr
			inst, err := f.store.GetInstance(t.Context(), "ins_wk")
			if err != nil {
				t.Fatal(err)
			}
			if tc.noCombineRepo {
				inst.IntegrationConfigs = inst.IntegrationConfigs[1:]
			}
			j := &ruleJob{scope: map[string]any{"repo": "org/pub", "tag": "v5.0.0"}}
			if got := f.svc.deployChanges(t.Context(), inst, j); got != tc.want {
				t.Errorf("deploy_changes = %q, want %q", got, tc.want)
			}
			if f.feed.refRead != tc.combineReads || f.gh.refRead != tc.ghReads {
				t.Errorf("reads: combine %d, github %d; want %d, %d", f.feed.refRead, f.gh.refRead, tc.combineReads, tc.ghReads)
			}
		})
	}
}

// TestReleaseRules_TagArrivesLate: Combine may still be syncing the tag when
// the release is ready.
func TestReleaseRules_TagArrivesLate(t *testing.T) {
	f := newHandoffFixture(t, `{}`)
	src := &lateTag{fakeFeed: f.feed}
	f.feed.refs = map[string]map[string]string{"v4.0.0": {}}
	src.arrive = func() {
		f.feed.refs["v5.0.0"] = map[string]string{postgresMigrations + "002_a.sql": "DROP TABLE a;"}
	}
	got, err := f.svc.compareRelease(t.Context(), comparedFiles{src}, "pub", "v5.0.0", nil)
	if want := "new database migrations since v4.0.0: `002_a.sql` (postgres: not additive)"; err != nil || got != want {
		t.Errorf("got %q, %v; want %q", got, err, want)
	}
}

// lateTag gets the tag after the first look.
type lateTag struct {
	*fakeFeed
	arrive func()
}

func (l *lateTag) ListTags(ctx context.Context, repo string) ([]string, error) {
	tags, err := l.fakeFeed.ListTags(ctx, repo)
	l.arrive()
	return tags, err
}

// TestReleaseRules_UnknownMigrationsAreNotNone: the handoff is made anyway.
func TestReleaseRules_UnknownMigrationsAreNotNone(t *testing.T) {
	f := newHandoffFixture(t, `{"github_pr_merge_sha":"`+mergeSHA+`","deploy_changes":"none"}`)
	f.feed.refsErr = errors.New("combine down")
	f.feed.add(readyRelease("v5.0.0"))
	f.pollAndWait(t)
	deploys := f.deployItems(t)
	if len(deploys) != 1 {
		t.Fatalf("deploy items = %d, want the handoff anyway", len(deploys))
	}
	if got := stringFields(t, deploys[0])["deploy_changes"]; got != migrationsUnknown {
		t.Errorf("deploy_changes = %q", got)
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
