// SPDX-License-Identifier: Apache-2.0

// Package sqlquery holds SQL shared by the SQLite and Postgres stores.
package sqlquery

import (
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
)

// WorkItemSearchPatterns holds the arguments of a work item search query:
// Exact holds the lowercase IDs to compare with =, Prefix the LIKE patterns
// for an ID prefix match and Title the LIKE pattern for a title match. LIKE
// patterns escape %, _ and \ with \ (use ESCAPE '\').
type WorkItemSearchPatterns struct {
	Exact  [2]string
	Prefix [2]string
	Title  string
}

// SearchPatterns returns the search arguments for a non-empty query q.
func SearchPatterns(q string) WorkItemSearchPatterns {
	lower := strings.ToLower(q)
	withPrefix := lower
	if !strings.HasPrefix(lower, "wi_") {
		withPrefix = "wi_" + lower
	}
	return WorkItemSearchPatterns{
		Exact:  [2]string{lower, withPrefix},
		Prefix: [2]string{EscapeLike(lower) + "%", EscapeLike(withPrefix) + "%"},
		Title:  "%" + EscapeLike(lower) + "%",
	}
}

// EscapeLike escapes the LIKE wildcards %, _ and the escape character \ in s.
func EscapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// WorkItemSearchSQL builds the query and arguments of SearchWorkItems with ?
// placeholders, selecting columns. The SQLite and Postgres stores share it;
// Postgres numbers the placeholders.
func WorkItemSearchSQL(columns string, f domain.WorkItemSearchFilter) (string, []any) {
	args := make([]any, 0, len(f.InstanceIDs)+8)
	in := strings.TrimSuffix(strings.Repeat("?, ", len(f.InstanceIDs)), ", ")
	for _, id := range f.InstanceIDs {
		args = append(args, id)
	}
	query := strings.TrimSpace(f.Query)
	if query == "" {
		args = append(args, f.Limit)
		return `SELECT ` + columns + ` FROM work_items WHERE instance_id IN (` + in + `)
			ORDER BY updated_at DESC, id ASC LIMIT ?`, args
	}
	p := SearchPatterns(query)
	const exact = `LOWER(id) = ? OR LOWER(id) = ?`
	const prefix = `LOWER(id) LIKE ? ESCAPE '\' OR LOWER(id) LIKE ? ESCAPE '\'`
	const title = `LOWER(title) LIKE ? ESCAPE '\'`
	sql := `SELECT ` + columns + ` FROM (
			SELECT ` + columns + `, CASE WHEN ` + exact + ` THEN 0 WHEN ` + prefix + ` THEN 1 ELSE 2 END AS search_rank
			FROM work_items
			WHERE instance_id IN (` + in + `) AND (` + exact + ` OR ` + prefix + ` OR ` + title + `)
		) ranked ORDER BY search_rank ASC, updated_at DESC, id ASC LIMIT ?`
	// The CASE comes before the WHERE in the inner SELECT, so its
	// placeholders come first.
	matchArgs := []any{p.Exact[0], p.Exact[1], p.Prefix[0], p.Prefix[1]}
	out := append([]any{}, matchArgs...)
	out = append(out, args...)
	out = append(out, matchArgs...)
	out = append(out, p.Title, f.Limit)
	return sql, out
}
