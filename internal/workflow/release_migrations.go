// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/log"
	"golang.org/x/mod/semver"

	"github.com/Work-Fort/Flow/internal/domain"
)

const (
	// deployChangesTimeout bounds comparing two releases, retries included.
	deployChangesTimeout = 2 * time.Minute
	// maxListedMigrations bounds the migrations named in deploy_changes.
	maxListedMigrations = 20
	// migrationsUnknown is what deploy_changes says when the releases could
	// not be compared, so that nobody reads a failure as "none".
	migrationsUnknown = "new database migrations unknown (the release could not be compared with the previous one, check by hand)"
)

// migrationDirs are where a repository keeps its migrations, per database.
var migrationDirs = []struct{ db, dir string }{
	{"sqlite", "internal/infra/sqlite/migrations"},
	{"postgres", "internal/infra/postgres/migrations"},
}

// addDeployChanges sets deploy_changes in the scope of a run on a ready
// release. It is worked out when a template first uses it, so rules that
// don't use it cost no requests.
func (s *Service) addDeployChanges(ctx context.Context, j *ruleJob) {
	if j.ev.Trigger != domain.TriggerReleaseReady {
		return
	}
	v := sync.OnceValue(func() string { return s.deployChanges(ctx, j) })
	j.scope["deploy_changes"] = v
	if event, ok := j.scope["event"].(map[string]any); ok {
		event["deploy_changes"] = v
	}
}

// deployChanges describes what a deploy of the release changes: its new
// migrations, then the source item's own deploy_changes; "none" for neither.
func (s *Service) deployChanges(ctx context.Context, j *ruleJob) string {
	repo, _ := j.scope["repo"].(string)
	tag, _ := j.scope["tag"].(string)
	var parts []string
	text, err := s.migrationChanges(ctx, repo, tag)
	if err != nil {
		log.Error("rules: could not list the new migrations of a release", "repo", repo, "tag", tag, "rule", j.rule.Key, "event", j.ev.ID, "err", err)
		text = migrationsUnknown
	}
	if text != "" {
		parts = append(parts, text)
	}
	if j.ev.Item != nil {
		if own := strings.TrimSpace(stringField(j.ev.Item.Fields, "deploy_changes")); own != "" && !strings.EqualFold(own, "none") {
			parts = append(parts, own)
		}
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, "; ")
}

// migrationChanges names the migrations that tag has and the release before
// it lacks; "" when there are none.
func (s *Service) migrationChanges(ctx context.Context, repo, tag string) (string, error) {
	forge, ok := s.forges.Get("github")
	if !ok {
		return "", fmt.Errorf("%w: github is not configured", domain.ErrInvalidState)
	}
	reader, ok := forge.(domain.RepoReader)
	if !ok {
		return "", fmt.Errorf("%w: the github adapter can't read files", domain.ErrInvalidState)
	}
	ctx, cancel := context.WithTimeout(ctx, deployChangesTimeout)
	defer cancel()
	for attempt := 1; ; attempt++ {
		prev, found, err := newMigrations(ctx, reader, repo, tag)
		if err == nil {
			return describeMigrations(prev, found), nil
		}
		if attempt == ruleAttempts || !ruleRetry(err) {
			return "", err
		}
		select {
		case <-ctx.Done():
			return "", err
		case <-time.After(s.rules.delay(attempt)):
		}
	}
}

// newMigration is a migration file that a release adds.
type newMigration struct {
	name string
	dbs  []migrationDB
}

type migrationDB struct {
	name     string
	additive bool
}

func (m newMigration) additive() bool {
	return !slices.ContainsFunc(m.dbs, func(d migrationDB) bool { return !d.additive })
}

// newMigrations returns the release before tag ("" for the first one) and the
// migration files that only tag has, by name.
func newMigrations(ctx context.Context, r domain.RepoReader, repo, tag string) (string, []newMigration, error) {
	tags, err := r.ListTags(ctx, repo)
	if err != nil {
		return "", nil, fmt.Errorf("list tags: %w", err)
	}
	prev, err := previousRelease(tags, tag)
	if err != nil {
		return "", nil, err
	}
	// GitHub answers "not found" for files that the token may not read as
	// well. The root always exists, so reading it tells the two apart.
	if _, err := r.ListFiles(ctx, repo, tag, ""); err != nil {
		return "", nil, fmt.Errorf("read %s: %w", tag, err)
	}
	list := func(ref, dir string) ([]string, error) {
		names, err := r.ListFiles(ctx, repo, ref, dir)
		if errors.Is(err, domain.ErrNotFound) {
			return nil, nil // no such directory in this release
		}
		if err != nil {
			return nil, fmt.Errorf("list %s at %s: %w", dir, ref, err)
		}
		return names, nil
	}
	found := map[string]*newMigration{}
	for _, d := range migrationDirs {
		names, err := list(tag, d.dir)
		if err != nil {
			return "", nil, err
		}
		var old []string
		if prev != "" && len(names) > 0 {
			if old, err = list(prev, d.dir); err != nil {
				return "", nil, err
			}
		}
		for _, name := range names {
			if slices.Contains(old, name) {
				continue
			}
			sql, err := r.ReadFile(ctx, repo, tag, d.dir+"/"+name)
			if err != nil {
				return "", nil, fmt.Errorf("read %s/%s at %s: %w", d.dir, name, tag, err)
			}
			if found[name] == nil {
				found[name] = &newMigration{name: name}
			}
			found[name].dbs = append(found[name].dbs, migrationDB{d.db, additiveMigration(string(sql))})
		}
	}
	out := make([]newMigration, 0, len(found))
	for _, m := range found {
		out = append(out, *m)
	}
	slices.SortFunc(out, func(a, b newMigration) int { return strings.Compare(a.name, b.name) })
	return prev, out, nil
}

// describeMigrations is one line that names the migrations and says whether
// each is additive; "" for none. When there are too many to name, those that
// are not additive come first.
func describeMigrations(prev string, found []newMigration) string {
	if len(found) == 0 {
		return ""
	}
	since := "in the first release"
	if prev != "" {
		since = "since " + cleanText(prev, 60)
	}
	more := ""
	if n := len(found) - maxListedMigrations; n > 0 {
		found = slices.Clone(found)
		slices.SortStableFunc(found, func(a, b newMigration) int {
			switch {
			case a.additive() == b.additive():
				return 0
			case b.additive():
				return -1
			}
			return 1
		})
		found, more = found[:maxListedMigrations], fmt.Sprintf(" and %d more", n)
	}
	var names []string
	for _, m := range found {
		var dbs []string
		for _, d := range m.dbs {
			kind := "not additive"
			if d.additive {
				kind = "additive"
			}
			dbs = append(dbs, d.name+": "+kind)
		}
		names = append(names, mdCode(m.name, 100)+" ("+strings.Join(dbs, ", ")+")")
	}
	return "new database migrations " + since + ": " + strings.Join(names, ", ") + more
}

// releaseTag splits a release tag into its prefix (such as "witness-") and
// version.
var releaseTag = regexp.MustCompile(`^(.*?)v?(\d+\.\d+\.\d+(?:[-+].*)?)$`)

func parseReleaseTag(tag string) (prefix, version string, ok bool) {
	m := releaseTag.FindStringSubmatch(tag)
	if m == nil || !semver.IsValid("v"+m[2]) {
		return "", "", false
	}
	return m[1], "v" + m[2], true
}

// previousRelease returns the tag with the highest version below tag's among
// those with the same prefix, "" if there is none. A pre-release only counts
// as previous to another pre-release.
func previousRelease(tags []string, tag string) (string, error) {
	prefix, version, ok := parseReleaseTag(tag)
	if !ok {
		return "", fmt.Errorf("%w: tag %q has no version", domain.ErrValidation, tag)
	}
	best, bestVersion := "", ""
	for _, t := range tags {
		p, v, ok := parseReleaseTag(t)
		if !ok || p != prefix || semver.Compare(v, version) >= 0 || (semver.Prerelease(v) != "" && semver.Prerelease(version) == "") {
			continue
		}
		if best == "" || semver.Compare(v, bestVersion) > 0 {
			best, bestVersion = t, v
		}
	}
	return best, nil
}

var (
	gooseSection    = regexp.MustCompile(`(?im)^[ \t]*--[ \t]*\+goose[ \t]+(up|down)\b.*$`)
	createStatement = regexp.MustCompile(`(?i)^CREATE (TABLE|INDEX)\b`)
	alterTable      = regexp.MustCompile(`(?i)^ALTER TABLE (?:IF EXISTS )?(?:ONLY )?\S+ (.+)$`)
	addColumn       = regexp.MustCompile(`(?i)^ADD COLUMN\b`)
)

// additiveMigration reports whether the up part of a migration only has
// CREATE TABLE, CREATE INDEX and ALTER TABLE ... ADD COLUMN statements.
// Anything else, a unique index included, is not additive.
func additiveMigration(sql string) bool {
	for _, st := range sqlStatements(upSection(sql)) {
		if createStatement.MatchString(st) {
			continue
		}
		m := alterTable.FindStringSubmatch(st)
		if m == nil {
			return false
		}
		for _, action := range splitTopLevel(m[1]) {
			if !addColumn.MatchString(strings.TrimSpace(action)) {
				return false
			}
		}
	}
	return true
}

// upSection returns the goose Up part of a migration, or all of it when it
// has no goose sections.
func upSection(sql string) string {
	marks := gooseSection.FindAllStringSubmatchIndex(sql, -1)
	if len(marks) == 0 {
		return sql
	}
	var up strings.Builder
	for i, m := range marks {
		if !strings.EqualFold(sql[m[2]:m[3]], "up") {
			continue
		}
		end := len(sql)
		if i+1 < len(marks) {
			end = marks[i+1][0]
		}
		up.WriteString(sql[m[1]:end] + "\n")
	}
	return up.String()
}

// sqlStatements splits sql at its semicolons, without comments, with single
// spaces and with the contents of quotes left out.
func sqlStatements(sql string) []string {
	var b strings.Builder
	for i := 0; i < len(sql); {
		rest := sql[i:]
		switch {
		case strings.HasPrefix(rest, "--"):
			i += indexOrEnd(rest, "\n")
		case strings.HasPrefix(rest, "/*"):
			i += 2 + indexOrEnd(rest[2:], "*/") + 2
			b.WriteByte(' ')
		case rest[0] == '\'' || rest[0] == '"':
			// A doubled quote reads as two quoted parts in a row.
			q := rest[:1]
			b.WriteString(q + q)
			i += 1 + indexOrEnd(rest[1:], q) + 1
		default:
			b.WriteByte(rest[0])
			i++
		}
	}
	var out []string
	for _, st := range strings.Split(b.String(), ";") {
		if st = strings.Join(strings.Fields(st), " "); st != "" {
			out = append(out, st)
		}
	}
	return out
}

// indexOrEnd is strings.Index, or the length of s when sub is not in it.
func indexOrEnd(s, sub string) int {
	if i := strings.Index(s, sub); i >= 0 {
		return i
	}
	return len(s)
}

// splitTopLevel splits s at the commas outside parentheses.
func splitTopLevel(s string) []string {
	var out []string
	depth, start := 0, 0
	for i, c := range s {
		switch c {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	return append(out, s[start:])
}
